# v1.36.0 发布说明：状态闭环、持久层端口与 Runtime 薄化

> 状态：2026-12-17。schema v15（迁移 0012–0015）；外部公共字段兼容。

## Added

- TurnDelivery/outbox 双向关联、claim lease、outbox 终态同步与启动 reconciler；
- approval_notifications 持久化模型、Gateway 数据库审批 worker 与审批投影；
- 异步 JSONL 审计导出游标、canonical audit 单事务写入；
- Gateway/Cron/AgentOps/Telemetry 持久层端口与 typed-nil 保护；
- SessionLifecycle resolver、强制进程 owner、后台 supervisor 与更强耦合度门禁；
- 迁移 0015 approval notification 外键。

## Changed

- Gateway 不再依赖 session 事件订阅和旧回复路径；
- Runtime contract/reload 拆到 `runtime_contracts.go`，内部配置读取不再每次深拷贝；
- `localapitest` 移除导出聚合接口，pairing 写命令加锁；
- 工具栈装配统一到 ExecutionStackFactory。

## Limits

- `ops/backup`、`ops/doctor`、`sessionadmin` 仍为显式 SQLite storage/diagnostic adapters；
- 真实平台、Docker 与 72h soak 仍需发布后验收。
