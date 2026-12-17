# v1.38.0 发布说明：AgentRunner 分解与 kernel Runtime 骨架

> 状态：2026-12-17。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- `internal/agent.turnRun`：单 turn 执行作用域；
- `turnJournal`：usage / tool audit / event / TurnDelivery 记录职责；
- `compactor`：history 准备、preflight/micro compaction 与摘要；
- `toolExecutor`：工具批量并行、取消、顺序、策略委托边界；
- `promptSnapshotCache`、`activeTurnGuard`：跨 turn 状态显式收口；
- `kernel.Runtime` ports/skeleton（RuntimeStore、SessionRegistry、ToolRuntime、ApprovalState、RuntimeDeps）；
- kernel `SessionLifecycleService`、`BoundedIDCache`、`BackgroundSupervisor`。

## Changed

- `Runner.RunTurn` 委托 `turnRun`，Runner 保留稳定 facade/配置/跨 turn 状态；
- prompt snapshot/attachment/budget helper 从 `runner.go` 拆到独立文件；
- app Runtime 的 Config/Settings/Paths/Logger 路由到 kernel Runtime core；
- session lifecycle facade、bounded ID cache、background supervisor 迁入 kernel；
- 迁移门禁更新为扫描分解后的 agent 文件中的 Invoke/Execute 约束；
- 新增 Runner state 单元测试与 race 验证。

## Limits

- P0-2 仅部分完成：session actor/cache/submit/queue/interrupt/subscribe 与 session lifecycle 主状态机仍在 `internal/app/runtime.go`；`runtime_contracts.go` 与 app service bridges 仍包含 Runtime 适配逻辑，尚未完成薄组合根迁移；
- 该部分已记录在 `docs/v1.38.0-plan.md` 的 `[~]` 项与 Delivery notes 中，作为下一批迁移目标；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/agent ./internal/app/kernel
make gate
make docs-check
make release-smoke
```
