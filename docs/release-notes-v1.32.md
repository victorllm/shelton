# v1.32.0 发布说明：localapi 收口、事件身份与继续核心拆分

> 状态：2026-12-16。零迁移，schema 仍 v8；外部协议与稳定会话 ID 语义保持兼容。

## Added

- 源端稳定事件身份字段与缓存，普通事件转发路径不再依赖逐事件稳定 ID 查询；
- 显式 `config.Config.Clone()` 作为 Runtime 配置快照隔离拷贝；
- `kernel.SessionResolver.ResolveConversation`、`kernel.NewActiveSessionState` 与 `kernel.Binding` 消费侧类型；
- `localapi/localapitest` 测试/嵌入兼容包，承载旧 runtime adapters；
- `scripts/app-deps-allow.json` 继续收紧（kernel 不再直接依赖 `store/sqlite`）。

## Changed

- `contract_bridge.go` 移除全部 `localapi` 依赖；生命周期、模型状态与事件流转由 contract/kernel 类型承载；
- `localapi` 生产源码移除 runtime adapters；旧适配器仅存在于 `localapitest`；
- `internalEventStream` 修复关闭阻塞与错误传播语义；
- 审批门策略迁移到 `localplane`；
- chat IO/输出格式化迁移到 `chatrt`；
- inbound/outbound gateway 消息 helper 迁移到 `gatewaycp`；
- MCP reload snapshot 元数据转换迁移到 `agentops`；
- 删除 `kernel_compat.go` wrapper；wrapper allowlist 继续缩小；
- 文档统一：`design.md` 仅作历史参考，当前实现事实以 `ARCH.md` / `docs/architecture-contracts.md` 为准。

## Limits

- 本轮仍为渐进式迁移：`local_control_plane.go`、`chat*.go`、`gateway_control_plane.go`、`tools.go`/`workspace_stack.go` 与 Runtime/session lifecycle 的强耦合主流程尚未全部删除并迁出 `internal/app`；`localapi.NewServer` 仍要求 `Runtime` 以服务剩余非 contract endpoints；其余 compat wrapper 继续按 allowlist 冻结；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
