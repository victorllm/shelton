# v1.39.0 发布说明：kernel Runtime 端口与事件/会话基础迁移

> 状态：2026-12-17。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- kernel Runtime 端口扩展：
  - `RuntimeStore`、`ToolRuntime`、`ApprovalService`、`RunnerFactory`、`ToolStackHandle`、`EventSink`、`PolicyAuthorizer`；
- kernel `SessionCache` 泛型缓存与 reaper registry；
- kernel `ApprovalEventRouter`、`SessionEventSink`、`TurnStateSink`；
- `SessionLifecycleService.Exists` 与 `PublicSessionID`；
- AST 门禁：kernel Runtime 禁止 import app/localapi/gateway/dashboard/cron/subagent。

## Changed

- session cache/reaper registry 从 `internal/app/sessionregistry` 迁入 `internal/app/kernel`；
- approval event router、turn state sink、session event sink 迁入 kernel；
- session exists / public session ID 查询通过 kernel `SessionLifecycleService`；
- session lifecycle 与 kernel 测试补充；
- v1.39 plan 记录已完成项与 `[~]` 偏差。

## Limits

- P0-2 仅完成基础端口与组件迁移：session actor 实际接入、submit/queue/interrupt/subscribe、resolve/open/new/messages、resume/fork/archive/unarchive/delete、model state/switch 以及 contract session/model/command service 实现仍在 `internal/app`；
- `runtime.go` / `runtime_contracts.go` 中的 Runtime 核心字段与业务方法尚未完全迁出，app service bridges/background 仍依赖 app Runtime 状态；
- `docs/v1.39.0-plan.md` 已将上述任务保留为 `[~]` 并记录 Delivery notes；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test -race ./internal/agent ./internal/app/kernel
make docs-check
make gate
make release-smoke
```
