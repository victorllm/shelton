# 会话生命周期：list / show / delete

本文说明 `shelton session` 的会话管理命令（v1.3/M7-02；v1.4/M8-03 增加在线
删除，M8-05 增加自动会话标题）：只读列举与详情、以 conversation 为单位的
级联删除、在线 `--online` 删除、退出码与安全边界。检索语法见
[m2-session-search.md](./m2-session-search.md)。

## 1. 命令

```bash
shelton session list [--limit N] [--source S] [--json]
shelton session show <session-id|session-key> [--json]
shelton session delete <session-id|session-key> [--online] --yes [--dry-run] [--json]
shelton session delete (--session <session-id|session-key> | --conversation <id>) \
  --yes [--dry-run] [--json]
```

通用 flag：`--home DIR`、`--profile NAME`、`--config FILE`。

`list` 默认 20 条、上限 200，按最近活动时间从新到旧，每个 conversation
只输出一行稳定会话视图（v1.26 起）。`session id` 是稳定公开 ID（conversation
的 root session 段），压缩/续写不会改变；不再输出 conversation id、绑定 key、
内部 segment id；不读取、不输出消息正文。

`show` 接受稳定 session id、旧 session 段 id、`session_bindings` 中的引用 key
或旧 conversation id（只读解析）。输出稳定会话元数据与 conversation
kind/title/workspace、按 conversation 汇总的 usage 与相关子 Agent job 状态；
内部绑定与压缩血缘不再出现在文本或 JSON 输出中。不打印 transcript。

### 自动会话标题（v1.4/M8-05）

交互会话（source 为 CLI，覆盖 CLI/ACP/Web chat/gateway 附着的会话）在首次
成功且未触发 `budget_exceeded` 的 turn 后异步生成一次标题：

- `auxiliary.title` 已配置时调用该辅助模型（15 秒超时、不重试；首条用户消息
  与首条 assistant 文本各截断 2 KiB 作为输入）；模型失败、返回空或输出未通过
  安全扫描时回退到首条用户消息首行的确定性标题。
- cron 与 subagent 会话不生成标题；已有标题（metadata 或旧列）永不覆盖。
- 每个 conversation 同时最多一个生成任务；模型输出清洗为单行、最多 40 rune。
- 标题写入 `conversations.metadata["title"]`（零迁移；当前 schema v8），
  `list`/`show` 与 Dashboard 优先展示它；没有 metadata 标题时回退到旧
  `conversations.title` 列。v1.3 二进制忽略该 metadata。
- 辅助调用产生的 usage 记入该会话，与实际服务的 provider/model 定价一致；
  未定价且启用成本上限时记录 `budget.cost_unknown`。失败只写日志，不影响 turn。

```bash
shelton session list --limit 50 --source gateway
shelton session show cli:local:default
shelton session show sess-abc123 --json
```

`list`/`show` 用只读连接（`mode=ro` + `query_only`）打开 `state.db`，不取
profile 锁、不写数据库，因此可以在 `shelton serve` 运行时执行；它们也不会
创建 session、触发 turn 或修改 FTS。

## 2. 离线删除语义

删除以 **conversation** 为单位：`--session` 先解析到 conversation，压缩产生的
同一 conversation 的其它 session 段会一起删除。`--conversation` 直接指定。

离线 `delete` 必须取得独占 profile 锁，因此需要先停止 `serve`；锁冲突沿用
既有 PID 提示（可用 `shelton attach` 或先 `systemctl --user stop shelton`）。
不带 `--yes` 时命令拒绝执行（退出码 2）；`--dry-run` 不需要 `--yes`。
默认（不带 `--online`）行为与 v1.3 完全一致。

单个写事务内按以下顺序执行：

1. 计算目标 conversation 及其子孙（`conversations.parent_conversation_id`
   或 `subagent_jobs.child_conversation_id`，当前深度 1）。
2. 相关 `subagent_jobs` 存在 `queued`/`running` 时拒绝（结构化冲突，零删除）。
3. 删除受影响 session 的 `approvals`、`tool_audit`。
4. 删除 `usage_events`、按 conversation 删除 `session_bindings`、按受影响
   session key 删除 `gateway_bindings`。
