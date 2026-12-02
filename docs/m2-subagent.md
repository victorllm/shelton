# M2-06 子 Agent（Delegation）使用与验收

M2-06 实现 `design.md` §15 的后台子 Agent：父 Agent 通过 `delegate_task` 把自包含任务交给隔离会话中的子 Agent，调用立即返回；子 Agent 完成后，有序的摘要作为一条完成事件写入父会话，父 Agent 在下一轮看到。父上下文不会收到子 Agent 的工具输出或中间推理。

## 1. 配置

```yaml
delegation:
  enabled: true
  max_concurrent_children: 3   # 全局子 Agent 并发上限
  max_iterations: 50           # 每个子 Agent 独立迭代预算
  max_spawn_depth: 1           # 当前固定深度 1；预留编排型子 Agent
  model: ""                    # 可选更便宜的模型；空则继承父 session 模型
```

- `delegation.enabled=false` 时不注册 `delegate_task`，不创建 worker pool。
- `max_concurrent_children` 是进程级固定 worker 数；所有父会话共享该上限。默认 3。
- 子 Agent 的模型优先级：`delegation.model` → 请求携带的父模型 → 父 session 的模型 → `model.default`。
- `max_spawn_depth` 目前只支持 `1`：子 Agent 不继承 `delegate_task`，不能继续委派。编排型（P2）尚未实现。

## 2. `delegate_task` 工具

单任务：

```json
{"goal": "Fix the failing auth test", "context": "Project at /tmp/app; error ..."}
```

批量：

```json
{"tasks": [
  {"goal": "Find the failing assertion", "context": "..."},
  {"goal": "Check the fixture", "context": "..."}
]}
```

- 两种形式二选一；同时提供会返回 `DELEGATION_INVALID_REQUEST`。
- 一次最多 10 个任务；`goal` ≤ 4000 rune，`context` ≤ 20000 rune。
- 调用立即返回 `batch_id` 和每个 job 的 handle；工具结果明确要求模型不要轮询。
- 批量结果按 `task_index` 排序，而不是完成顺序。

成功响应：

```json
{
  "ok": true,
  "batch_id": "batch-...",
  "jobs": [{"id": "job-...", "task_index": 0, "status": "queued"}],
  "message": "Tasks are running in isolated sessions. Do not poll; ..."
}
```

结构化错误码：

| code | 含义 |
|---|---|
| `DELEGATION_INVALID_REQUEST` | 参数形式错误、空任务、超出长度/数量限制 |
| `DELEGATION_BUSY` | 队列已满或 manager 正在关闭 |
| `DELEGATION_UNAVAILABLE` | 没有父 turn 上下文（session/conversation/tool 快照） |

## 3. 隔离与继承

| 项 | 行为 |
|---|---|
| 对话历史 | 子 Agent 没有父历史；只收到 `goal`/`context` 和系统 prompt |
| 系统 prompt | 加载工作区项目上下文文件；不加载父 profile 的 `SOUL.md`；记忆以只读快照注入 |
| 工具 | 继承父 Agent 当轮冻结的工具名，再扣除禁用清单；父没有的能力子也没有 |
| 禁用工具 | `delegate_task`、`clarify`、`send_message`、`cronjob`、`code_execution`、`memory`、`skill_manage` |
| 迭代预算 | `delegation.max_iterations`（默认 50）；达到上限返回 `[iteration budget reached] ...` 摘要 |
| 会话 | 新建 `conversation(kind=subagent)` + `session(source=subagent, parent_session_id=父会话)`；完整历史保留用于审计，但不进入父上下文 |
| 进程 | 每个子 Agent 拥有独立的 local environment 与 process manager；子 Agent 结束/取消时清理自己的后台进程 |
| 审批 | 子 Agent 无交互前端，使用与 cron 相同的无头策略：安全命令直接执行；其余默认拒绝，`approvals.cron_mode=allow_safe` 时额外放行 `command_allowlist`；硬黑名单始终优先 |

`memory` 工具整体被排除（当前工具同时支持写共享记忆），子 Agent 仍可通过 prompt 获得记忆快照；技能可加载（`skills_list`/`skill_view` 若父继承），但默认不能创建/修改全局技能。

## 4. 后台执行与结果投递

1. `delegate_task` 在一个 SQLite 事务中写入整批 `subagent_jobs`（`queued`），然后非阻塞地放入有界队列。
2. 固定 worker pool 原子抢占 job（`queued → running`）并执行子 turn。
3. 完成、失败或取消都写回终态、结果摘要和子 conversation id；进程崩溃遗留的 `queued/running` 启动时恢复为 `unknown`。
4. 父会话下一次 turn 开始前，Runner 询问 notice provider：取出该父 conversation 最老的、整批终态且未投递的 batch。
5. 完成通知作为一条 `user` 消息（`Extras.subagent_batch.batch_id`）加一条合成 `assistant` 确认，原子写入父 session，并给整批写 `delivered_at`。
6. 每个父 turn 最多投递一个 batch；更多已完成批次在后续 turn 依次投递。摘要本身上限 8000 rune，整条通知正文上限 20000 rune（截断标记另计）。

