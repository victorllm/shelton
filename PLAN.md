# PLAN

当前版本基线：v1.56.0（2026-12-18，tag v1.56.0）。schema v16（迁移 0009–0016）。
历史完整计划与进度：`docs/archive/plans/PLAN-v1.20.md`。

## v1.21.0 文档与 gate 归档

- [x] v1.21-00 盘点与归档规则
- [x] v1.21-01 归档目录结构
- [x] v1.21-02 归档旧 release notes
- [x] v1.21-03 归档历史报告与计划
- [x] v1.21-04 归档旧 gate 脚本（保留 make gate / gate-full）
- [x] v1.21-05 文档索引与链接清理
- [x] v1.21-06 精简 CLAUDE.md / PLAN.md
- [x] v1.21-07 验证与发布 v1.21.0

## v1.26 隐藏 session segment/binding

计划与任务清单：`docs/archive/plans/v1.26-plan.md`。

- [x] v1.26-00 公开字段盘点与设计
- [x] v1.26-01 stable SessionRef 与 root-session resolver
- [x] v1.26-02 统一 legacy 标识符解析
- [x] v1.26-03 SessionService 生命周期稳定 ID
- [x] v1.26-04 Local API 隐藏内部字段
- [x] v1.26-05 ACP 稳定 ID 边界
- [x] v1.26-06 CLI/attach 隐藏内部显示
- [x] v1.26-07 Dashboard 隐藏内部字段
- [x] v1.26-08 gateway binding 内部化
- [x] v1.26-09 Store/Repository 收口
- [x] v1.26-10 兼容测试、文档与 gate
- [ ] v1.26-11 schema 简化（deferred；非 v1.26.0 范围）


## v1.27 清理与公开契约收口

计划与任务清单：`docs/archive/plans/v1.27-plan.md`。

- [x] v1.27-00 Local API 强制 contract，删除 handler 旧分支
- [x] v1.27-01 public session DTO 与内部 session state 分离
- [x] v1.27-02 移除 contract 旧 segment/binding 字段
- [x] v1.27-03 SSE /new/resume 事件稳定 ID
- [x] v1.27-04 文档版本治理
- [x] v1.27-05 文档公开字段可见性口径统一
- [x] v1.27-06 公开 JSON 字段白名单测试
- [x] v1.27-07 最终验证与回归收口


## v1.28 文档治理

治理基线：`docs/doc-governance.md`。

- [x] v1.28-00 文档盘点与治理基线
- [x] v1.28-01 修复过期版本/schema/功能事实
- [x] v1.28-02 README/docs README 导航重构
- [x] v1.28-03 公共契约与字段可见性收口
- [x] v1.28-04 已完成计划归档
- [x] v1.28-05 check-docs 自动检查纳入 gate/CI
- [x] v1.28-06 发布流程文档固化
- [x] v1.28-07 最终验证与记录


## v1.29 internal/app 拆分

计划：`docs/v1.29-plan.md`。

- [x] v1.29-00 盘点与包边界冻结
- [x] v1.29-01 ops: 备份/profile/文件运维
- [x] v1.29-02 ops: 诊断/审计/usage/指标直方图
- [x] v1.29-03 sessionadmin
- [x] v1.29-04 sessiontitles
- [x] v1.29-05 gatewaycp
- [x] v1.29-06 chatrt
- [x] v1.29-07 localplane
- [x] v1.29-08 agentops workspace/MCP
- [x] v1.29-09 agentops skills/checkpoint/environment
- [x] v1.29-10 runtime.go 包内拆分
- [x] v1.29-11 kernel 核心类型
- [x] v1.29-12 bootstrap 收口、边界守卫与验证


## v1.30 契约/状态收口与核心拆分

计划：`docs/v1.30-plan.md`。

- [x] v1.30-00 盘点/依赖矩阵/wrapper 清单
- [x] v1.30-01 contract session resolver
- [x] v1.30-02 contract 公共/内部事件身份拆分
- [x] v1.30-03 RuntimeSettings 单一事实源
- [x] v1.30-04 ToolSnapshot 单一归属
- [x] v1.30-05 共享 DTO 与 localapi 依赖边界
- [x] v1.30-06 go list/AST 依赖边守卫
- [x] v1.30-07 ops limits 迁移
- [x] v1.30-08 ops backup/telemetry 拆分
- [x] v1.30-09 localplane effect 迁移
- [x] v1.30-10 chatrt 命令帮助迁移
- [x] v1.30-11 gatewaycp recovery 迁移
- [x] v1.30-12 agentops MCP reload result 迁移
- [x] v1.30-13 kernel session resolver/state 迁移
- [x] v1.30-14 wrapper 清理与记录
- [x] v1.30-15 根目录架构文档与 docs-check
- [x] v1.30-16 最终验证

## v1.32 localapi 收口与核心迁移

计划：`docs/v1.32-plan.md`。

