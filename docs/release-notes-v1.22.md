# v1.22.0 发布说明：诊断、指标与 gate 收口

> 状态：2026-12-15。零迁移，schema 仍 v7；无外部协议变化。

## Added

- 固定诊断 check 名称注册表（offline/runtime）；
- doctor 与 healthz 诊断状态/名称共享适配；
- metrics 新增：
  - `shelton_config_revision`
  - `shelton_tool_snapshot_version`
  - `shelton_mcp_server_stale{server}`
- `make gate` 纳入 observability/diagnostics 测试。

## Changed

- doctor/healthz/metrics 统一状态词汇与无 secret 输出约束；
- 主 gate 入口继续为 `make check` / `make gate` / `make gate-full`。

## Limits

- 不改变现有 healthz/doctor JSON 字段；
- 不改变 session/tool/approval 语义；
- 无文件 watcher/双 listener。

## Verification

```text
go test ./...
make check
make gate
make release-smoke
```
