# 持久队列与恢复

> 状态：当前功能文档（自 v1.8/M12 引入；迁移 0006，当前 schema v8）。本地 actor
> 的排队消息落盘，正常关闭保留 `queued`，崩溃恢复时 `dispatched` 不重放。

## 1. 队列状态

| 状态 | 含义 | 重启行为 |
|---|---|---|
| `queued` | 已接受但尚未开始 turn | 恢复并执行 |
| `dispatched` | 已出队/开始 turn | 转 `interrupted`，不重放 |
| `completed` | turn 完成 | 按 retention 清理 |
| `canceled` | 被 `/new`、clear 或提交拒绝取消 | 保留审计后清理 |
| `failed` | turn 失败 | 保留审计后清理 |
| `interrupted` | 进程崩溃/重启时仍在运行 | 不重放，需重新提交 |

at-most-once：中断中的模型调用与工具副作用不会重放；用户重新提交会启动新
turn，而不是自动重试旧 turn。

## 2. 覆盖范围

- Runtime CLI/attach、Web chat、ACP 的本地 actor 队列会落盘。
- gateway `gw:*` 继续使用既有 `gateway_inbox/outbox`，不重复写本地队列。
- standalone `shelton chat` 的 actorless 顺序模式和 cron/subagent 尚未接入
  durable queue；仍使用各自现有恢复语义。
- 后台压缩扩展到 Runtime CLI/ACP/Web 交互式会话；cron/subagent 保持
  preflight/手动语义，standalone chat 仍按 preflight/手动处理。

## 3. 配置与命令

```yaml
agent:
  queue_retention_days: 30   # 终态行保留窗口；0 取默认 30
```

```bash
shelton session queue list <session-key> [--limit N] [--json]
shelton session queue clear <session-key> --yes [--json]  # 离线，需停止 serve
```

Local API：

```http
GET /local/sessions/{key}/queue?limit=100
```

只返回 id、来源、创建时间、附件数与正文长度，不返回正文。

## 4. 存储、附件与删除

- `session_queue` 表与 migrations 0006；`conversation_id` 外键级联。
- 附件 `ref` 计入 `AttachmentRefs`，retention/prune 不会删除 queued/dispatched
  消息仍引用的附件。
- `session delete` 级联删除 `session_queue`；`/new` 取消旧 key 的 queued 行。
- backup/restore 使用数据库快照，因此包含队列。

## 5. 安全与回滚

- 队列正文不写日志/审计；审计只记录 id/来源/状态/附件数/错误码。
- 不会因为恢复队列而自动批准审批；重启时未决审批标记 `interrupted`。
- v1.8 数据库 schema 为 v6；v1.7 二进制不能直接读取。回滚前使用 v1.7
  备份，或保留 v1.8 备份并在恢复时使用 v1.8。
- 恢复不会重放中断中的工具调用；需要用户重新提交。

## 6. P1 状态

- 未决审批重启时标记 `interrupted`；不伪造/自动恢复审批。
- 子 Agent 预算树尚未实现，留待后续版本；当前每个子 Agent conversation
  独立受预算约束。