5. `cron_runs.session_id` 置 `NULL`，保留 run 历史。
6. 受影响 session key 的非终态 `gateway_inbox`/`gateway_outbox` 行存在时拒绝；
   终态行随删除清理，避免 payload 正文残留。
7. 删除已终态的相关 `subagent_jobs`。
8. 删除 `messages`（FTS 触发器同步清理索引），按压缩/父子深度从深到浅删除
   `sessions`，最后删除 `conversations`。
9. 校验各表受影响行为零；失败则整体回滚。提交后写一条 `session.deleted`
   审计行（id 与各表计数，不含正文）。

保留项：`gateway_principals`、`gateway_events`（观测摘要）、cron job 本身与
run 历史，以及其它 conversation 的数据。删除不可恢复；执行前建议先
`shelton backup`（CLI 在文本模式下也会提示）。

```bash
# 预览将删除的行数，不写任何数据
shelton session delete --session cli:local:old --dry-run

# 实际删除（需先停止 serve）
shelton session delete --conversation conv-abc123 --yes
```

`--json` 输出 `model.SessionDeletePlan`：目标 id、受影响的 conversation/
session/key 列表与 `counts`（conversations、sessions、messages、usage_events、
session_bindings、gateway_bindings、approvals、tool_audit、subagent_jobs、
cron_runs_cleared、gateway_inbox、gateway_outbox）。`--dry-run` 与真实删除
使用同一选择逻辑，因此计数一致。

## 3. 在线删除（`--online`）

在线模式通过正在运行的 `shelton serve` 的 Local API 删除，不取 profile 锁、
不直接打开数据库写连接：

```bash
# Unix socket（默认从 profile 配置解析）
shelton session delete cli:local:old --online --dry-run
shelton session delete cli:local:old --online --yes

# 回环 TCP：显式地址 + token（或 --token-file）
shelton session delete <session-id> --online --server http://127.0.0.1:8765 \
  --token "$TOKEN" --yes
```

`--socket PATH` 覆盖 Unix socket；`--server URL` 选择 TCP。TCP token 缺省时
从 `<run>/api.token` 读取，与 attach 相同。`--online` 只接受 session id 或
binding key，不支持 `--conversation`。

标识符解析：合法 session key 直接使用；否则先通过只读 `session show`
（`OpenReadOnly`，不取 profile 锁）把 session id 解析为绑定 key。因此 id→key
解析在 serve 运行时也可用，且不会创建会话。

在线端点：`POST /local/sessions/{key}/delete`，请求体
`{"confirm":true,"dry_run":false}`；TCP 仍需常规 Bearer 认证。

- `--dry-run` 不需要 `--yes`，服务端零写入，返回与离线删除相同的 plan。
- 真实删除必须同时满足 CLI `--yes` 与服务端 `confirm:true`；缺失任一即拒绝。
- 仅当会话没有在途工作时才执行：Actor 必须 resident 且 idle、无排队消息、
  无在线 SSE 订阅者、无 pending 审批、无未完成子 Agent 批次、相关
  `gateway_inbox`/`gateway_outbox` 无终态外行，且没有另一个 resident key
  绑定同一 conversation。任一条件不满足返回 409 与 `delete refused: ...`。
- 删除期间该 key 被标记为 deleting：新的 Submit/Subscribe/命令返回
  `SESSION_DELETING`（HTTP 409），不会重建绑定或写入半删状态；新消息在下一次
  请求时创建全新 conversation。
- 级联、零残留校验与审计（`session.deleted`，仅 id/计数）复用离线的单事务
  实现；事务失败整体回滚、清除 deleting 标记，Actor 在下次请求时惰性重建。
- serve 未运行或不可达时返回退出码 1，并提示：停止 `serve` 后用离线模式，
  或先启动 serve；不会静默回退到离线模式。

## 4. 退出码与错误

| 退出码 | 含义 |
|---|---|
| `0` | 成功（含空列表、dry-run） |
| `1` | 运行错误：目标不存在、profile 锁冲突、数据库/事务错误 |
| `2` | 参数错误：缺少选择器、同时给出两个选择器、缺 `--yes`、非法 limit/source |

删除冲突（活跃子 Agent 或非终态 gateway 队列）返回非零并以
`delete refused: ...` 说明原因；不会产生部分删除。

## 5. 兼容与限制

