# v1.34.0 发布说明：主流程拆分、迁移硬门禁与 ToolSnapshot 持久化

> 状态：2026-12-16。零迁移，schema 仍 v8；外部协议与稳定会话 ID 语义保持兼容。

## Added

- `internal/app/chatrt`、`localplane`、`gatewaycp`、`agentops`、`cronrt`、`curatorrt` 承接更多主流程与后台服务；
- `scripts/app-files-allow.json` 完整迁移 allowlist、forbidden 与 removed wrapper 清单；
- `check-migration --final`、AST 导入/符号守卫与 `make gate` 集成；
- `agentops.SnapshotService` 通过现有 `state_meta` 持久化 ToolSnapshot 元数据（version/config revision/runtime started/MCP server 状态），重启可恢复单调版本；
- `internal/store/sqlite` 新增 `StateMeta`/`SetStateMeta`/`StateMetaWithPrefix` 辅助。

## Changed

- 删除 `internal/app` 中 standalone chat、local command plane、gateway control plane/channels/recovery/outbox、tool stack、subagent/cron/curator、approval policy/always grants、audit events、health/metrics/retention/budget/dashboard 等旧文件；
- `contract_services.go` 内容并入运行核心；`sessionadmin`/`ops`/`gatewaycp` 等兼容 wrapper 全部删除，wrapper allowlist 归零；
- localapi/contract 服务继续通过显式服务与桥接层保持原有行为；
- MCP server snapshot 状态使用显式 server metadata；
- 文档同步 v1.34 迁移矩阵、完成记录与偏差说明。

## Limits

- Runtime/session/contract 核心已 consolidated 到 `internal/app/runtime_core.go`，尚未真正迁入 `internal/app/kernel`；
- `internal/localapi` 仍保留 `Runtime` 依赖用于剩余 runtime-only 端点；
- `agentops`、`gatewaycp`、`ops`、`ops/backup`、`ops/telemetry`、`sessionadmin`、`cronrt` 等子包仍直接使用 `store/sqlite` 类型；
- `internal/app` 仍包含运行时桥接文件（`runtime_core.go`、`service_bridge.go`、`gateway_bridge.go`、`local_plane_bridge.go`、`chat_entry.go`）；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键。

## Verification

```text
go test ./...
make docs-check
bash scripts/gate.sh
```
