# v1.51.0 发布说明：P0-2 kernel 端口、查询与适配器增量收口

> 状态：2026-12-17。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- kernel `QueueSourceFor`、`SessionDeletingError`、`MapApprovalError` 辅助；
- kernel `SessionDeps`/SessionState/ContractRef 测试；
- kernel `SessionEventSink`、`ApprovalEventRouter`、`SessionCache`、`SessionLifecycleService`、`ModelCatalog`、`ContractServices` 补充测试；
- app kernel adapter boundary 测试。

## Changed

- app 的队列来源分类、session deleting 错误、approval 错误映射改由 kernel 实现；
- session lifecycle 查询 helper 继续通过 kernel `SessionLifecycleService`；
- 文档/计划同步 v1.51.0 部分迁移状态。

## Limits

- P0-2 仍未完全完成：`runtimeSession` runner/watch/adopt/close、session actor/cache 运行时所有权、Submit/SubmitContent/queue、Interrupt/Subscribe/events、Resolve/Open/New/Messages/SessionStatus、Resume/Fork/Archive/Unarchive/DeleteSession、ModelState/SwitchModel、ContractSession/Model/Command 服务实现仍在 `internal/app/runtime.go` 与 `runtime_contracts.go`；
- 这些项在 `docs/v1.51.0-plan.md` 中保留为 `[~]`，下一批应以完整 vertical slice 继续迁移；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/agent ./internal/app/kernel
make docs-check
make gate
make release-smoke
```
