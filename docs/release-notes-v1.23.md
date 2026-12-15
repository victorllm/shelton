# v1.23.0 发布说明：snapshot/config 版本进入审计

> 状态：2026-12-15。schema v7 → v8（新增 tool_audit 版本列）；外部协议 additive。

## Added

- `ToolAuditRecord` / `AuditEvent` 新增 `config_revision`、`tool_snapshot_version`、`runtime_started_at`；
- Runner 在 turn 开始绑定版本上下文，同一 turn 内工具调用使用同一 snapshot/config 版本；
- JSONL `tool.call` 审计写入版本字段；
- SQLite migration 0008：`tool_audit` 新增版本列；
- `audit query` 返回新增字段，旧行默认 0/NULL。

## Changed

- `RuntimeSettings` 保留 `StartedAt`，reload 保留 runtime_started_at；
- tool audit 写入/查询兼容旧数据。

## Limits

- 版本字段仅用于追溯，不改变工具/审批/会话行为；
- 不记录配置内容或密钥。

## Verification

```text
go test ./...
make check
make gate
make release-smoke
```
