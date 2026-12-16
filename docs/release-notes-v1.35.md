# v1.35.0 发布说明：正确性边界与 Runtime 模块化

> 状态：2026-12-17。schema v11（迁移 0009–0011）；外部公共字段兼容。

## Added

- `turn_deliveries` 持久状态机与原子 queue+delivery 接受；gateway 回复由数据库 worker
  驱动，事件总线仅作实时提示；启动恢复扫描非终态投递。
- `internal/policy` 统一能力策略模型与 `ExecutionStackFactory`。
- `internal/app/sessionregistry`、`internal/app/toolruntime` 与 Runtime ReadModel。
- 迁移 0010 `session_bindings` 外键约束、迁移 0011 SQLite `audit_events`。
- 耦合度门禁：禁止 compat wrapper、超大核心文件、重复 Runner 装配和核心层 sqlite 依赖。

## Changed

- Local API 使用 contract services + 聚焦端口（SessionAdmin/Approval/Attachment/Queue/Audit/MCP/Config）。
- `runtime_core.go` 拆分退役为 `runtime.go`、`background.go`、`readmodel.go`。
- 后台进程按 session 隔离并随 session 关闭清理；profile 写命令统一加锁。
- `kernel.Settings` 深拷贝发布/读取；Dashboard 审计与 CLI 审计统一读 SQLite，JSONL 仅导出。

## Limits

- 部分既有 app 子包仍使用具体 sqlite 类型；后续继续按 port 收口。
- 真实 Docker、Telegram 与 72h soak 仍需发布前手工/平台验收。
