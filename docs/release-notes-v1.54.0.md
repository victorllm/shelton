# v1.54.0 发布说明：ContractCommandService 垂直迁移与 V2/V3 基础收口

> 状态：2026-12-18。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- kernel transport-neutral Command ports：`CommandPlane`、`CommandPlaneResult`、`CommandPlaneProvider`、`PublicSessionIDResolver`；
- kernel `ContractCommandService` 完整实现；
- app `command_plane_adapter.go` 将 `localCommandPlane` 适配为 kernel port；
- kernel `SessionRuntimeState`：model/sessionIDs/closed/LRU/last-turn/tools 状态与纯状态方法；
- V2/V3 read-path、concurrency、queue/model/contract port 测试补充。

## Changed

- `Runtime.ContractCommandService()` 返回 kernel 实现，app 旧 `contractCommandService`/`contractCommandPlane` 业务实现删除；
- app `runtimeSession` 状态字段迁移到 kernel `SessionRuntimeState`；
- session approval view 路由到 kernel state；
- `SessionReapInterval` 常量收口到 kernel。

## Limits

- V2 未完全完成：`runtimeSession` runner/watch/adopt/close、session 构造路径、session cache/reaper/eviction 运行时所有权仍在 `internal/app`；
- V3 未完全完成：Resolve/Open/New/Messages/SessionStatus/SessionQueue 主实现仍依赖 app runtimeSession/session cache；本轮完成的是 V3 计划与只读基线/端口测试；
- 遗留项在 `docs/v1.53.0-plan.md`、`docs/v1.54.0-plan.md` 以 `[~]` 记录；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/app/kernel
make docs-check
make gate
make release-smoke
```
