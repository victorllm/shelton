# v1.33.0 发布说明：迁移硬门禁、事件与 MCP 状态改进

> 状态：2026-12-16。零迁移，schema 仍 v8；外部协议与稳定会话 ID 语义保持兼容。

## Added

- `scripts/app-files-allow.json`：`internal/app` 非测试文件允许清单与 forbidden/removed wrapper 记录；
- `scripts/check-migration`：校验 app allowlist、未登记文件、removed wrapper 回归；
- `scripts/check-ast`：AST 检查 contract/legacy adapter/localapi 与核心包 sqlite 直接依赖边界；
- 迁移门禁接入 `make gate`；
- MCP server 真实状态（`ok`/`stale`/`failed`/`pending`）与最近成功时间记录。

## Changed

- 移除事件转发路径中的稳定 ID fallback SQLite 查询；内部事件流适配器迁移到 `kernel` 并删除 `contract_bridge.go`；
- `localapi` 构造依赖校验集中化，legacy adapter 继续局限在 `localapitest`；
- localplane 迁移 skill expander/command state 适配；
- chatrt 迁移 slash 命令解析；
- gatewaycp 迁移 contract message 投影；
- agentops 迁移 tool availability map 复制；
- `runtime_settings.go` 合并进 runtime shell；
- session lifecycle 直接使用 kernel session resolver；
- `gatewaycp_compat.go` 退出 wrapper 名单；
- 文档同步迁移门禁、事实源与任务状态。

## Limits

- 主流程文件（`local_control_plane.go`、`chat*.go`、`gateway_control_plane.go`、`tools.go`/`workspace_stack.go`、`runtime*.go`、`session_*.go`、`contract_services.go`）仍在 `internal/app`；本版多项 `[~]` task 仅完成安全增量，未达到旧实现删除标准；
- `localapi.Server`/`NewServer` 仍需要 Runtime 服务剩余非 contract endpoints；
- 非 kernel 的多个核心子包仍直接依赖 `store/sqlite`；
- `docs/v1.33-plan.md` 已如实标记 `[~]` 与剩余工作；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
