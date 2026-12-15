# v1.29.0 发布说明：internal/app 模块化拆解

> 状态：2026-12-16。零迁移，schema 仍 v8；无外部协议/配置行为变化。

## Added

- 新增 `internal/app` 子包：
  - `ops`：备份/profile/锁/附件/磁盘运维、doctor、诊断适配、审计、usage、metrics 直方图、日志尾部读取；
  - `sessionadmin`：会话 CLI 查询/导出/删除/队列/搜索与授权存储；
  - `sessiontitles`：自动会话标题生成；
  - `gatewaycp`：gateway 配置辅助、discovery endpoint、Local Gateway event reader；
  - `chatrt`：流式事件渲染与共享命令格式化；
  - `localplane`：审批主体上下文、private-only 策略与错误映射；
  - `agentops`：workspace policy、MCP setup、skills CLI、checkpoint、执行环境；
  - `kernel`：RuntimeOptions/RuntimeSettings、session cache policy、turn counters 核心类型；
- `runtime.go` 按职责拆分：`runtime_cache.go`、`runtime_curator.go`、`runtime_events.go`、`runtime_lifecycle.go`、`runtime_session.go`、`runtime_submit.go`；
- `check-boundaries.sh` 新增门禁：`internal/app` 子包不得 import `internal/app`。

## Changed

- 原 `app` 公开函数/类型保留薄兼容包装，外部入口行为不变；
- 运行时核心仍位于 `internal/app` composition root，已为后续继续迁移（gateway control plane、standalone chat runtime、local command plane、agent tool stack、runtime orchestration）建立包边界与依赖方向。

## Limits

- 本轮为渐进式拆分：部分 Runtime 强耦合实现仍保留在 `internal/app`，通过现有 wrapper 对外保持兼容；
- 零迁移，schema 仍 v8；不新增 schema/config 键、第三方依赖或 cgo；
- 不改变 Local API/ACP/CLI/Dashboard/gateway 协议与稳定会话 ID 语义。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
