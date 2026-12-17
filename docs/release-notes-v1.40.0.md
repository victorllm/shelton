# v1.40.0 发布说明：P0-2 剩余 Runtime 端口与基础收口

> 状态：2026-12-17。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- kernel `SessionDeps`/端口类型：TitleScheduler、SubagentCanceler、SessionHooks、PendingApprovalView；
- kernel `SessionLifecycleService` 查询方法：Record、Conversation、Messages、StableEventID；
- kernel `ModelCatalog` 与 `ContractServices` 端口；
- kernel `SessionEventSink`/`ApprovalEventRouter` 测试；
- kernel `TurnStateSink` 测试迁移；
- kernel settings revision helper。

## Changed

- app session 查询 helper 路由到 kernel `SessionLifecycleService`；
- app kernel store adapter 与 localapi conversion adapter 从 `runtime_contracts.go`/`runtime.go` 隔离到独立适配文件；
- v1.40 计划记录已完成项与 `[~]` 偏差。

## Limits

- P0-2 仍未完全完成：session actor 实际接入、submit/queue/interrupt/subscribe、resolve/open/new/messages、resume/fork/archive/unarchive/delete、model state/switch 以及 contract session/model/command service 实现仍在 `internal/app/runtime.go` / `runtime_contracts.go`；
- `runtime.go` 仍有大量 Runtime 核心状态/方法，app service bridges/background 仍依赖 app Runtime；
- 上述项在 `docs/v1.40.0-plan.md` 保留为 `[~]` 并列入下一迁移切片；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/agent ./internal/app/kernel
make docs-check
make gate
make release-smoke
```
