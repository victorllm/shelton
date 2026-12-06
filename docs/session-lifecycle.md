# 会话生命周期：list / show / delete

本文说明 `shelton session` 的会话管理命令（v1.3/M7-02）：只读列举与详情、
以 conversation 为单位的级联删除、退出码与安全边界。检索语法见
[m2-session-search.md](./m2-session-search.md)。

## 1. 命令

```bash
shelton session list [--limit N] [--source S] [--json]
shelton session show <session-id|session-key> [--json]
shelton session delete (--session <session-id|session-key> | --conversation <id>) \
  --yes [--dry-run] [--json]
```

通用 flag：`--home DIR`、`--profile NAME`、`--config FILE`。

`list` 默认 20 条、上限 200，按开始时间从新到旧。每条输出 session id、
conversation id、kind、source、model、状态、消息数、token 总数、估算成本、
起止时间与绑定 key；不读取、不输出消息正文。

`show` 接受 session 段 id 或 `session_bindings` 中的绑定 key。输出同一组
元数据，外加 conversation 信息（kind/title/workspace/parent）、按 conversation
汇总的 usage、全部绑定、压缩血缘（同一 conversation 的所有 session 段）与
相关子 Agent job 的状态。`*` 标记当前解析到的段。不打印 transcript。

```bash
shelton session list --limit 50 --source gateway
shelton session show cli:local:default
shelton session show sess-abc123 --json
```

`list`/`show` 用只读连接（`mode=ro` + `query_only`）打开 `state.db`，不取
profile 锁、不写数据库，因此可以在 `shelton serve` 运行时执行；它们也不会
创建 session、触发 turn 或修改 FTS。

## 2. 删除语义

删除以 **conversation** 为单位：`--session` 先解析到 conversation，压缩产生的
同一 conversation 的其它 session 段会一起删除。`--conversation` 直接指定。

`delete` 必须取得独占 profile 锁，因此需要先停止 `serve`；锁冲突沿用既有
PID 提示（可用 `shelton attach` 或先 `systemctl --user stop shelton`）。
不带 `--yes` 时命令拒绝执行（退出码 2）；`--dry-run` 不需要 `--yes`。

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

## 3. 退出码与错误

| 退出码 | 含义 |
|---|---|
| `0` | 成功（含空列表、dry-run） |
| `1` | 运行错误：目标不存在、profile 锁冲突、数据库/事务错误 |
| `2` | 参数错误：缺少选择器、同时给出两个选择器、缺 `--yes`、非法 limit/source |

删除冲突（活跃子 Agent 或非终态 gateway 队列）返回非零并以
`delete refused: ...` 说明原因；不会产生部分删除。

## 4. 兼容与限制

- 零迁移：schema 仍为 v5，v1.2.x 二进制可继续打开同一数据库；删除只修改
  既有表。
- 只支持一次删除一个 conversation；没有“清空所有会话”或按时间批量删除。
- `show` 不打印 transcript；查看消息请用 `session search` 或 attach/Dashboard。
- 审计写入是 best-effort：删除已提交后，若审计目录不可写，数据仍已删除，
  只会有告警缺失。
- `list`/`show` 不受 `serve` 影响；`delete`/`session search` 需要独占锁。

## 5. 验证

```bash
go test ./internal/store/sqlite -run 'TestListSessionSummaries|TestPreviewAndDelete|TestDeleteSession' -count=1
go test ./internal/app -run 'TestSession(List|Delete)' -count=1
go test ./cmd/shelton -run 'TestRunSession' -count=1
go test -race ./internal/store/sqlite ./internal/app ./cmd/shelton -count=1
```

测试全部使用临时 `SHELTON_HOME`，覆盖只读在线访问、删除拒绝/回滚、FTS 清理、
cron run 保留、审计不含正文与参数校验。
