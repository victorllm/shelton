# Changelog

本项目的主要变更记录在此文件。格式参考
[Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循
[Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [Unreleased]

### Added

- Dashboard 的用户与 assistant 消息支持安全 Markdown 子集渲染：标题、列表、
  代码块、引用、链接、删除线和简单表格；不渲染原始 HTML、图片或外部嵌入。
- 流式输出在 turn 完成后转换为 Markdown，历史 transcript 与 Chat 共用同一渲染器。
- Dashboard 移动端适配：Sessions 列表/详情单页切换、表格卡片化、表单压缩、
  安全区域与软键盘处理。
- Chat 输出区改为随内容自动增长，超过上限后在内部滚动，不再始终占满视口。
- Dashboard 改为 Chat-first：默认 `#/chat`，桌面分组侧边栏，移动端抽屉与底部导航，
  侧边栏显示最近会话及连接/版本状态。

## [1.56.0] - 2026-12-18

v1.56.0 G1–G10 kernel 垂直迁移与收口。

### Added

- kernel-owned session runtime state/cache/构造/runner/watch/actor/queue；
- kernel-owned read lifecycle、submit/queue/attachments、interrupt/subscribe、stable event ID；
- kernel-owned resume/fork/archive/unarchive、delete session；
- kernel-owned model state/catalog/switch 与 ContractSession/Model/Command services；
- app `runtime_session_adapter.go` / `runtime_model_adapter.go` / `session_deps_adapter.go` 与结构门禁；
- 文档同步与 G10 race/gate/release-smoke 验证证据。

### Changed

- app `runtime.go` 收薄为 composition/process/Runtime facade，旧 contract service 实现与 session/model 业务实现删除或收薄；
- 保留 v1.55.0 历史发布说明与 32 个任务增量提交。

### Limits

- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键或外部协议字段。
- 发布级行为未改变；本版本聚焦内部架构边界与可验证性。

## [1.55.0] - 2026-12-18

v1.55.0 半迁移增量与执行计划落地。

### Added

- v1.55.0 G1–G10 执行计划与 32 个任务契约增量提交。

### Limits

- CP-G1 未完全通过，V2–V10 主状态机仍在 `internal/app`；零迁移，schema 仍 v16。

## [1.54.0] - 2026-12-18

v1.54.0 ContractCommandService 垂直迁移与 V2/V3 基础收口。

### Added

- kernel CommandPlane ports 与 ContractCommandService；
- kernel SessionRuntimeState 与 V2/V3 基础测试；
- app command_plane_adapter。

### Changed

- app ContractCommandService 切换到 kernel 实现并删除旧服务；
- runtimeSession 状态迁移到 kernel SessionRuntimeState；
- SessionReapInterval 收口到 kernel。

### Limits

- V2 runtimeSession runner/watch/close、session 构造、cache/reaper 所有权未完成；
- V3 Read Lifecycle 主实现仍依赖 app；零迁移，schema 仍 v16。

## [1.51.0] - 2026-12-17

v1.51.0 P0-2 kernel 助手、端口测试与文档状态同步。

### Added

- kernel QueueSourceFor、SessionDeletingError、MapApprovalError；
- kernel event/cache/lifecycle/model/contract 补充测试与 app adapter boundary 测试。

### Changed

- app 队列来源/删除错误/审批错误映射改由 kernel 提供；
- 文档同步 v1.51.0 迁移状态。

### Limits

- Runtime session/lifecycle/contract 主状态机仍在 internal/app；零迁移，schema 仍 v16。

## [1.50.0] - 2026-12-17

v1.50.0 P0-2 kernel 端口与基础迁移收口。

### Added

- kernel SessionDeps/事件/查询/队列/模型/contract 端口与测试；
- kernel NewID、SessionDeleteCloseTimeout。

### Changed

- app session 查询 helper 路由到 kernel lifecycle service；
- newID/delete timeout 收口到 kernel；
- 文档与计划记录 partial 状态。

### Limits

- runtimeSession/session actor/submit/queue/lifecycle/model state/contract 主实现仍在 internal/app；
- 零迁移，schema 仍 v16。

## [1.40.0] - 2026-12-17

v1.40.0 P0-2 kernel Runtime 端口与基础收口。

### Added

- kernel SessionDeps/ports、SessionLifecycleService 查询方法、ModelCatalog/ContractServices 端口；
- kernel event routing/turn state sink 测试。

### Changed

- app session query helpers 路由到 kernel生命周期服务；
- app kernel store/localapi adapters 隔离；
- 文档与计划记录 partial 状态。

### Limits

- session actor/submit/queue/lifecycle/model state/contract services 主实现仍在 internal/app；
- 零迁移，schema 仍 v16。

## [1.39.0] - 2026-12-17

v1.39.0 kernel Runtime ports、session cache 与事件路由基础迁移。

### Added

- kernel Runtime ports：RuntimeStore/ToolRuntime/ApprovalService/RunnerFactory/ToolStackHandle/EventSink/PolicyAuthorizer；
- kernel `SessionCache`、`ApprovalEventRouter`、`SessionEventSink`、`TurnStateSink`；
- SessionLifecycleService `Exists`/`PublicSessionID`；
- kernel Runtime import AST 门禁。

### Changed

- session cache/reaper registry 迁入 kernel；
- approval/turn/session event sink 迁入 kernel；
- session exists/public session ID 通过 kernel lifecycle service；
- 补充 kernel 测试并更新 v1.39 计划偏差记录。

### Limits

- session actor/submit/queue/lifecycle/model state/contract services 主实现仍在 internal/app；
- 零迁移，schema 仍 v16。

## [1.38.0] - 2026-12-17

v1.38.0 AgentRunner 分解与 kernel Runtime 骨架。

### Added

- `turnRun`、`turnJournal`、`compactor`、`toolExecutor`；
- `promptSnapshotCache`、`activeTurnGuard`；
- kernel Runtime ports/skeleton、SessionLifecycleService、BoundedIDCache、BackgroundSupervisor。

### Changed

- Runner 拆分为 facade + 单 turn 协作组件；
- app Config/Settings/Paths/Logger 通过 kernel Runtime core 访问；
- session lifecycle facade、ID cache、background supervisor 迁入 kernel；
- 迁移门禁适配分解后的 agent 文件。

### Limits

- P0-2 Runtime 核心迁移仅完成骨架与部分服务，session actor/submit/lifecycle 仍在 app；
- 零迁移，schema 仍 v16。

## [1.37.0] - 2026-12-17

v1.37.0 Policy V2：唯一策略决策点、执行期资源绑定与统一策略审计。

### Added

- `PolicyEngine` 唯一决策管线：shell/path/web/MCP/approval/headless/backend 隔离评估器与单调约束聚合；
- 不可变工具 `Descriptor`、`Prepare` 事实归一化、`RequestHash` 与 `ExecutionBinding`；
- `approval.Service`（原 Broker 策略职责移除）只处理审批 UI、等待/超时、session/always grant；
- 迁移 `0016_policy_decision_id`，规范化 `policy.decision` 审计事件与 `tool_audit.decision_id` 关联；
- 策略指标：决策结果、审批等待、执行资源 hash mismatch、shadow mismatch 计数；
- 进程 session owner、PathGuard、NetGuard 与硬黑名单的执行期纵深防御和 TOCTOU 测试。

### Changed

- 所有内置工具与 MCP 工具不再导入 `internal/approval`，也不再自评 `RequiresApproval`/`Risk`；
- Registry 构造强制 PolicyEngine（缺省注入 fail-closed DenyAll），注册要求 Descriptor 与 Prepare；
- 所有入口经 `ExecutionStackFactory` 注入同一 PolicyEngine/ApprovalService/审计 sink；
- CLI audit query、Local API、Dashboard 统一读取 SQLite canonical audit；
- 架构门禁新增 tool/MCP→approval 禁令、Policy 独立依赖边、Descriptor/Prepare 完整性与执行入口检查。

### Limits

- SSH 远端文件路径解析由远端执行环境完成，本地 policy 只做词法 containment；
- 真实 Docker/SSH、外部渠道与 72h soak 仍需部署环境验收；
- 旧 v1.36 profile 升级到 schema v16 后不可被 v1.36 二进制直接读取，回滚前需备份。

## [1.36.0] - 2026-12-17

v1.36.0 状态闭环、持久层端口与 Runtime 薄化。

### Added

- TurnDelivery ↔ Outbox 关联（迁移 0012）、delivery lease claim 与 outbox 终态回写/对账；
- 持久 approval notifications（迁移 0013）与 Gateway 数据库审批 worker；
- 异步 JSONL audit 导出游标（迁移 0014）、canonical audit 复合事务写入；
- gateway/cron/agentops/telemetry 的 consumer-side store ports 与 typed-nil 端口保护；
- SessionLifecycle resolver、进程强制 session owner、后台 supervisor 与 v1.36 耦合度门禁；
- 迁移 0015 approval notification 外键约束。

### Changed

- Gateway ControlPlane 移除事件订阅、旧回复/广播路径，仅依赖数据库 worker 与 channel；
- Local API contract 服务与配置重载拆到 `runtime_contracts.go`；配置内部读取使用只读快照；
- `localapitest` 移除导出聚合 Runtime/CommandRuntime 接口；`pairing` 写命令加入 profile 锁；
- 工具栈装配统一经 `ExecutionStackFactory`。

### Limits

- `ops/backup`、`ops/doctor`、`sessionadmin` 仍作为显式 SQLite storage/diagnostic adapters；
- 真实 Docker、Telegram、macOS/Windows 与 72h soak 仍需平台验收。

## [1.35.0] - 2026-12-17

v1.35.0 正确性边界与 Runtime 模块化。

### Added

- 持久 TurnDelivery 状态机（迁移 0009）、原子队列接受、数据库驱动的 gateway 回复 worker 与重启恢复；
- 统一 policy 包与 Registry 策略门禁，terminal/MCP 不再在生产路径直接调用审批 Broker；
- sessionregistry、toolruntime 与 ExecutionStackFactory 独立组件及单测；
- 迁移 0010（session_bindings 外键约束）与 0011（SQLite audit_events 单一审计投影）；
- 耦合度 fitness functions 替换 app 文件/依赖 allowlist。

### Changed

- Local API 改为 contract services + 聚焦端口，不再接受聚合 Runtime 接口；
- Runtime 从 runtime_core.go 拆分为 runtime/background/readmodel，Dashboard 直接依赖 ReadModel；
- 后台进程按 session 所有权隔离并在 session 关闭时清理；
- 所有离线 profile 写命令统一获取 profile 锁；
- kernel.Settings 发布/读取深拷贝，配置快照真正不可变；
- 会话稳定 ID 缓存有界化并在关闭时清理。

### Limits

- 多个既有 app 子包仍直接使用 store/sqlite 类型；契约层与持久层端口继续收口中；
- 仍需真实 Docker/平台与 72h soak 验收。

## [1.34.0] - 2026-12-16

v1.34.0 主流程拆分、迁移硬门禁与 ToolSnapshot 持久化。

### Added

- `chatrt`/`localplane`/`gatewaycp`/`agentops`/`cronrt`/`curatorrt` 承接更多主流程与后台服务；
- app-files allowlist、forbidden/removed wrapper 清单与 `check-migration --final`、AST 边界守卫；
- ToolSnapshot 元数据写入 `state_meta`（version、config revision、runtime started、MCP server 状态）。

### Changed

- 删除 standalone chat、local command plane、gateway control plane、tool stack、subagent/cron/curator、approval/audit/health/metrics/retention/dashboard 等旧 `internal/app` 文件；
- 删除全部兼容 wrapper，运行核心与 contract services 合并到 `runtime_core.go`；
- 文档同步 v1.34 迁移矩阵、完成记录与偏差说明。

### Limits

- Runtime/session/contract 核心仍 consolidated 在 `internal/app/runtime_core.go`，尚未迁入 `kernel`；
- `localapi` 仍保留 Runtime 依赖用于剩余端点；多个子包仍直接依赖 `store/sqlite`；
- 零迁移，schema 仍 v8；无新增依赖/cgo/schema/config 键。

## [1.33.0] - 2026-12-16

v1.33.0 迁移硬门禁与增量核心拆分。

### Added

- app 文件 allowlist、check-migration、AST 边界检查；
- MCP server 真实状态与最近成功时间；
- gate 接入结构门禁。

### Changed

- 删除事件转发 fallback 查询，事件流适配迁入 kernel，删除 contract_bridge.go；
- localapi 构造校验集中；
- localplane/chatrt/gatewaycp/agentops/kernel 继续增量迁移；
- 删除 gatewaycp_compat.go wrapper 名单；
- 文档与计划状态如实区分完成/部分。

### Limits

- 核心主流程文件仍在 internal/app；localapi.NewServer 仍依赖 Runtime；多个子包仍直接依赖 store/sqlite；
- 零迁移，schema 仍 v8。

## [1.32.0] - 2026-12-16

v1.32.0 localapi/contract 边界收口与事件身份改进。

### Added

- 源端稳定事件身份；
- `config.Config.Clone()`；
- `kernel.Binding`、`ResolveConversation`、`NewActiveSessionState`；
- `internal/localapi/localapitest` 显式兼容包。

### Changed

- `contract_bridge.go` 去除 localapi 依赖；
- localapi 生产源码移除 runtime adapters；
- `internalEventStream` 关闭/错误语义修复；
- localplane/chatrt/gatewaycp/agentops/kernel 继续迁移 helper；
- 删除 `kernel_compat.go`；
- 文档事实源统一。

### Limits

- 核心主流程仍部分留在 internal/app；`localapi.NewServer` 仍需要 Runtime 服务剩余端点；
- 零迁移，schema 仍 v8。

## [1.31.0] - 2026-12-16

v1.31.0 contract/localapi 边界收口与完整依赖 allowlist。

### Added

- `kernel.SettingsStore` 不可变配置快照；
- `scripts/app-deps-allow.json` 完整依赖 allowlist 与 wrapper 冻结清单；
- `kernel.PublicEventStream`、`SessionState.ContractRef()`；
- MCP `Manager.ServerStates()` 显式 server 元数据；
- `localapi.NewLegacyServer` 显式兼容构造入口。

### Changed

- `contract_services` 去 localapi import；
- `localapi.NewServer` 强制显式 contract services；
- `Runtime.Config()` 返回隔离拷贝；
- ToolSnapshot runtime-scoped 语义与显式 MCP 元数据；
- localplane/chatrt/gatewaycp/agentops 若干核心 helper 继续迁移；
- 删除 `sessiontitles_compat.go`。

### Limits

- 核心主流程仍有部分留在 internal/app，兼容 wrapper 继续按 allowlist 收窄；
- 零迁移，schema 仍 v8。

## [1.30.0] - 2026-12-16

v1.30.0 契约/状态收口与依赖边界强化。

### Added

- `contract.InternalEvent` 公共/内部事件身份分离；
- `kernel.SessionResolver` 与内部 SessionState；
- `agentops.SnapshotService` 单一 ToolSnapshot owner；
- `contract.QueueStatus` 共享 DTO；
- `go list` 依赖边检查与 wrapper 冻结清单；
- `internal/app/ops/backup`、`internal/app/ops/telemetry`。

### Changed

- RuntimeSettings 单一配置事实源；
- contract services 通过 session resolver 访问数据；
- 共享 DTO 下沉并移除核心子包 `localapi` 依赖；
- limits/localplane effect/gateway recovery/chat 帮助等继续下沉；
- 根架构文档与 check-docs 同步。

### Limits

- 渐进式拆分继续；部分 Runtime 强耦合主流程仍留 internal/app；
- 零迁移，schema 仍 v8。

## [1.29.0] - 2026-12-16

v1.29.0 internal/app 模块化拆解。

### Added

- `internal/app/ops`、`sessionadmin`、`sessiontitles`、`gatewaycp`、`chatrt`、`localplane`、`agentops`、`kernel` 子包；
- `runtime.go` 按职责拆分为 cache/curator/events/lifecycle/session/submit 文件；
- `internal/app` 子包不得反向 import 的边界守卫。

### Changed

- 原 app 公开 API 保留薄包装，入口协议与行为不变；
- 工具、检查点、执行环境、MCP、workspace、session 管理、审计/诊断等逻辑迁移到对应子包。

### Limits

- 渐进式拆分；Runtime 强耦合入口/控制面实现仍暂留 internal/app；
- 零迁移，schema 仍 v8；无外部协议变化。

## [1.28.0] - 2026-12-15

v1.28.0 文档治理与一致性门禁。

### Added

- 文档治理基线 `docs/doc-governance.md`；
- `scripts/check-docs.sh`、`make docs-check` 与 gate/CI/Release 集成；
- 公开 JSON 字段可见性与文档事实一致性检查。

### Changed

- 重构 README/docs README 导航；
- 修复过期版本、schema 与功能描述；
- 公开契约/可见性文档收口到 `architecture-contracts.md`；
- 已完成 v1.21–v1.27 计划归档并重建索引；
- 发布流程文档增加文档同步与检查步骤。

### Limits

- 零迁移，schema 仍 v8；无运行时行为变化；
- 历史发布说明与归档正文不重写。

## [1.27.0] - 2026-12-15

v1.27.0 公开契约收紧、Local API 强制 contract 与 SSE 稳定事件 ID。

### Added

- Local API handler 只走 contract adapters，删除旧 runtime fallback；
- public session DTO 与内部 `app.sessionState` 分离；
- `contract.SessionRef` 移除旧 segment/binding 字段；
- SSE 每个事件携带所属会话稳定公开 ID（支持 `/new`、resume、压缩）；
- `testutil` 公开 JSON 字段白名单测试与 contract 字段边界守卫；
- `docs/archive/plans/v1.27-plan.md` 与公开/内部可见性文档口径。

### Changed

- Local API SSE 按事件映射稳定 ID，不再缓存订阅时单个 ID；
- 文档版本基线与发布历史治理。

### Limits

- 零迁移，schema 仍 v8；`v1.26-11` schema 简化 deferred；
- 搜索/审计管理输出仍保留内部 ID（文档已明确）。

## [1.26.0] - 2026-12-15

v1.26.0 隐藏 session segment/binding，公开稳定 session id。

### Added

- 稳定公开 session id（root session 段）与统一 legacy 标识符解析；
- Local API/ACP/CLI/attach/Dashboard/gateway 使用稳定会话身份并隐藏内部 segment/binding 字段；
- Store `PublicSessionID` / `ActiveSegment` helper 与 session SQL 边界守卫；
- 兼容矩阵、隐藏字段与压缩后稳定性测试。

### Changed

- `/compact` 与上下文压缩提示不再暴露内部 segment 切换；
- Local API SSE 事件 `session_id` 归一为稳定 ID；
- 包含 v1.25 兼容逻辑边界收口（skill/ACP/localapi/gateway/config/client）。

### Limits

- 零迁移，schema 仍 v8；内部 segment/binding 表未简化；
- 旧标识符继续兼容输入。

## [1.25.0] - 2026-12-15（未单独发布；并入 1.26.0）

> v1.25.0 未单独打 tag，本批兼容逻辑边界收口随 v1.26.0 一并发布。

v1.25.0 兼容逻辑边界收口。

### Added

- canonical core 与兼容边界文档；
- skill/ACP/localapi 边界守卫测试；
- `check-boundaries.sh` 纳入 gate。

## [1.23.0] - 2026-12-15

v1.23.0 snapshot/config 版本进入审计。

### Added

- ToolAuditRecord / AuditEvent / JSONL 审计版本字段；
- Runner turn 版本上下文；
- migration 0008 tool_audit 版本列；
- audit query 返回版本字段。

## [1.22.0] - 2026-12-15

v1.22.0 诊断、指标与 gate 收口。

### Added

- 诊断 Registry 与 doctor/healthz 共享适配；
- config revision、tool snapshot version、MCP stale metrics；
- gate 纳入 observability/diagnostics。

## [1.21.0] - 2026-12-15

v1.21.0 文档与旧 gate 归档。

### Changed

- 归档 v1.0.0–v1.17 release notes、历史报告、检查清单和旧 milestone gates；
- 主 gate 入口统一为 `make check` / `make gate` / `make gate-full`；
- 精简 `CLAUDE.md` / `PLAN.md`，历史副本移入 `docs/archive/`。

## [1.20.0] - 2026-12-15

v1.20.0 配置热更新并发安全与真实 Apply。

### Added

- 配置字段 Registry 完整分类；
- 不可变 RuntimeSettings atomic snapshot；
- 动态 Logger level；
- retention/health thresholds 读取 live settings；
- `.env` 变化拒绝、revision 响应、reload metrics。

### Limits

- 无文件 watcher；不热更新 provider/model/MCP/listener/安全策略。

## [1.19.0] - 2026-12-15

v1.19.0 配置、运维与文档收口。

### Added

- 配置热更新分类与原子 reload；
- `/local/config/reload` / `shelton config reload`；
- 诊断状态词汇、doctor MCP 检查、config reload metrics；
- 统一 `make gate` / `make gate-full`；
- `docs/archive/` 与单 listener ADR。

### Limits

- 不做文件 watcher 和 Unix+TCP 双 listener；
- 零 schema 迁移。

## [1.18.0] - 2026-12-15

v1.18.0 工具快照与技能兼容边界。

### Added

- 版本化不可变 `ToolSnapshot` / `SnapshotStore`；
- Runtime 按 workspace 发布 snapshot，Session 在 turn 边界切换；
- MCP ReloadDetailed per-server 状态与 last-known-good；
- Runtime ReloadMCP 非阻塞 snapshot 发布；
- Local API/ACP reload 响应 version/servers/warnings；
- `internal/skill/importer` Hermes/Claude 归一化与双重扫描；
- `make v118-gate`。

### Changed

- 核心 skill parser 只接受 canonical schema；
- manager/hub 加载兼容格式前先 normalize。

### Limits

- snapshot 仅内存态；
- 不做 per-session MCP；
- 零 schema 迁移，零外部协议破坏。

## [1.17.0] - 2026-12-15

v1.17.0 删除 legacy gateway 与重复命令路径。

### Removed

- legacy gateway router / gatewayRunner / gatewayRuntime；
- `gateway.control_plane.enabled=false` 支持（配置校验拒绝）；
- standalone chat 与 attach 的重复 legacy slash 命令分支；
- legacy gateway/rollback/disabled tests。

### Changed

- serve 始终使用 gateway control plane；
- standalone chat 始终使用 embedded command plane；
- attach 其余命令经 Local API command contract；
- gateway control plane 历史读取经 `contract.SessionService`。

### Limits

- 零 schema 迁移；旧数据保留；
- 旧版客户端需支持 command contract。

## [1.16.0] - 2026-12-15

v1.16.0 内部契约统一（不删旧）。

### Added

- `internal/contract` 服务契约：SessionService / CommandService / EventStream / ModelService；
- Local API 与 gateway control plane 契约路由；
- `shelton_deprecated_path_total` 固定标签计数；
- `docs/deprecations.md` 与契约/对照测试。

### Changed

- 旧 Runtime、旧协议和旧入口继续保留，逐步委托统一契约。

### Limits

- 不删除 legacy gateway/router、chat/attach fallback、ACP 旧适配；
- 零 schema 迁移，零 wire 变化。

## [1.15.0] - 2026-12-14

v1.15.0 模型管理体验统一。

### Added

- Local API `GET /local/models` 模型目录；
- `GET /local/sessions/{key}/model` enriched state（provider/source/busy/archived/last_turn）；
- ACP `shelton/models/list` 与 enriched `shelton/session/model`；
- CLI `shelton model list [--json]`；
- Dashboard Chat 模型选择器与 fallback 提示；
- 浏览器模型切换测试。

### Limits

- 不做远程模型目录或自动模型路由；
- fallback 不修改 session model；
- 目录不返回密钥或 provider headers。

## [1.14.0] - 2026-12-14

v1.14.0 模型、会话、Dashboard 与插件兼容。

### Added

- Local API model 查询/切换与 MCP reload；
- ACP `shelton/session/model` 与 `shelton/mcp/reload`；
- Dashboard `Show archived`、Unarchive、Fork before-message；
- Hermes/Claude skill 元数据兼容；
- MCP `Reload` 与跨入口工具刷新。

### Changed

- resume/fork 保留 session model；
- Dashboard 支持 archived 会话视图与原位恢复；
- ACP 跨入口生命周期扩展与测试覆盖。

### Limits

- ACP 扩展为 Shelton 私有扩展；
- 无 Unix + TCP 双 listener；
- MCP reload 要求所有 resident session idle。

## [1.13.0] - 2026-12-14

v1.13.0 跨入口 ACP 生命周期与凭据韧性。

### Added

- ACP session id 支持 `sl_<base64url(key)>` / `sid_<session-id>`；
- `session/load` 支持任意合法 Shelton 会话；
- ACP 扩展：`shelton/session/resume|fork|archive|unarchive`；
- ACP `initialize._meta` 广告能力；
- TCP `serve` 默认复用合法 token 文件，新增 `--rotate-token`；
- Local API 客户端 401 自动重读 token 文件一次；
- `doctor` 增加 `gateway_discovery` 检查。

### Changed

- `attach`/ACP 的 TCP discovery 使用 `http://` base URL；
- resume/fork 保留 model/model_config 与 workspace 校验；
- ACP archive 后移除该 key 的 session 映射。

### Limits

- ACP 生命周期扩展为 Shelton 私有扩展，不是 ACP 标准方法；
- 尚不支持 Unix + TCP 双 listener；
- 自定义 `--token-file` 仍需显式传 token/token-file。

## [1.12.2] - 2026-12-13

v1.12.2 补丁：修复 Gateway Discovery TCP URL。

### Fixed

- `attach`/ACP 读取 `tcp://` discovery endpoint 时，现在使用
  `http://host:port` 构造 Local API base URL，不再报
  `localapi: unsupported base URL scheme "tcp"`。

## [1.12.1] - 2026-12-13

v1.12.1 补丁：Gateway Discovery。

### Added

- `serve` 写入 `<profile>/run/gateway.endpoint`（`0600`），内容为实际
  `unix:/absolute/path` 或 `tcp://127.0.0.1:PORT`。
- `attach`/ACP 在未显式指定 endpoint 时读取 discovery 文件；优先级为
  显式参数 > discovery > 默认 Unix socket。
- TCP discovery 继续使用 `<profile>/run/api.token`。

### Security

- 原子写入、正常退出删除；拒绝符号链接，文件必须是普通文件且权限 `0600`。
- Unix endpoint 必须绝对路径；TCP endpoint 必须是 loopback。
- discovery 文件不包含 token、profile、版本或能力信息。

### Limits

- 一个 serve 仍只监听一种传输，不支持 Unix + TCP 同时监听。
- 自定义 `--token-file` 的 TCP 服务仍需显式传 token；discovery 只记录 endpoint。

## [1.12.0] - 2026-12-13

v1.12 会话恢复、分支与归档（M17）。

### Added

- `session resume`：继续 conversation；ended session 创建续写 segment，
  compressed 跟随 active child，interrupted 先恢复。
- `session fork`：复制 transcript 到独立 conversation，保留 lineage。
- `session archive` / `unarchive`：conversation 级隐藏但保留历史。
- Local API resume/fork/archive/unarchive，Dashboard Sessions 操作。

### Changed

- schema v7（迁移 0007）：conversation archive/fork 元数据与索引。
- 默认 session list 隐藏 archived；archived Chat 需先 unarchive。
- 新增 resume/fork source 与 `resumed_other` end reason。

### Limits

- Dashboard archived filter/unarchive 仍使用 CLI。
- ACP/Paseo 仍只支持 acp:local key；跨入口加载留后续。

## [1.11.3] - 2026-12-12

v1.11.3 补丁：Dashboard 单页导航与固定外壳。

### Changed

- Dashboard 改为固定应用外壳和单页导航：顶部菜单通过 hash 路由切换页面，
  浏览器前进/后退可用；页面本身不滚动，只有当前内容区按需滚动。
- Overview 使用两栏概览；Sessions 改为列表/详情分栏；Chat 输入区固定、
  仅消息区滚动；Cron 运行记录改为分栏。

### Fixed

- 修复 `.panel` 的 `display: flex` 覆盖 `hidden`，导致 Dashboard 所有页面
  同时纵向堆叠的问题。

## [1.11.2] - 2026-12-12

v1.11.2 补丁：新增安全的一键自更新命令。

### Added

- `shelton update`：查询 GitHub 最新 Release；`--yes` 下载并校验 SHA256；
  `--restart` 停止服务、备份 profile、安装、启动并做健康检查；失败恢复旧二进制。
- 旧二进制保存为 `<binary>.prev`，支持回滚。

## [1.11.1] - 2026-12-09

v1.11.1 补丁：修复 ACP v1 客户端（包括 Paseo）收不到命令列表的问题。

### Fixed

- ACP `session/new` 与 `session/load` 后发送 `session/update` 的
  `available_commands_update`；保留 `session/new` 的 `availableCommands`
  以兼容 ACP v2 风格客户端。
- 新增命令通知测试，并过滤 `session/load` 历史重放中的控制通知。

## [1.11.0] - 2026-12-09

v1.11 CLI 与 Paseo 交互增强（M15）：ACP 就绪检查、命令发现、`/session`/
`/budget`、附件命令拒绝、`shelton status`、诊断/搜索/补全与 `paseo setup`。
零迁移，schema v6。

### Added

- `shelton acp --ensure-serve` 与 `shelton paseo doctor`。
- `shelton acp --print-commands [--json]`；ACP `session/new` 增加
  `availableCommands`；`/help` 过滤不可用命令。
- `/session` 与 `/budget`，显示会话/上下文/队列与 token/cost 预算。
- ACP 斜杠命令带图片时在上传和模型前拒绝。
- 只读 `shelton status`，支持 `--json` 与 socket/TCP 覆盖。
- `/doctor`、`/logs [n]`、`/find`、`/sessions`、`/resume` 映射；`/compact`
  前后 context/previous segment。
- bash/zsh/fish completion；`shelton paseo setup`（默认只读，`--write` 备份）。
- ACP `session/load` 增加工具活动/100 条截断提示。

## [1.10.0] - 2026-12-08

v1.10 可观测性与自动化收尾（M14）：队列 Dashboard/doctor 投影、子 Agent 预算
树、附件敏感内容 finding、低基数 duration histogram 与 `m14-gate`。零迁移，
schema 保持 v6；P1 shell always 持久授权与 profile 导出/擦除已实现。

### Added

- Dashboard sessions/detail 新增只读 `queue` 投影（计数与最老等待）。
- `doctor session_queue` 新增 `oldest_queued_age`。
- `agent.BudgetTree` 与递归 `ConversationUsage`：父 conversation 与子 Agent
  共享 token/cost 预算，独立 cron 不受影响。
- 附件文本/PDF 提取文本扫描；finding 类型写入 sidecar，审计仅记计数。
- `/local/metrics` 新增 turn/provider/tool/queue/cron duration histogram。
- `scripts/m14-gate.sh` 与 `make m14-gate`。
- P1：`approvals.persist_always` shell always 哈希+TTL 持久化与
  `shelton approvals revoke`；`profile export`/`profile erase` 安全检查。

## [1.9.0] - 2026-12-08

v1.9 安全治理与数据主权（M13）：配置化审批策略、脱敏审计查询/JSONL 导出、
age 加密备份与安全诊断。P0 零迁移，schema 仍为 v6；新增
`approvals.policy` 与 age 依赖。

### Added

- `approvals.policy`：tool/command prefix/glob/cwd 的 allow/deny/require；
  硬黑名单优先，deny > require > allow；headless/off 下 require fail-closed。
- `shelton audit query` 与 `GET /local/audit`：过滤 session/tool/status/
  decision/time，`--json`/JSONL 导出；只返回脱敏字段。
- `shelton backup keygen`、`backup --encrypt-to`、`restore --identity`：
  age X25519 加密整个归档；identity 0600；明文备份仍兼容。
- `doctor security`：审批模式/policy 数量/cron/audit retention；不输出密钥。
- P1：session 级授权以哈希文件持久化到 `run/approval-session-grants.json`；
  `shelton session export` 导出会话 metadata、消息与引用附件。

### Limitations

- P1 持久授权/审批恢复、数据导出/擦除、附件敏感内容扫描尚未实现。
- age 加密只保护备份，不加密本地 SQLite/附件。
- 策略只使用可见 tool/command/cwd；文件路径仍由 PathGuard 负责。

## [1.8.0] - 2026-12-07

v1.8 持久自动化与恢复（M12）：本地 actor 排队消息落盘、崩溃重启恢复、
`dispatched` 不重放、Runtime CLI/ACP/Web 后台压缩。首次引入迁移 0006，
schema 升至 v6；新增 `agent.queue_retention_days`。

### Added

- `session_queue` 表与迁移 0006：queued/dispatched/completed/canceled/
  interrupted/failed 状态、幂等 claim/finish、启动恢复、retention prune。
- Actor/Runtime durable queue：提交先落盘、出队 claim、成功/取消/失败落终态；
  `/new` 取消旧队列；附件 ref 纳入 retention；session delete 级联。
- `session queue list|clear` 与 `GET /local/sessions/{key}/queue`（无正文）。
- Runtime CLI/ACP/Web 后台压缩扩展（standalone chat/cron/subagent 保持原语义）。
- 重启时未决审批标记 `interrupted`，不自动恢复或伪造审批。

### Limitations

- standalone chat、cron/subagent 未接入 durable queue；子 Agent 预算树仍未实现。
- v1.7 二进制不能直接读取 schema v6 数据库；回滚需 v1.7 备份。

## [1.7.0] - 2026-12-07

v1.7 多模态输入与附件工作流（M11）：图片与 UTF-8 文本文件可从 CLI、
Telegram、Web chat 与 ACP 进入统一 user message；内容寻址附件库、模型视觉
能力降级、备份/审计/诊断与 v1.7 门禁。零迁移，schema 仍 v5；新增
`attachments.*` 配置与 `<home>/attachments/` 目录。

### Added

- 附件库：`att_<sha256>` 内容寻址、去重、0600/0700、MIME/尺寸/大小限制，
  纳入备份与 `doctor capacity`。
- `agent.TurnInput`/SessionActor/Runtime/Local API 附件传递；Provider 前由
  Runner 解析引用；非视觉模型拒绝新图片、历史图片降级占位、摘要剥离图片。
- CLI `--image/--file` 与交互 `/attach`；Telegram 入站导入；Web chat 上传；
  ACP image content block。
- `shelton attachments stats|prune` 附件库统计与未引用清理；
  `attachments.retention_days` 启动清理与 JPEG/PNG EXIF/GPS 剥离。

### Limitations

- PDF 文本层（P1）已支持；OCR/图片型 PDF、音频/视频、SVG/HTML、远程 URL
  附件尚未实现。
- 含 image `ref` 的消息在 v1.6 严格消息校验下可能不可读；回滚前需备份/导出。

## [1.6.0] - 2026-12-07

v1.6 模型与上下文韧性（M10）：模型元数据覆盖、Provider 超时/重试、doctor
诊断、上下文估算与 gateway 后台压缩。零迁移，schema 仍 v5；新增
`model.metadata`、Provider 超时/重试配置；`context.gateway_threshold=0`
现在表示关闭。

### Added

- 模型目录与 `model.metadata`（M10-01）：补充 Claude 5 目录；支持按
  provider/model、裸模型或 alias 覆盖上下文窗口/最大输出/工具/视觉/推理/
  流式能力，优先级为配置 > 内置目录 > 保守 32k/8k。
- Provider 超时与重试（M10-02）：`timeout_seconds`、总请求上限；
  `stream_idle_timeout_seconds` SSE 空闲 watchdog；`retry.max_attempts`
  （默认 1，最大 5）与退避配置，只重试可见输出前的 429/5xx/超时/连接错误，
  尊重 `Retry-After`。
- 模型诊断（M10-03）：`doctor` 只读 `model` 检查；`--connectivity` 使用
  256 token/30s 探测并接受 thinking-only 响应。
- 上下文可见性（M10-04）：`session show` 输出只读 context 估算。
- 轮次间后台压缩（M10-05）：gateway/telegram/webhook 在成功 turn 后达到
  `context.gateway_threshold` 且 idle 时异步压缩，`0` 关闭。
- v1.6 门禁（M10-06）：`cmd/shelton/m10_demo_test.go`、`scripts/m10-gate.sh`
  与 `make m10-gate`，覆盖重试、元数据与 v1.5 互开。

### Limitations

- 上下文估算不是精确 tokenizer；后台压缩仅覆盖 gateway 来源。
- 新增配置键使 v1.5 的严格 YAML 无法直接读取 v1.6 配置；回滚前需删除
  `model.metadata`、Provider 超时/重试键。数据库 schema 仍为 v5，可互开。

## [1.5.0] - 2026-12-07

v1.5 联网与互操作：默认关闭的 Web 工具、NetGuard SSRF 底线与
MCP Streamable HTTP。零迁移，schema 仍 v5；新增 `web.*` 与 MCP
`transport/url/headers` 配置键。

### Added

- Web 工具（M9-02/M9-03）：`web_extract` 抓取公开 http(s) URL 并返回有界
  可读文本；`web_search` 通过 SearXNG/Brave 检索。`web.enabled` 默认 false；
  启用后工具注册到 `web` toolset，`readonly` 预设包含，cron/subagent 继承。
  输出标记 `untrusted` 并做注入扫描。
- NetGuard（M9-01）：`internal/security/netguard.go` 对模型可控 URL 执行
  SSRF 底线——仅 http/https、拒绝 userinfo/非 ASCII host、DNS 解析后拒绝
  loopback/private/link-local/multicast/unspecified/metadata/CGNAT/6to4/
  NAT64/文档网段，固定解析 IP 防 DNS rebinding，重定向逐跳校验≤5，响应
  大小/连接/TLS/首字节/总超时，禁用环境代理。
- MCP Streamable HTTP（M9-04，P1）：`transport: http` 单端点 POST JSON-RPC，
  支持 JSON/SSE 响应、`Mcp-Session-Id`、协议 `2025-06-18`、会话失效仅对
  initialize/list 重试、8 MiB 上限、无重定向、HTTPS（loopback 例外）与
  header 白名单；stdio 保持 `2024-11-05`。
- v1.5 集成门禁（M9-05）：新增 `cmd/shelton/m9_demo_test.go`
  （`TestM9GateDemo`/`TestM9VersionInterop`）、`scripts/m9-gate.sh` 与
  `make m9-gate`。

### Security

- `web.enabled=true` 要求 `security.ssrf_protection=true`；NetGuard 基线
  没有关闭开关。Web 工具不携带 Cookie/Authorization、不执行 JS、不下载文件。
- Web 审计只记录 host+path、状态与计数，不记录 query/正文/snippet；搜索
  密钥与 MCP HTTP header 值不写日志或错误。

### Limitations

- Web 默认关闭；不支持 JS/登录/Cookie/文件下载/PDF/OCR；搜索 provider 仅
  SearXNG/Brave。MCP HTTP 不支持旧 HTTP+SSE、OAuth、resources/prompts 或
  热刷新。
- 新增配置键使 v1.4 的严格 YAML 无法直接读取 v1.5 配置；回滚前需删除
  `web` 与 MCP transport 键。数据库 schema 仍为 v5，可互开。

## [1.4.0] - 2026-12-06

v1.4 会话连续性与统一入口：只读在线检索、统一命令面与 attach 恢复、外部
渠道私聊命令策略、在线安全删除、gateway 事件 SSE、自动会话标题与 v1.4
集成门禁。零迁移，schema 仍为 v5；零新增配置键。

### Added

- 只读在线检索（v1.4/M8-01）：`shelton session search` 改用
  `config.Load` + `sqlite.OpenReadOnly`，不取 profile 锁、不
  `EnsureDirs`、零写入；查询、过滤、游标、`--json` 与退出码不变。
  `serve` 持有 profile 锁时也可搜索；损坏数据库 fail-closed，不创建
  会话、不写审计。零迁移，schema 仍为 v5。
- 统一命令面与 attach 恢复（v1.4/M8-02）：Local API 新增只读
  `GET /local/sessions/resolve`（跟随压缩后的 active 段，未知/已结束/
  未绑定 404/409/409，不创建会话）；`attach --resume <session-id>` 与
  `--session` 互斥，serve 不可达或解析失败退出 1，attach 仍不打开
  SQLite。共享 `localCommandPlane` 新增 `/model [name]`（无参数显示；
  切换仅 idle 且无排队，校验目标、重建 Runner、写回 active 段
  `sessions.model`、失败回滚、审计 `session.model.changed`）与
  `/skills reload`（仅 idle，重建 prompt 快照）；standalone chat、attach、
  ACP、Web chat 与外部私聊共享同一输出。零迁移，schema 仍为 v5。
- 在线安全删除（v1.4/M8-03）：Local API 新增 Bearer 认证的
  `POST /local/sessions/{key}/delete`；`dry_run` 零写入且免 `confirm`，
  真实删除要求请求体 `confirm`。CLI 新增
  `session delete <session-id|key> --online [--yes] [--dry-run]`，id→key
  经只读 `session show` 解析，serve 不可达时提示改用离线模式（真实删除需
  `--yes`，`--dry-run` 免确认）。在线删除要求
  Actor idle、无排队、无 SSE 订阅者、无 pending 审批、无未完成子 Agent、
  无第二个 resident key 共享 conversation；删除期间同 key 请求返回
  `SESSION_DELETING`（HTTP 409）。复用单事务级联与零残留校验，提交后写
  无正文 `session.deleted` 审计，失败清除标记并惰性重建。离线行为不变。
  零迁移，schema 仍为 v5。
- Gateway 事件 SSE（v1.4/M8-04）：Local API 新增 Bearer 认证的
  `GET /local/gateway/events/stream`，与 REST 事件端点共用投影 reader。
  先回放后每 500ms 轮询一页（100 条）跟随，`has_more` 积压立即续读；
  帧为 `id: <seq>`、`event: gateway.event`、data 与 REST 投影一致；
  裁剪/超前/空投影先发 `event: reset`（`oldest_seq`/`latest_seq`），每
  15 秒 `: heartbeat`。query `cursor` 优先，`Last-Event-ID` 纯十进制序号
  归一化为 `evt_<seq>`；并发上限 16 超出 429，控制面关闭 404，请求取消
  或 serve 关闭时结束。只读零写入，投影不含 principal、队列或正文。
- 自动会话标题（v1.4/M8-05）：每个交互会话（source 为 CLI，覆盖
  CLI/ACP/Web chat/gateway 附着的会话）首次成功 turn 后异步生成一次标题，
  已有标题永不覆盖；cron/subagent 跳过，
  `budget_exceeded` 或空最终回答跳过，每个 conversation 单飞（最多 2 个
  并发、非阻塞降级）。配置 `auxiliary.title` 时调用辅助模型（15 秒超时、
  不重试；首条 user/assistant 各 2 KiB；输出清洗为单行 ≤40 rune 并经
  `security.ScanMemory` 扫描），未配置/失败/空输出回退首条 user 首行的
  确定性标题。usage 按实际服务 provider/model 定价记入会话，未定价且
  启用成本上限时发 `budget.cost_unknown`。标题写入
  `conversations.metadata["title"]`（零迁移）；`session list`/`show` 与
  Dashboard `conversation_title` 展示，v1.3 二进制忽略该 metadata。
- v1.4 集成门禁（v1.4/M8-06）：新增 `cmd/shelton/m8_demo_test.go`
  （`TestM8GateDemo`/`TestM8VersionInterop`）、`scripts/m8-gate.sh` 与
  `make m8-gate`。真实二进制 + fake provider + 回环 TCP 与 Webhook
  gateway 覆盖只读在线检索、attach resume、`/model` 重启持久化、
  `/skills reload`、群聊拒绝矩阵、在线删除 dry-run/订阅者冲突/级联/
  删除后新会话、SSE 认证/回放/跟随/reset、标题展示与零迁移；有
  `v1.3.0` tag 时构建该版本验证 `doctor`、`session search`、
  `session list`、`backup` 与 v1.4 `restore`。

### Changed

- 外部渠道内容型命令仅在私聊可用（v1.4/M8-02）：Telegram/Webhook 群聊、
  频道、缺失或损坏 chat metadata 一律 fail-closed 拒绝 `/memory`、
  `/skills`、`/skills reload`、`/model`；外部私聊、本地、ACP 与 Web chat
  继续允许。判定只依据 gateway 规范化后的 `ChannelKind` 与 `chat_type`，
  legacy Router 路径不变。
- `shelton session search` 不再需要停止 `serve`（v1.4/M8-01）；仍为只读，
  不改变查询语义与结果。
- 在线删除必须显式使用 `--online`（v1.4/M8-03）；不带该 flag 仍要求停止
  `serve` 并持有独占 profile 锁。
- `attach` 默认经共享命令面提供 `/model` 与 `/skills reload`（v1.4/M8-02）；
  控制面关闭时仍由客户端拒绝并提示需要控制面。

### Security

- 在线删除（v1.4/M8-03）：Bearer 认证、`confirm` 显式确认、dry-run 零
  写入；删除前检查 idle/排队/订阅者/审批/子 Agent/共享 conversation，
  删除期间 `SESSION_DELETING` 阻止重建与并发访问；审计仅记删除计数，
  不含正文；失败整体回滚。
- 外部渠道命令策略（v1.4/M8-02）：群聊/频道/缺失或损坏 metadata
  fail-closed；不信任消息内容自报的 chat 类型；本地/ACP/Web 为可信入口。
- Gateway SSE（v1.4/M8-04）：Bearer 认证、并发 16 上限、投影与 REST
  一致且不含 principal/队列/正文/payload；控制面关闭 404。
- 自动标题（v1.4/M8-05）：模型输出经注入/凭据扫描并截断为单行 ≤40
  rune；标题不进入记忆或系统 prompt；默认不发起额外网络请求。
- `session search` 只读连接（v1.4/M8-01）：不取 profile 锁、不
  `EnsureDirs`、零写入；损坏数据库 fail-closed。

### Verification

- `make check`（fmt-check/vet/test/test-race/build）通过；未缓存
  `go test -race -count=1 ./...` 通过。
- `make m8-gate` 通过：真实二进制 + fake provider + Webhook gateway 覆盖
  §30.10 全部验收项；有 `v1.3.0` tag 时再构建 v1.3.0 二进制验证互开、
  `doctor`、`session search`、`session list` 与备份/恢复。
- 15 秒缩放 soak、安全语料与 Markdown 链接/围栏检查通过。
- 真实 Docker/SSH、Telegram/Webhook、macOS/Windows/WSL、干净 VM、systemd
  reboot、72 小时 soak 与离机加密备份仍为发布日人工门禁。

### Limitations

- 在线删除是安全删除而非强制删除：运行中 turn、排队消息、SSE 订阅者、
  pending 审批、未完成子 Agent 或共享 conversation 返回 409；一次只删除
  一个 conversation，不可恢复。
- Gateway SSE 是 500ms 轮询跟随，不是推送总线；单连接并发上限 16；断线
  后按 `reset` 处理，不保证逐条补发被裁剪事件。
- 自动标题异步生成，turn 完成后可能短暂看不到标题；输出截断到 40 rune；
  已有标题不覆盖，也没有手动编辑标题的命令。配置 `auxiliary.title` 时
  首条 user/assistant 各最多 2 KiB 会发送给该辅助 provider。
- `attach` 的 `/model` 与 `/skills reload` 仅 idle；`/resume` 仍只作为
  `attach --resume` 启动参数，控制面关闭时不可用。
- `make m8-gate` 的 v1.3 互开检查依赖本地 `v1.3.0` tag；没有该 tag 时
  报告 skipped，不伪造通过。

## [1.3.0] - 2026-12-06

v1.3 可靠运营：预算硬保护、会话生命周期 CLI、Prometheus 指标与可配置限制、
保留期与磁盘治理、attach 命令对齐，以及受保护路径配置接线。零迁移，
schema 仍为 v5。

### Added

- attach 命令对齐（v1.3/M7-05）：`shelton attach` 在控制面开启（默认）时经
  既有的 `POST /local/sessions/{key}/commands` 支持 `/compact`（仅 idle，
  压缩后跟随新 session 段并刷新 binding）、只读 `/skills` 与 `/memory`，
  输出与 standalone chat 一致；复用 `CommandService` 与
  `CommandResponse.text`，不新增端点或事件，协议不变。`/model`、`/resume`
  与 `/skills reload` 仍只在 standalone chat 提供，`/help` 会说明差异。
  客户端仅为 `/compact` 使用 5 分钟超时（摘要模型调用可能超过普通命令的
  15 秒）。控制面关闭时 attach 保持 v1.0 客户端命令路径，三个命令被本地
  拒绝并提示需要控制面。零迁移，schema 仍为 v5。
- 保留期与磁盘治理（v1.3/M7-04）：`context.artifact_ttl_days` 现在生效，
  `serve`/standalone `chat` 在启动后立即、之后每 6 小时删除 `<home>/artifacts`
  下 mtime 超窗的普通文件；符号链接、目录与非普通文件跳过，`0` 关闭。新增
  `logging.audit_retention_days`（默认 30）与 `cron.run_retention_days`
  （默认 90，`0` 取默认），启动后与每天清理历史 `audit-YYYY-MM-DD.jsonl`
  （当天文件与其他文件永不删除）以及超过窗口的终态 cron run（每个 job 及
  其最近一次终态结果保留，`running` 不删除）。清理使用 1000 行有界批次与短
  事务，失败 best-effort 并写 `retention.prune` 审计（仅计数）；不会删除
  消息、usage、会话、记忆或 gateway 队列。`shelton doctor` 新增只读
  `capacity` 检查，报告 DB+WAL、artifacts、审计与 checkpoints 大小及最大
  子目录，超过 2 GiB 只告警、从不删除。零迁移，schema 仍为 v5。
- Prometheus 指标（v1.3/M7-03）：Local API 新增 Bearer 认证的
  `GET /local/metrics`，手写 Prometheus 文本 exposition
  （`text/plain; version=0.0.4; charset=utf-8`），导出 build/uptime、session
  LRU、turn 状态、预算、gateway inbox/outbox 状态与最老待处理时长、渠道健康、
  入站限流拒绝与 cron 任务计数。控制面关闭时省略 gateway 指标，cron 关闭时
  省略 cron 指标；单个数据源失败只跳过该分组并递增
  `shelton_metrics_collect_errors_total{source}`，抓取仍返回 200。标签只含
  固定枚举、渠道名与 build 信息，不含 session key/id、principal、chat id、
  正文或模型名。抓取为只读、5 秒上限，不创建 session、不写数据库。
- 可配置 gateway 限制（v1.3/M7-03）：新增
  `gateway.control_plane.limits`，覆盖入站限流（principal/channel 每分钟、
  key 上限）、inbox/outbox 容量、`/healthz` 积压阈值与恢复期保留策略；
  默认值等于 v1.2 的硬编码值，`0` 也取默认，越界值被 `shelton config check`
  拒绝。回滚到 v1.2 二进制前需删除整个 `limits` 块（v1.2 严格 YAML 会拒绝
  未知键）。零迁移，schema 仍为 v5。
- 会话生命周期（v1.3/M7-02）：`shelton session list`（默认 20、上限 200，
  可按 source 过滤）、`shelton session show <session-id|session-key>` 输出
  元数据、usage、绑定与压缩/子 Agent 血缘，二者使用只读连接，可在 `serve`
  运行时执行且不取 profile 锁。`shelton session delete` 以 conversation 为
  单位在单个事务内级联删除消息、FTS、usage、审批/工具审计、绑定、gateway
  终态队列与子 Agent 记录，`cron_runs.session_id` 置 NULL 保留历史，保留
  `gateway_principals`/`gateway_events`；存在活跃子 Agent job 或非终态
  gateway 队列时整体拒绝。删除需独占 profile 锁、`--yes`，支持 `--dry-run`
  零写入预览与 `--json`；提交后写一条不含正文的 `session.deleted` 审计行。
  零迁移，schema 仍为 v5。
- 预算硬保护（v1.3/M7-01）：`agent.max_tokens_per_turn` 现在按 turn 累计
  所有模型调用（含压缩摘要）的 input+output token 并硬停止；
  `agent.max_cost_per_session_usd` 按 conversation（含压缩段，`0` 关闭）
  累计 `usage_events` 估算成本并在 turn 开始时读取基线。模型调用边界越界
  时停止后续模型调用与工具执行，落盘确定性预算摘要并以 `budget_exceeded`
  结束；工具调用越界时写入 assistant tool-call 与全部 `CANCELED` 结果，
  已生成的最终回答仍正常完成。80% 时每 turn/维度记录一次
  `budget.warning`，越界记录 `budget.exceeded`，未配置 `model.pricing`
  时每 turn 记录一次 `budget.cost_unknown`（token 上限仍生效）；
  `shelton doctor` 对未定价模型给出警告。审计与事件不含 prompt、回复或
  工具参数正文。零迁移，schema 仍为 v5。

### Security

- 受保护路径配置接线（v1.3/M7-10）：`security.protected_paths` 之前只写入
  配置与文档，`app.newExecutionEnvironment` 从未把它传给 local/docker 执行
  环境，文件工具始终使用内置默认列表。现在 local/docker 收到有效保护路径
  并集：profile/base home、`security.DefaultProtectedPaths()` 与
  `security.protected_paths`，配置项只增不减；`--home` 指定的 profile home
  即使未导出 `SHELTON_HOME` 也受保护。SSH 继续使用远端固定列表，不把本地
  路径映射为远端路径。零迁移，schema 仍为 v5。

### Verification

- `make check`（fmt-check/vet/test/test-race/build）通过；未缓存
  `go test -race ./...` 通过。
- `make m7-gate` 通过：真实二进制 + fake provider 覆盖 80% 警告、预算越界
  终止与工具不执行、子 Agent/cron 预算、`/local/metrics` 认证与格式、
  session list/dry-run/delete 与 FTS 清理、schema 5；有 `v1.2.2` tag 时再
  构建 v1.2.2 二进制验证互开、`doctor`、`session search` 与备份/恢复。
- 15 秒缩放 soak（60 turns/0 失败/WAL 0）、安全语料、`make m6-gate` 回归
  与 Markdown（64 个文件）链接/围栏检查通过。
- 真实 Docker/SSH、Telegram/Webhook、macOS/Windows/WSL、干净 VM、systemd
  reboot、72 小时 soak 与离机加密备份仍为发布日人工门禁。

### Limitations

- 预算检查以模型调用为边界：正在生成的单次回答不会被中途截断，越界后不再
  发起新的模型调用或执行工具；未配置 `model.pricing` 的模型成本记为 0，
  成本上限无法触发（token 上限仍生效，并每 turn 记一次
  `budget.cost_unknown`）。
- `session delete` 仅离线执行且不可恢复；一次删除一个 conversation，不提供
  批量/按时间清理。`session search` 仍持有 profile 锁，需先停止 `serve`。
- `/local/metrics` 是聚合快照：无 histogram/summary，无 session/model 维度，
  进程重启后计数器清零；指标标签不含 session key/principal/正文。
- 保留治理只按时间窗口清理，不按总大小触发；`doctor` 的容量报告只告警，
  从不自动删除用户数据。
- attach 的 `/compact` 仅 idle；`/model`、`/resume`、`/skills reload` 仍只
  在 standalone chat 提供。
- `make m7-gate` 的 v1.2.2 互开检查依赖本地 `v1.2.2` tag；没有该 tag 时
  报告 skipped，不伪造通过。

## [1.2.2] - 2026-12-05

ACP 多项目工作区与编辑器重启恢复；修复 DeepSeek 思考模式下大工具调用被截断
或累计参数解析失败的问题。零迁移，schema 仍为 v5。

### Added

- ACP per-session workspace：一个 `serve` 可同时服务多个 ACP session，每个
  session 在 `session/new` 时绑定编辑器的 `cwd`，workspace 随 conversation
  持久化并在 `session/load` 与运行时重启后恢复；`/new` 沿用同一 key 的
  workspace，已绑定不同 workspace 的 key 返回冲突。新增
  `agent.workspace_roots` 绝对路径白名单（默认仅 `agent.workspace`，允许子
  目录，解析符号链接并拒绝越界/缺失目录）；Local API 新增
  `POST /local/sessions/{key}/open` 与 `SessionStatus.workspace`。每个
  workspace 拥有独立的执行环境、checkpoint、进程管理器与工具栈（默认栈
  共享，非默认栈按引用计数释放）；MCP 仍为进程级共享。
- ACP `session/load` 与有界历史重放：`initialize` 广告 `loadSession: true`；
  编辑器重启后用同一 `acp_<hex>` sessionId 恢复，Shelton 只读校验持久绑定
  后按时间顺序重放最近 100 条 user/assistant 展示消息（每条 ≤4 KiB），
  再返回 `{}` 并继续接受 prompt。未知 id 不会创建空会话。
- Local API 新增只读 `GET /local/sessions/{key}/exists`；`GET .../messages`
  新增可选 `max_text_bytes` 展示截断参数（不修改存储消息）。
- Provider 模型目录新增 `deepseek-flash` 与 `deepseek-v4-pro`（1M 上下文、
  384K 输出），避免 `model.max_output_tokens` 被保守的 32K 元数据压低，并让
  preflight 压缩使用正确的窗口。

### Fixed

- 编辑器（如 Paseo）在 ACP 进程重启后报 “does not support ACP session
  resume”：Shelton 现在提供 `session/load`，不再要求客户端新建会话。
- DeepSeek 思考模式把 reasoning 计入输出预算，较大的工具调用可能在
  `finish_reason=length` 处截断并产生未闭合 JSON。错误现在包含 finish
  reason 与截断提示且不回显参数；流式拼接结果不是合法 JSON 时，若最后一段
  本身是完整对象且此前每一段都是它的前缀，则采用最后一段（兼容“每次重发
  完整参数”的端点），不影响正常的增量流。

## [1.2.1] - 2026-12-03

Windows 启动修复：v1.2.0 的 windows/amd64 归档无法打开 SQLite 数据库
（`file:C:/...` 被解析为 `C:` URI authority，报 `invalid uri authority: C:`）。

### Fixed

- SQLite DSN 统一经 `fileURI` 构造：Windows 盘符绝对路径前置 `/`，生成
  `file:///C:/...`；读写打开与 `OpenReadOnly` 行为一致。新增 URI 形状与
  DSN 前缀回归测试。
- Release workflow 的 `publish` 与 `docker` 现在同时依赖 Linux `make check`
  和 `windows-latest` 的 `TestReleaseSmoke`，无法启动的 Windows 构件不会再
  被发布。

## [1.2.0] - 2026-12-03

v1.2 多入口与本地连续性。

### Added

- Session actor LRU：`server.session_cache_size`（默认 128）与
  `server.session_idle_timeout_seconds`（默认 45 分钟）；仅回收 idle、无排队、
  无订阅、无待审批、无未完成子 Agent 批次的 actor；`/healthz` 输出
  `sessions N/L; evictions; over_cap` 计数。
- ACP v1 编辑器桥：`shelton acp` 通过 stdin/stdout 提供 JSON-RPC 2.0，
  复用运行中的 `shelton serve`（不打开 SQLite、不取 profile 锁、不自动启动
  第二个 runtime）。支持 `initialize`、`session/new`、`session/prompt`、
  `session/cancel`、`session/request_permission`；文本 prompt ≤64 KiB；
  workspace 必须等于 runtime workspace；会话 key 为 `acp:local:<hex>`。
- `/local/health` 新增 `workspace` 加法字段（ssh 后端为空）。
- Web chat shell：Dashboard `web/` 新增 Chat 面板，只通过 Local API 工作。
  token 仅存 `sessionStorage`；默认 key `web:local:default` 并校验切换；
  `fetch` + Authorization 读取 SSE；控制面开启时走 `/commands`（`message`/
  `skill` 不重复提交 `/messages`），关闭时降级为 `/messages` 且斜杠命令客户端
  拒绝；渲染流式文本、thinking、工具活动、审批 once/session/deny、压缩提示、
  错误、Stop 与 New session；全部输出用 `textContent`/`pre`。
- `docs/web-chat.md` 与 README/文档索引；新增 opt-in 浏览器回环验收
  `TestWebChatBrowserSmoke`（真实 serve + fake provider + headless Chrome
  DevTools pipe，覆盖控制面/降级、审批、取消、新会话与无重复提交）。
- 本地 gateway 事件游标：`GET /local/gateway/events`（bearer、`session` 必填、
  `cursor=evt_<seq>`、`limit` 1–1000 默认 100），仅在控制面开启时可用，关闭
  返回 404；复用 `gateway.EventCursor`，响应含 `events/cursor/has_more/reset/
  oldest_seq/latest_seq`，投影仅 `seq/event_id/type/channel/session_key/
  summary/created_at`，不返回 principal/queue/payload；`localapi.Client` 新增
  `GatewayEvents` 方法。
- M6 集成门禁：新增 `TestM6GateDemo`、`TestM6VersionInterop`、
  `scripts/m6-gate.sh` 与 `make m6-gate`。真实二进制 + fake provider 覆盖
  ACP 多轮/工具审批/取消、Web chat、gateway 事件游标、LRU 驱逐与历史重开；
  零迁移验证 schema 仍为 v5、`doctor`、备份/恢复，以及 v1.1 二进制打开
  v1.2 profile。

### Changed

- Local API 命令面的 `message`/`skill` 结果已由命令端点提交；ACP 桥不再
  重复调用 `/messages`，避免同一 turn 执行两次。

### Fixed

- Windows 配置 smoke：`config.example.yaml`、文档示例与测试夹具中引用
  `${SHELTON_HOME}` 的路径改用 YAML 单引号，避免 Windows home
  （`C:\Users\...`）在双引号标量中触发 `\U` 非法转义；新增 Windows 风格
  home 的配置加载回归测试，并恢复 `Release smoke (windows-latest)` 为必过项。

### Limitations

- ACP 仅文本；无 `loadSession`/历史重放、ACP MCP、client 文件系统/终端能力；
  单 workspace；无多用户。
- Web chat 仅纯文本、最多 100 条历史、单 session key；不写
  `gateway_inbox`/`gateway_outbox`；需要回环 TCP。
- 发布日人工门禁：tag/GitHub Release 已执行；真实 Docker/macOS/Windows/WSL、
  真实 Telegram/Webhook、72h soak 与离机加密备份仍未执行。v1.2.0 的 Windows
  冒烟在发布后失败（SQLite URI），由 [1.2.1] 修复。
- `make m6-gate` 的 v1.1 互开检查依赖本地 `v1.1.0` tag；没有该 tag 时该项
  报告 skipped，不伪造通过。

## [1.1.0] - 2026-12-03

Gateway 控制面：所有外部入口与内部 origin 共用统一 Envelope、准入、命令和
投递路径；外部入站与出站具备持久队列、崩溃恢复、幂等与观测，本地同步通道
保留请求/响应语义。

### Added

- 迁移 `0005_gateway_control_plane.sql`：新增 `gateway_principals`、
  `gateway_bindings`、`gateway_inbox`、`gateway_outbox`、`gateway_events`，
  全部 additive；既有 `session_bindings`、会话与消息不变。
- Gateway Core 契约：Envelope、Principal、Binding、Channel、准入、路由与
  出站；14 个结构化错误码；Telegram/Webhook 包装为 Channel。
- 持久 inbox/outbox：幂等键、租约、优先级、容量 10,000、启动恢复、unknown
  和解、保留期裁剪与 `gateway_events` 观测投影。
- 统一 Command Service：Local API、attach、交互式 chat、Telegram/Webhook
  共用命令语义、idle-only 策略、技能展开、审批绑定与入站限流。
- cron/subagent internal origin：cron 结果经持久 outbox；子 Agent 通知经父
  会话持久 inbox；稳定幂等键与重放去重。
- 恢复与观测：`/healthz` 队列积压、worker、渠道健康与限流计数；
  `gateway.delivery.*`/`gateway.approval.*` 事件；崩溃重分类与租约回收。
- `gateway.control_plane.enabled` 自 v1.1.0 起默认 `true`；设为 `false` 可
  回滚到 v1.0 投递路径，持久队列行保留。

### Changed

- 控制面开启时 Telegram/Webhook 入站先写 inbox 再执行，回复先写 outbox 再
  发送；限流阈值与队列容量仍为内置默认值。
- Local API/attach/chat 的命令路径统一到 Command Service；本地回复仍是同步
  请求响应，不写异步 inbox/outbox；边界记录于 design.md §26.18.9。
- 子 Agent 外部投递仅提供 gateway 层能力，尚无配置入口。

### Security

- Principal 只来自已验证的 socket/token/HMAC/配对/internal origin；payload
  身份字段被忽略。
- 跨 session/principal 审批拒绝，Broker 仍是唯一决策点；硬黑名单不变。
- 附件仅按引用传递并经 PathGuard 解析；敏感文件名阻断；outbox/事件不含
  绝对路径与命令正文。
- 安全语料覆盖伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、
  outbox 泄漏与恶意 Channel。

### Verification

- `make check`、`go test -race ./...` 通过。
- 15 秒缩放 soak 通过（60 turns、0 失败、WAL 0）。
- kill -9 inbox/outbox 持久性测试通过；Webhook 端到端、审批投影、
  v1.0↔v1.1 开关回滚与备份演练通过。
- 真实 Telegram、Docker/SSH、macOS/Windows、72h soak 仍为发布日人工门禁。

## [1.0.0] - 2026-12-02

首个 v1.0 版本：单二进制、本地优先、自托管的 personal agent。

### Added

- CLI：`chat`（流式、`--resume`、管道/one-shot）、`serve`、`attach`、
  `config check`、`doctor`、`usage`、`session search`、`cron`、`pairing`、
  `skills`、`curator`、`checkpoint` 与 `backup`/`restore`。
- Agent：分层 system prompt 与冻结快照、工具循环与同批并行执行、审批与硬
  黑名单、上下文压缩、`MEMORY.md`/`USER.md`、技能、`session_search`、子
  Agent、cron、stdio MCP。
- Provider：OpenAI Chat Completions、OpenAI Responses、Anthropic Messages；
  fallback 链、credential pool、定价/usage 统计与辅助压缩模型。
- 执行环境：local、加固 Docker（只读根、cap-drop、no-new-privileges、默认无
  网络）与 SSH（严格 host key）；文件工具统一 PathGuard 与原子写。
- Gateway：Telegram 长轮询、Webhook HMAC、配对/allowlist/默认拒绝、消息分片
  与有界重试。
- 运维：SQLite WAL/FTS5、每日 JSONL 审计、`/healthz`、systemd/launchd/
  Compose 示例、`install.sh`、五平台 release 归档 + `SHA256SUMS`、
  Dockerfile 与 GHCR 发布 workflow。
- Dashboard：只读会话/记忆/技能/cron/配置/日志/用量/健康页面；cron 操作要求
  同源与显式确认，并写审计。
- 数据保护：`VACUUM INTO` 备份 + manifest、`restore --yes`、shadow git
  checkpoint/rollback。
- 文档：入门、配置、provider、工具、记忆、技能、自动化、gateway、安全、
  排障、FAQ、迁移、部署、发布、测试与已知限制。

### Security

- 密钥只从 `.env`/进程环境读取；日志、审计、错误和 Dashboard 统一脱敏。
- gateway 默认拒绝未授权用户；配对码不写日志。
- Skills Hub 导入做注入/凭据扫描并记录 lock 与 SHA256。
- SSH 使用 `BatchMode`、严格 host key 与 `IdentitiesOnly`；Docker 默认无网络。
- 详见 [docs/security.md](./docs/security.md) 与
  [SECURITY.md](./SECURITY.md)。

### Known limitations

- 运行时 session actor 不淘汰（设计中的 LRU 128/45 分钟未实现）；内存随不同
  session key 数量增长，长期高频创建新 key 需定期重启。
- `agent.max_tokens_per_turn`/`agent.max_cost_per_session_usd` 只校验/展示，
  不会硬停止；没有 Prometheus `/metrics` 与轮次间后台压缩。
- Windows 为 best-effort；Docker/macOS/Windows/干净 VM、真实 systemd
  reboot、真实 Telegram 与 72h soak 仍列为发布前人工门禁。
- 完整列表见 [docs/limitations.md](./docs/limitations.md)。