- [x] v1.32-00 计划与验收标准
- [x] v1.32-01 源端事件稳定身份与流语义
- [x] v1.32-02 contract DTO 与无 localapi bridge
- [x] v1.32-03 legacy adapters 移出 localapi 生产路径
- [x] v1.32-04 localplane 审批门迁移
- [x] v1.32-05 chatrt IO/格式化迁移
- [x] v1.32-06 gatewaycp 消息/来源 helper 迁移
- [x] v1.32-07 agentops MCP reload 元数据迁移
- [x] v1.32-08 config Clone 显式化
- [x] v1.32-09 kernel conversation resolver 迁移
- [x] v1.32-10 kernel active session state 投影
- [x] v1.32-11 kernel 移除 sqlite Binding 直接依赖
- [x] v1.32-12 kernel compat wrapper 清理
- [x] v1.32-13 文档事实源同步与验证
- [x] v1.32-14 最终验证与发布准备

## v1.33 迁移硬门禁与增量核心拆分

计划：`docs/v1.33-plan.md`（部分任务 `[~]` 如实记录）。

## v1.34 主流程拆分与迁移硬门禁

计划：`docs/v1.34-plan.md`。

- [x] v1.34-00 burn-down gate、迁移矩阵与 AST/parse 加固
- [x] v1.34-01 chatrt 主流程与 wrapper 删除
- [x] v1.34-02 localplane 主流程迁移
- [x] v1.34-03 gatewaycp 主流程迁移
- [x] v1.34-04 agentops/toolstack 主流程迁移
- [x] v1.34-05 ToolSnapshot 元数据持久化
- [x] v1.34-06 subagent/cron/curator 拆分
- [x] v1.34-07 ops/observability/retention 收口
- [x] v1.34-08 approval/attachments/dashboard/model state 收口
- [x] v1.34-09 runtime/session 核心整理
- [x] v1.34-10 contract services 收口
- [x] v1.34-11 curator CLI 去 sqlite 直接依赖
- [x] v1.34-12 wrapper 清零与 allowlist 收口
- [x] v1.34-13 文档与最终验证（偏差见 plan delivery notes）

## v1.37 Policy V2 单一决策点

计划：`docs/v1.37-plan.md`。

- [x] v1.37-01 冻结 Policy V2 决策契约与基线
- [x] v1.37-02 Policy V2 facts/constraints/单调聚合
- [x] v1.37-03 工具 Prepare、请求哈希与 Registry.Invoke
- [x] v1.37-04 全部工具声明 Descriptor 与 Prepare
- [x] v1.37-05 抽取 Shell/Path/Web 策略评估器
- [x] v1.37-06 迁移 MCP、审批规则、allowlist、headless
- [x] v1.37-07 唯一 PolicyEngine 与后端隔离判定
- [x] v1.37-08 拆分 ApprovalService，移除 Broker 策略职责
- [x] v1.37-09 Shadow Compare 与 rollout 开关
- [x] v1.37-10 强制 Registry 走 Policy，删除工具 fallback
- [x] v1.37-11 执行期资源绑定与纵深防御
- [x] v1.37-12 Policy Decision 单一审计与指标
- [x] v1.37-13 架构门禁与旧接口清理
- [x] v1.37-14 端到端验收与 v1.37.0 发布

## v1.38.0 AgentRunner 分解与 kernel Runtime 骨架

计划：`docs/v1.38.0-plan.md`（P0-2 部分项 `[~]` 如实记录）。

- [x] v1.38.0-01 Runner 基线冻结
- [x] v1.38.0-02 turnRun
- [x] v1.38.0-03 turnJournal
- [x] v1.38.0-04 compactor
- [x] v1.38.0-05 toolExecutor
- [x] v1.38.0-06 Runner facade/cache/guard
- [~] v1.38.0-07 kernel ports/skeleton
- [~] v1.38.0-08 settings/config/cache/lifecycle -> kernel
- [~] v1.38.0-09 session actor/submit/queue -> kernel
- [~] v1.38.0-10 session lifecycle/messages/model state -> kernel
- [~] v1.38.0-11 app 收薄 facade/bridge
- [x] v1.38.0-12 门禁、测试与验证

## v1.39.0 kernel Runtime ports 与基础迁移

计划：`docs/v1.39.0-plan.md`（部分项 `[~]` 如实记录）。

- [x] v1.39.0-01 冻结基线与迁移矩阵
- [x] v1.39.0-02 kernel Runtime ports
- [x] v1.39.0-03 session cache/reaper registry -> kernel
- [~] v1.39.0-04 submit/queue/interrupt/subscribe -> kernel
- [~] v1.39.0-05 resolve/open/new/messages -> kernel
- [~] v1.39.0-06 resume/fork/archive/unarchive/delete/model state -> kernel
- [~] v1.39.0-07 contract services -> kernel
- [~] v1.39.0-08 app facade/bridge 收薄
- [x] v1.39.0-09 端口门禁与测试
- [x] v1.39.0-10 文档与验证

## v1.40.0 P0-2 Runtime 端口与基础收口

计划：`docs/v1.40.0-plan.md`（剩余项 `[~]` 如实记录）。

