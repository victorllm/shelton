# 自动化：Cron 与子 Agent

> Shelton 提供两种自动化：按时间触发的 cron 任务，以及由父 Agent 主动委派的子
> Agent。两者都在无交互前端的环境中运行，审批默认更严格。

## 1. Cron

### 1.1 创建任务

```bash
# 每 2 小时执行一次
shelton cron add nightly-summary \
  --schedule-kind every --schedule "every 2h" \
  --prompt "总结今天的会话和未完成任务"

# 每天 09:00（IANA 时区）
shelton cron add morning \
  --schedule-kind cron --schedule "0 9 * * *" \
  --timezone Asia/Shanghai \
  --prompt "检查 CI 并汇报失败项"

# 一次性任务
shelton cron add reminder \
  --schedule-kind at --schedule "2026-12-03T09:00:00+08:00" \
  --prompt "提醒我提交周报"
```

`cron` 是五段表达式（分 时 日 月 周），支持名称、范围、列表、步长；Vixie
DOM/DOW 的 OR 语义；周 7 归一为周日。`every` 支持 `2h`、`1d`、`1d at 09:00`
等形式；`at` 使用 RFC3339。

### 1.2 管理

```bash
shelton cron list
shelton cron show <job>
shelton cron pause <job>
shelton cron resume <job>
shelton cron run <job>
shelton cron runs <job> --limit 20
shelton cron delete <job>
```

`<job>` 可以是 id 或名称。CLI 直接打开 profile 数据库并持有 profile 锁，因此
必须停止 `shelton serve` 后使用；运行时内用 Agent 的 `cronjob` 工具或
`shelton attach` 管理。

`cron run` 把任务放到下一次调度 tick 执行；不会立即同步运行。暂停任务执行
`run` 会恢复为 active。

### 1.3 Agent prompt 任务

`--prompt` 让 Agent 在独立 conversation（`kind=cron`）+ session
（`source=cron`）中执行。特点：

- 不加载父会话历史；
- 固定 `--workdir`（必须是已存在目录）；
- `--skill NAME` 按顺序把技能正文注入任务前；
- 工具预设 `cron` 排除 `cronjob`、`memory`、`delegate_task`；
- 审批使用 `approvals.cron_mode`：`deny` 拒绝所有需审批命令，`allow_safe`
  额外允许 `command_allowlist`；
- 硬黑名单始终生效；
- 结果写入 `cron_runs`，可选投递到 gateway。

### 1.4 脚本任务

```bash
shelton cron add backup \
  --schedule-kind cron --schedule "0 3 * * *" \
  --script "tar -czf /backup/app.tgz /srv/app" \
  --workdir /srv/app
```

脚本模式绕过模型，直接执行 shell。脚本只能由 CLI 创建（`cronjob` 工具不接受
script/workdir）。脚本仍受硬黑名单约束，但没有模型审批环节；只应运行可信脚本。

### 1.5 投递

```bash
shelton cron add report \
  --schedule-kind cron --schedule "0 18 * * 5" \
  --prompt "生成本周工作总结" \
  --deliver-platform telegram --deliver-chat 123456789
```

`--deliver-platform` 支持 `telegram` 和 `webhook`；`--deliver-chat` 是目标 chat
id，`--deliver-thread` 可选。未配置 delivery 时结果只写 `cron_runs`。

`gateway.control_plane.enabled=false`（v1.1.0 的回滚路径）时，投递依赖对应
gateway 在启动时可用，不可用只记录警告，进程退出后未投递结果不恢复。

`gateway.control_plane.enabled=true` 时，cron 结果作为 `cron` internal origin
事件交给 Gateway：系统 principal（无 scope）解析 job 级 binding，结果先写入
持久 outbox，再由 outbox worker 经对应 adapter 发送。启动时会把最近 24 小时内
已结束但可能未入队的 run 重新入队（同一 job/run 使用稳定幂等键，已入队的不会
重复发送）；`skipped_overlap`、`missed`、`interrupted` 等未真正执行的 run 不会
重跑。job 没有 delivery 时结果只保留在 `cron_runs`。

