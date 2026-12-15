# v1.16.0 发布说明：内部契约统一（不删旧）

> 状态：2026-12-15。零迁移，schema 仍 v7；无外部 wire 协议变化；无新增必需配置项。

## Added

- 新增 `internal/contract` 内部契约包：
  - `SessionService`
  - `CommandService`
  - `EventStream`
  - `ModelService`
  - `SessionRef` / `Event` / `CommandRequest` / `ModelState`
- App 契约实现：`ContractSessionService` / `ContractCommandService` / `ContractModelService`。
- Local API 契约路由：
  - session submit/status/resolve/open/messages/stop/lifecycle
  - events stream、command endpoint
  - model catalog/state/switch
- gateway control plane 的 submit/subscribe/history seed 走契约。
- `shelton_deprecated_path_total{path=...}` 固定枚举计数器。
- `docs/deprecations.md` 记录旧路径和清理目标。
- 契约、命令/事件适配、模型状态和 Local API 对照测试。

## Changed

- Local API 与 gateway control plane 在契约存在时优先走统一服务；
- 旧 Runtime 方法、旧 HTTP/SSE/ACP/Telegram/Webhook 协议保持兼容；
- archived session 的 status 行为、事件字段映射、命令响应字段保持。

## Limits

- v1.16 不删除任何旧路径；
- legacy gateway router（`gateway.control_plane.enabled=false`）仍保留并计数；
- standalone chat 与 attach 旧客户端命令 fallback 仍保留；
- ACP 仍通过 Local API 适配层工作；
- 双 listener、v2 WebSocket、schema 变化不在本版本范围内。

## Verification

```text
go test ./...
make check
TestContractSessionEventAndModelServices
TestContractCommandServiceStatusAndUnknown
TestLocalAPIContractMatchesRuntime
TestACPMultiEntrySessionLifecycleEndToEnd
```