- 零迁移：schema 仍为 v8；删除与稳定 ID 视图都不新增表/列，旧二进制与旧
  数据库可继续互开。
- 只支持一次删除一个 conversation；没有“清空所有会话”或按时间批量删除。
- `show` 不打印 transcript；查看消息请用 `session search` 或 attach/Dashboard。
- 审计写入是 best-effort：删除已提交后，若审计目录不可写，数据仍已删除，
  只会有告警缺失。
- `list`/`show`/`search` 使用只读连接，不受 `serve` 影响；离线 `delete` 需要
  独占锁，在线 `--online` 需要 serve 可达。
- 稳定 ID 规则：conversation 的 root session id 永不因压缩/resume 变化；
  fork 创建新 conversation 因而得到新稳定 ID；旧 segment id / key / conversation
  id 继续可作为输入解析。
- 管理/审计输出例外：`session delete` 的 plan/审计 JSON 与 `session search --json`
  仍保留内部 conversation/session 段 id 用于级联删除与检索追溯；默认用户视图
  与 `session list/show` 不再输出这些字段。完整分级与字段白名单见
  [architecture-contracts.md](./architecture-contracts.md)。
- 在线删除要求会话当前 idle；长时间运行的 turn、排队消息或在线事件流需要先
  停止/断开。ACP/Web chat/attach 断开后子进程或 SSE 仍可能短暂占用会话。

## 6. 验证

```bash
go test ./internal/store/sqlite -run 'TestListSessionSummaries|TestPreviewAndDelete|TestDeleteSession' -count=1
go test ./internal/app -run 'TestSession(List|Delete)|TestRuntimeDeleteSession|TestSessionDeleteOnline' -count=1
go test ./cmd/shelton -run 'TestRunSession' -count=1
go test -race ./internal/store/sqlite ./internal/app ./cmd/shelton -count=1
```

测试全部使用临时 `SHELTON_HOME`，覆盖只读在线访问、删除拒绝/回滚、FTS 清理、
cron run 保留、审计不含正文、在线 dry-run/真实删除、id→key 解析、
serve 不可达提示、运行中 turn/排队/订阅者/审批/子 Agent/gateway 队列/
并发删除/共享 conversation 的拒绝矩阵与参数校验。

## durable queue

从 v1.8 起，Runtime CLI/attach、Web chat 与 ACP 的本地排队消息保存于
`session_queue`（schema v6）；`session delete` 按 conversation 级联删除这些
行，`/new` 取消旧 key 的 queued 行。队列正文不写日志/审计，`dispatched`
行在崩溃重启后标记 `interrupted`，不重放。详见
[durable-automation.md](./durable-automation.md)。

## 4. Resume / Fork / Archive（v1.12/M17）

v1.12 在原有 list/show/delete 之上增加 conversation 级恢复、分支与归档。
这些操作通过运行中的 `shelton serve` Local API 执行；CLI 需要在 serve 运行时
使用在线模式（默认 Unix socket，支持 `--server`/`--token-file`）。

```bash
shelton session resume <session-id|key> --key <session-key> [--switch] [--json]
shelton session fork <session-id|key> --key <new-key> [--title T] [--before msg-id] [--json]
shelton session archive <session-id|key> --yes [--reason TEXT] [--json]
shelton session unarchive <session-id|key> [--json]
shelton session list --include-archived
```

语义：

- **Resume**：绑定 key 到 conversation 的 active segment；压缩段跟随 active
  child；interrupted 先 reactivate；ended 在同一 conversation 下创建新的
  `source=resume` 续写 segment，旧 segment 不改写；
- **Fork**：从最后一个完整 turn（或 `--before` 指定的 message id）复制
  transcript 到新 conversation；不复制 usage/approvals/queue/gateway binding；
- **Archive**：conversation 级隐藏，不删除消息/FTS/usage/audit；archived key
  不能直接 Chat，需先 unarchive；
- **Unarchive**：恢复可见，不自动 Resume；
- key 已绑定其他 conversation 时，Resume 需要 `--switch`，并结束旧 active
  segment（`end_reason=resumed_other`）。

`delete` 仍是永久级联删除；Archive 不能替代备份。Dashboard Sessions 详情提供
Resume / Fork / Archive 操作；`session/*` 写操作需要 Bearer 认证，Dashboard
沿用同源与 CSRF 保护。