- [x] v1.40.0-01 基线冻结
- [x] v1.40.0-02 SessionDeps 端口
- [x] v1.40.0-03 SessionLifecycleService 查询方法
- [~] v1.40.0-04 submit/queue/interrupt/subscribe
- [~] v1.40.0-05 resolve/open/new/messages
- [~] v1.40.0-06 resume/fork/archive/unarchive
- [~] v1.40.0-07 delete session
- [~] v1.40.0-08 model state/switch
- [~] v1.40.0-09 model catalog
- [~] v1.40.0-10 contract services
- [~] v1.40.0-11 app facade 收薄
- [x] v1.40.0-12 端口测试与门禁
- [x] v1.40.0-13 文档与验证

## v1.50.0 P0-2 kernel 端口与基础收口

计划：`docs/v1.50.0-plan.md`（剩余项 `[~]` 如实记录）。

- [x] v1.50.0-01 基线冻结
- [x] v1.50.0-02 SessionDeps/审批视图
- [~] v1.50.0-03 runtimeSession 迁移
- [~] v1.50.0-04 session cache/reaper 运行时所有权
- [~] v1.50.0-05 submit/queue
- [~] v1.50.0-06 interrupt/subscribe/events
- [~] v1.50.0-07 resolve/open/new
- [~] v1.50.0-08 messages/status/queue queries
- [~] v1.50.0-09 resume/fork/archive/unarchive
- [~] v1.50.0-10 delete session
- [~] v1.50.0-11 model state/switch
- [~] v1.50.0-12 contract session
- [~] v1.50.0-13 contract model/command
- [x] v1.50.0-14 kernel helpers/adapters
- [x] v1.50.0-15 gates/tests
- [x] v1.50.0-16 docs/final verification/release

## v1.51.0 P0-2 Runtime 核心迁移（进行中/部分完成）

计划：`docs/v1.51.0-plan.md`（未发布；剩余项 `[~]` 如实记录）。

- [x] v1.51.0-01 基线冻结
- [~] v1.51.0-02 runtimeSession 类型/状态迁移
- [~] v1.51.0-03 runtimeSession runner/watch/adopt/close
- [~] v1.51.0-04 session cache/reaper 运行时所有权
- [~] v1.51.0-05 submit/queue/attachments
- [~] v1.51.0-06 interrupt/subscribe/events
- [~] v1.51.0-07 resolve/open/new/messages/status
- [~] v1.51.0-08 resume/fork/archive/unarchive
- [~] v1.51.0-09 delete session
- [~] v1.51.0-10 model state/switch
- [~] v1.51.0-11 contract session
- [~] v1.51.0-12 contract model/command
- [~] v1.51.0-13 app facade/bridge 收薄
- [x] v1.51.0-14 port adapters/tests/gates
- [x] v1.51.0-15 docs/final verification/release preparation

## v1.54.0 ContractCommandService 与 V2/V3 基础收口

计划：`docs/v1.52.0-plan.md`、`docs/v1.53.0-plan.md`、`docs/v1.54.0-plan.md`。

- [x] V1 v1.52.0 ContractCommandService 垂直迁移
- [~] V2 v1.53.0 SessionRuntimeState 部分迁移
- [~] V3 v1.54.0 Read Lifecycle 基础测试/端口收口
- [x] 文档与最终验证

## 门禁

- 每个提交：`make check`
- 集成：`make gate`
- 慢门禁：`make gate-full`（opt-in）
- 发布：`make release VERSION=...` + `make release-smoke`

## 下一步约定

- 新功能/优化按文档化 task 顺序执行，一个 task 一次提交。
- 兼容逻辑放边界；核心只保留 canonical 模型。
- 审计/诊断/metrics/release 结果必须真实可复现。

## v1.56.0 发布：G1–G10 kernel 垂直迁移收口

- [x] v1.56.0-01 发布文档版本同步（README/docs/PLAN/CLAUDE/ARCH/CHANGELOG）
- [x] v1.56.0-02 G1–G10 验证证据与发布构建

## v1.55.0 Kernel 垂直迁移与 G1–G10 收口

计划：`docs/v1.55.0-plan.md`（G1–G10 已完成，CP-G1…CP-G10 通过）。

- [x] v1.55.0-01 基线与计划冻结
- [x] v1.55.0-02~05 G1 session runtime/cache/构造/所有权迁移与 CP-G1
- [x] v1.55.0-06~10 G2 read lifecycle 迁移与 CP-G2
- [x] v1.55.0-11~13 G3 submit/queue/attachments 迁移与 CP-G3
- [x] v1.55.0-14~16 G4 interrupt/subscribe/events/stable ID 与 CP-G4
- [x] v1.55.0-17~19 G5 resume/fork/archive/unarchive 与 CP-G5
- [x] v1.55.0-20~22 G6 delete session 与 CP-G6
- [x] v1.55.0-23~25 G7 model state/switch/catalog/contract model 与 CP-G7
- [x] v1.55.0-26~28 G8 ContractSessionService 与 CP-G8
- [x] v1.55.0-29~30 G9 app facade/bridge thinning 与结构门禁 CP-G9
- [x] v1.55.0-31~32 G10 文档同步、最终 race/gate/release-smoke 与 CP-G10
