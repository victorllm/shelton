# v1.50.0 发布说明：P0-2 kernel端口与基础迁移收口

> 状态：2026-12-17。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- kernel `SessionDeps` 端口与审批视图投影；
- kernel `SessionLifecycleService` 稳定/公开 ID、Record、Conversation、Messages、StableEventID 查询；
- kernel `QueueStore`、`ModelCatalog`、`ContractServices` 端口；
- kernel `NewID` 辅助与 `SessionDeleteCloseTimeout` 常量；
- kernel 事件路由、turn state sink、session state、模型 catalog、contract bundle 单元测试。

## Changed

- app session 查询 helper 统一路由到 kernel 生命周期服务；
- 旧 `newID` 调用改由 kernel `NewID` 提供；
- session delete 关闭超时由 kernel 常量化；
- 计划记录部分迁移项与偏差。

## Limits

- P0-2 仍未完全完成：runtimeSession runner/watch/adopt/close、session actor/cache 实际接入、Submit/SubmitContent/queue、Interrupt/Subscribe、Resolve/Open/New/Messages、Resume/Fork/Archive/Unarchive/Delete、ModelState/SwitchModel 和 ContractSession/Model/Command 主实现仍在 `internal/app/runtime.go` 与 `runtime_contracts.go`；
- 这些内容在 `docs/v1.50.0-plan.md` 保留为 `[~]` 并列为下一迁移切片；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/agent ./internal/app/kernel
make docs-check
make gate
make release-smoke
```
