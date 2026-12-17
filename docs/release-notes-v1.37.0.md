# v1.37.0 发布说明：Policy V2 单一决策点

> 状态：2026-12-17。schema v16（迁移 0016）；外部公共字段兼容。

## Added

- `PolicyEngine` 成为所有模型工具调用的唯一 allow/deny/blocked 决策点；
- 工具 `PolicyDescriptor`/`Prepare` 契约、稳定 `RequestHash` 与私有执行闭包；
- 执行期 `ExecutionBinding` 将授权资源、session 与配置修订绑定到执行闭包；
- `policy.decision` canonical 审计事件、`tool_audit.decision_id` 关联与策略/审批等待/hash mismatch 指标；
- 迁移 0016：`tool_audit.decision_id` 与索引。

## Changed

- `approval.Broker` 收缩为 `approval.Service`：只做 UI、超时、session/always 授权状态机，不再分类命令或决定策略；
- shell/path/web/MCP/approval/headless/backend 规则统一在 policy evaluator；
- Registry 强制 Descriptor/Prepare 与 PolicyEngine；缺失策略时使用显式 fail-closed DenyAll；
- 所有内置工具和 MCP wrapper 移除 `internal/approval` 依赖及工具内审批 fallback；
- CLI audit query、Local API 与 Dashboard 统一读取 SQLite canonical audit；
- 执行层 PathGuard、NetGuard、硬黑名单和进程 owner 仅作纵深防御，不能放宽 policy allow。

## Compatibility

- 数据库 schema v15 -> v16；v1.36 及更早二进制不能直接读取新 schema，回滚前请先 `shelton backup`。
- `approvals.policy`、`command_allowlist`、`cron_mode` 的配置键保持不变，但由 `PolicyEngine` 读取评估，`ApprovalService` 不再解释这些键。
- MCP readOnly 注解保持不可信：默认仍要求审批；headless 下默认拒绝，不能凭注解自动放行。

## Validation

- `make check`、`scripts/gate.sh`、`make gate-full`、关键包 `go test -race`；
- 本地端到端（terminal/file/process/MCP）、docker/ssh backend 隔离、shadow/headless 矩阵、symlink/DNS/redirect TOCTOU 与跨 session 进程测试；
- 发布归档 `dist/` 通过 `sha256sum -c SHA256SUMS`，Release workflow 触发验证。