进程崩溃时 outbox 中遗留的 `sending` 行会在下次启动标记为 `unknown`。自动重放
只针对普通消息（`kind=message`）且只发生一次：cron/subagent 等非消息投递行保持
`unknown`，需人工或后续策略通过 `ResolveUnknown` 收敛，避免盲目重发内部事件。
恢复顺序、租约回收与保留期裁剪见
[gateways.md §6.1](./gateways.md#61-控制面恢复与幂等)。

### 1.6 调度语义

- 引擎每秒 tick；
- 同一 job 重叠记为 `skipped_overlap`；
- 全局并行上限 `cron.max_parallel_jobs`（默认 2）；
- 每次 run 默认超时 `cron.default_timeout_seconds`（1800 秒）；
- 错过的循环任务在 `cron.catch_up_grace_seconds`（默认 1 小时，至少 2 tick）内
  补跑一次，超出记 `missed`；
- 启动恢复：遗留 `running` run 标记 `interrupted`；暂停任务的 next 清空；
  缺失 next 的循环任务重算；被抢占的一次性任务不重跑。
- 保留期：启动后与每天清理超过 `cron.run_retention_days`（默认 90）的终态
  run，始终保留每个 job 及其最近一次终态结果；`running` run 与 job 不删除。
  清理以 1000 行有界批次执行，失败只记警告与 `retention.prune` 审计。

### 1.7 `cronjob` 工具

父 Agent 可以用 `cronjob` 工具：

```json
{"action":"create","name":"nightly","schedule_kind":"every","schedule_expr":"every 2h","prompt":"..."}
```

支持的 action：`create`、`list`、`show`、`pause`、`resume`、`run`、`delete`、
`runs`。工具不接受 `script`/`workdir`，也不能设置 `--paused`；脚本任务改用 CLI。

### 1.8 限制

- 默认“回原会话投递”未实现：没有 origin 信息，未显式 delivery 只写 run history；
- 失败不自动重试（避免重复副作用）；
- 一次性任务触发后保持 active 且 `next_run_at` 为空，不会自动 paused；
- 跨 profile 调度、webhook/事件触发未实现；
- CLI 需要停止 serve 获取 profile 锁。

详见 [m2-cron.md](./m2-cron.md)。

## 2. 子 Agent

### 2.1 使用场景

适合可独立完成、上下文可明确描述的子任务：

- 并行调研多个目录/仓库；
- 分别审查多个文件或模块；
- 独立运行测试/构建并汇总；
- 把长输出任务隔离出去，只把摘要带回父会话。

不适合：需要父会话完整历史的连续推理、需要写共享记忆、需要创建全局技能、需要
继续委派的任务。

### 2.2 `delegate_task`

单任务：

```json
{
  "goal": "审查 internal/store/sqlite 的迁移逻辑",
  "context": "重点看幂等性、失败回滚和 schema_version 更新。"
}
```

批量：

```json
{
  "tasks": [
    {"goal": "审查 internal/agent", "context": "关注取消与 tool 对顺序。"},
    {"goal": "审查 internal/provider", "context": "关注 fallback 与 key 脱敏。"}
  ]
}
```

规则：

- `goal` 与 `tasks` 二选一；
- goal 最多 4000 rune，context 最多 20000 rune；
- 单批最多 10 个任务；
- worker pool 默认 3 个并发（`delegation.max_concurrent_children`）；
- 队列满或 manager 关闭时返回 `DELEGATION_BUSY`；
- 立即返回 handle，不阻塞父 turn。

### 2.3 隔离

每个子 Agent：

- 新建 `conversation(kind=subagent)` + `session(source=subagent,parent_session_id)`；
- 无父对话历史；
- 不加载 `SOUL.md`；
- 注入项目上下文与只读记忆快照；
- 继承父 turn 冻结的工具名，扣除 `clarify`、`code_execution`、`cronjob`、
  `delegate_task`、`memory`、`send_message`、`skill_manage`；
- 重建本地 terminal/process/文件/技能工具；
- 注册父冻结工具名中的 MCP 工具；
- 使用独立 local environment/process manager，结束时清理；
- 迭代预算 `delegation.max_iterations`（默认 50）；
- 模型优先级：`delegation.model` → 请求模型 → 父 session → 默认；
- 无交互前端，沿用 `approvals.cron_mode` 无头审批。

### 2.4 结果回传

- 完成后按 `task_index` 排序；
- 父会话下一次构建 prompt 前最多投递一个已完成批次；
- 通知是带 `subagent_batch.batch_id` 的 user 消息 + 合成 assistant 确认；
- 只包含 summary，不包含子会话完整 transcript；
- 如果用户不再继续对话，结果停在 `subagent_jobs`。

`gateway.control_plane.enabled=false`（v1.1.0 的回滚路径）时，通知由 subagent
manager 直接原子写入父会话（`subagent_jobs.delivered_at` 标记已投递）。

`gateway.control_plane.enabled=true` 时，通知作为 `subagent` internal origin
事件先进入持久 gateway inbox：系统 principal（无 scope）解析到父会话 key 的
路由级 binding，inbox 行走完 `received → … → running → completed` 后，同一
原子写把通知追加到父会话并标记 `delivered_at`。稳定幂等键
`subagent:<batch_id>:notice` 保证重放（父会话重试、进程重启）不会写第二次。
sink 失败时 inbox 行置 `unknown`（`sink_error`），下个父 turn 重新投递；
启动时 `dispatched/running` 的遗留行经 inbox recovery 变为 `unknown`，由
M5-10 的统一和解处理。没有 gateway binding 的会话（standalone chat）继续走
直接写入路径，行为不变。可选外部投递由 `SubagentOriginRouter.EnqueueResult`
解析 binding 后写入 outbox；当前没有配置项提供子 Agent 的外部投递目标，
因此该路径仅在 gateway 层可用，尚未由 app 接线。

### 2.5 取消

`/stop`、`/new`、`/resume`、Runtime 的 `Interrupt`/`NewSession`/`Close` 会取消
对应父 conversation 的子批次。排队中的任务取消；运行中的任务收到取消并清理
自己的子进程。测试会确认退出前 job 已 cancelled 且真实子进程退出。

### 2.6 限制

- 固定深度 1，不能继续委派；`delegation.max_spawn_depth` 预留给 P2；
- 通知只在父会话下一轮投递；
- 没有子 Agent 列表 UI/CLI；
- 子 session 保持 active 供审计；
- worker pool 是进程级上限，不按父会话隔离；
- 子 Agent 不写共享记忆、不创建全局技能；
- 控制面开启时通知文本按 Envelope 上限截断到 64 KiB（旧路径上限为 20000
  rune）；崩溃遗留的 `unknown` inbox 行在 M5-10 统一和解前不会自动关闭；
- 子 Agent 外部投递目标尚无配置入口，`EnqueueResult` 只在 gateway 层可用。

详见 [m2-subagent.md](./m2-subagent.md)。

## 3. 配置

```yaml
cron:
  enabled: true
  max_parallel_jobs: 2
  default_timeout_seconds: 1800
  catch_up_grace_seconds: 3600
  run_retention_days: 90

delegation:
  enabled: true
  max_concurrent_children: 3
  max_iterations: 50
  max_spawn_depth: 1
  model: ""
```

两者都依赖 provider、SQLite、工具和审批配置。cron 在 gateway 之后启动，
`stopCron` 有界等待；子 Agent 由父 turn 的工具调用触发。

## 4. 排查

| 现象 | 处理 |
|---|---|
| cron 不运行 | `cron.enabled` 是否为 true；job 是否 paused；`next_run_at` 是否存在 |
| `skipped_overlap` | 上一次 run 未结束；降低频率或提高超时 |
| `missed` | 停机时间超过 catch-up 窗口；属预期 |
| 任务需要审批被拒 | 改用安全命令，或调整 `approvals.cron_mode`/allowlist |
| 投递失败 | 检查对应 gateway 是否启用、chat id 是否正确 |
| `DELEGATION_BUSY` | worker/队列已满；减少批量或等待 |
| 子 Agent 结果丢失 | 父会话没有下一轮；结果仍在 `subagent_jobs` |
| 子 Agent 看不到父历史 | 设计如此；在 `context` 中提供必要事实 |

更多运行期错误见 [troubleshooting.md](./troubleshooting.md)。
