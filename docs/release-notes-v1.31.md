# v1.31.0 发布说明：contract/localapi 边界收口与依赖 allowlist

> 状态：2026-12-16。零迁移，schema 仍 v8；外部协议与稳定会话 ID 语义保持兼容。

## Added

- `kernel.SettingsStore`：Runtime 唯一不可变配置快照来源；
- `scripts/app-deps-allow.json` 与完整 `check-deps` allowlist：显式子包依赖边、wrapper 冻结清单；
- 公共 `kernel.PublicEventStream` 与 `SessionState.ContractRef()`；
- MCP `Manager.ServerStates()`：显式 server 元数据，不再从 `mcp__<server>__<tool>` 名称前缀推断；
- `localapi.NewLegacyServer`：显式兼容构造入口，测试/旧嵌入调用不再隐式回退。

## Changed

- `contract_services` 不再 import `localapi`；localapi 类型转换集中到 `contract_bridge.go`；
- `localapi.NewServer` 要求显式 `ContractSession`/`ContractModel`/`ContractCommand`，生产装配不再自动注入 runtime adapters；
- `Runtime.Config()` 返回隔离拷贝，避免调用方修改运行中配置快照；
- ToolSnapshot 明确 runtime-scoped 版本语义（运行时内单调、重启重置，审计由 `runtime_started_at` 关联）；
- `localCommandPlane` 审批策略 helper 迁入 `localplane`；
- `chatrt` 命令 action 分类迁入 chatrt；
- outbox delivery sender 迁入 `gatewaycp`；
- `subagent` notice deliverer 迁入 `agentops`；
- 删除 `sessiontitles_compat.go` wrapper。

## Limits

- 本轮仍为渐进式拆分：standalone chat、gateway control plane 主流程、local command plane 主流程、tool/workspace stack 与 runtime session lifecycle 的其余强耦合部分仍留在 `internal/app`；其余 compat wrapper 仍按 allowlist 冻结并逐步 burn-down；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