通知格式：

```text
[subagent completion] batch batch-... finished: 2 done, 0 failed, 0 cancelled, 0 unknown

1. done — goal 1
<summary 1>

2. done — goal 2
<summary 2>
```

失败/取消也会投递，并带原因；不会静默丢失。父历史只包含这条通知，不包含子 Agent 的工具调用、工具结果或中间 assistant 文本。

v1.1 控制面（`gateway.control_plane.enabled=true`）下，步骤 4–5 之间多一层
持久 inbox：通知先以 `subagent` internal origin 的 `subagent_event` 入队
（system principal、空 scope、父会话 key 的路由级 binding，稳定幂等键
`subagent:<batch_id>:notice`），再调用同一个原子 `DeliverSubagentBatch`
写入父会话并把 inbox 行关闭为 `completed`。写入失败时 inbox 行记 `unknown`
供下个父 turn 重试；崩溃遗留的 `running` 行在启动恢复时变为 `unknown`。
有 gateway binding 的父会话走这条路径，standalone `chat` 等无绑定会话仍走
上面的直接写入路径。控制面通知正文受 Envelope 上限约束（64 KiB）。
子 Agent 的外部投递（notification 之外的平台推送）尚无配置入口。

## 5. 取消与所有权

- standalone `chat`：`/stop` 取消当前父 turn 后取消该 conversation 的所有子批次；`/new`、`/resume` 切换会话前取消；退出时关闭 manager 并取消所有剩余子 Agent。
- `shelton serve`：本地 API / attach / Telegram / Webhook 的停止或中断走 `Runtime.Interrupt`，同时取消父 conversation 的子批次；`NewSession` 与 Runtime 关闭同样取消。
- 排队中的 job 直接标记 `cancelled`；运行中的 job 通过 turn context 取消，子 Agent 的 terminal 进程组被杀死。
- 子 Agent 不能取消父 Agent；父会话进程不受子 Agent 清理影响。

## 6. 演示与验证

```bash
# subagent manager：并发上限、批量顺序、通知排序/截断、取消、关闭
go test ./internal/subagent -count=1 -v

# store：原子创建、抢占/完成条件更新、排队取消、完成批次选择、原子投递、恢复
go test ./internal/store/sqlite -run 'Subagent|Recover' -count=1 -v

# delegate 工具：单任务/批量、互斥参数、父上下文缺失、错误映射
go test ./internal/tool/builtin/delegate -count=1 -v

# app：真实 Chat + fake OpenAI-compatible 端点；父只看到摘要、子会话隔离、
# 子工具集无禁用工具、/stop 取消后子进程退出
go test ./internal/app -run 'Subagent|Delegat|Child' -count=1 -v
go test -race ./internal/subagent ./internal/store/sqlite ./internal/tool/builtin/delegate ./internal/app -count=1
```

`TestChatDelegatesInIsolationAndDeliversSummaryNextTurn` 验证：

- 子 Agent 的模型请求只有 system prompt 与 `goal/context`，没有父对话；
- 子 Agent 的工具列表不含 `delegate_task`/`memory`/`skill_manage`/`cronjob`；
- 父 Agent 下一轮收到完成通知，历史中只有摘要一次，没有子工具输出；
- job 为 `done`、已投递，子 session 为 `source=subagent` 且 `parent_session_id` 正确。

`TestChatStopCancelsChildAndKillsItsProcess` 启动一个真实 `sleep` 子进程，`/stop` 后验证 job 在退出前变为 `cancelled`，且进程 PID 不再存在。

## 7. 已知限制

- 仅支持深度 1；编排型子 Agent（子 Agent 再委派）未实现，`max_spawn_depth` 目前不改变行为。
- 子 Agent 重建本地内置工具（terminal/process/文件/技能读取）并注册父 turn 冻结工具名中的 MCP 工具；MCP 调用使用子 Agent 的无头审批（默认拒绝，`allow_safe` 仅放行 server 标注为 read-only 的工具）。
- 完成通知只在父会话下一次 turn 开始时投递；用户不继续对话时，结果停留在 `subagent_jobs`，不会主动推送。
- 子会话保持 `active` 以便审计；没有独立的子 Agent 列表 UI/CLI，可用 SQLite 或后续 Dashboard 查看。
- 一个 batch 最多 10 个任务；超过请分批调用。
