# v1.30.0 发布说明：契约与状态收口、依赖边界强化

> 状态：2026-12-16。零迁移，schema 仍 v8；公共协议行为保持兼容。

## Added

- `contract.InternalEvent` / `InternalEventStream` 与公共 `contract.Event` 身份分离；
- `kernel.SessionResolver` / `SessionState` 收口内部会话解析；
- `agentops.SnapshotService` 统一 ToolSnapshot 发布/读取归属；
- `contract.QueueItem` / `QueueStatus` 共享 DTO；
- `scripts/check-deps.go`：基于 `go list` 的依赖边检查，禁止 app 子包反向依赖与核心子包依赖 `localapi`，并冻结兼容 wrapper 文件清单；
- `internal/app/ops/backup` 与 `ops/telemetry` 子包。

## Changed

- Runtime 只使用不可变 `RuntimeSettings` 快照作为配置事实源；
- `contract_services` 不再直接访问 `runtime.store`，统一通过 session resolver；
- Local API/网关事件构造分离公共稳定 ID 与内部 segment/conversation 身份；
- `limits` 迁移到 `ops`，命令 effect 迁移到 `localplane`，gateway recovery 迁移到 `gatewaycp`；
- 同步 `CLAUDE.md`、`ARCH.md`、`design.md` 状态说明与 `check-docs` 根架构文档检查。

## Limits

- 本轮仍为渐进式拆分：gateway control plane 主流程、local command plane 主流程、standalone chat runtime、tool stack 与 runtime Session 生命周期仍保留在 `internal/app`，继续通过现有 wrapper 保持兼容；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键；
- 公共稳定会话 ID、字段白名单和既有协议保持兼容。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
