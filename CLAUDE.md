# CLAUDE.md — Shelton 项目工作指南

本文件是 Claude Code 在本仓库工作的常驻上下文。开始任何任务前先读本文件，再读相关设计/计划章节。

## 1. 项目是什么

Shelton 是一个仿 Hermes Agent 架构的**本地优先、自托管、单二进制 personal agent**，使用 Go 实现。它不是微服务，也不是多租户 SaaS，而是**模块化单体**：

- 一个二进制 `shelton`，提供 CLI/TUI、常驻 gateway、cron、本地 HTTP API。
- 每个 profile 一个运行时进程；CLI 通过 Unix Socket 附着到常驻运行时。
- SQLite（WAL + FTS5）保存会话/任务/审计；Markdown 文件保存 `SOUL.md`、`MEMORY.md`、`USER.md`、`SKILL.md`。
- Agent 核心统一服务 CLI、Telegram/Webhook、cron、子 Agent、HTTP。

**当前状态**：v1.3 设计冻结（M7-00，2026-12-03；`design.md` §28 定稿预算硬保护、会话生命周期、Prometheus 指标与可配置限制；零迁移；无代码变化；下一步 M7-01）。此前 v1.2.1 已发布（2026-12-03；v1.2.0 发布后修复 Windows SQLite URI 启动缺陷；M6-00..M6-06 已完成，v1.1.0 已发布）。M6-06 集成与门禁新增 `cmd/shelton/m6_demo_test.go`（`TestM6GateDemo`/`TestM6VersionInterop`）、`scripts/m6-gate.sh` 与 `make m6-gate`：真实 `serve` + fake provider 覆盖 ACP 多轮/工具审批/取消/安全拒绝、Web chat `/commands`+SSE 单次提交、gateway 事件游标原始投影、LRU 驱逐与历史重开；零迁移验证 schema 仍 v5、`doctor`/`backup`/`restore` 与 v1.1 二进制互开；修复 ACP fake SSE 单通道竞争与 demo 的 idle 等待；`make check`、未缓存 `go test -race -count=1 ./...`、15s soak（60 turns/0 失败/WAL 0）、安全语料与 Markdown 检查通过；无 P0；v1.2.0 tag/GitHub Release 已发布，CI 发现 Windows SQLite URI 启动缺陷后由 v1.2.1 修复（发布 workflow 现以 windows-latest 冒烟为 publish/docker 前置门禁）；真实平台/72h soak 仍留发布日。此前 M5-11 已完成（2026-12-02；可观测性、安全与限流：`internal/gateway/ratelimit.go` 新增 per-principal/channel 入站限流（60/120 每分钟、突发 1/4、key 上限 10,000），`CommandService` 仅对消息/技能消耗配额并返回结构化 `GATEWAY_RATE_LIMITED` + `RetryAfter`，命令/审批旁路；`CommandAuditSink` 写 `gateway.command.rejected`（无正文）；`GatewayInboxStats`/`GatewayOutboxStats` 与 `/healthz` 的 inbox/outbox 积压+worker 检查（阈值 8,000/5m，已启用渠道与限流计数，关闭开关行为不变）；附件引用拒绝绝对路径/`~`/盘符/`..` 并经 PathGuard 解析，敏感文件名阻断；receipt 校验与错误摘要脱敏；outbox 观测事件按 §26.14 对齐 `gateway.delivery.*`（failed/dead/unknown 分开）；`m5_security_test.go` 覆盖伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、outbox 泄漏、恶意 Channel 七类语料；`make check` 与四包 `-race` 通过；限制：阈值/容量硬编码、限流尚未接 Telegram/Webhook 控制面、事件游标未挂 SSE、审批 `gateway.approval.*` 的 `gateway_events` 投影（留 M5-12）；下一步 M5-12）；此前 M5-10 已完成（2026-12-02；恢复、幂等与事件游标：`internal/gateway/recovery.go` 新增 `RecoveryCoordinator`/`RetentionPolicy`，在 Channel/worker 启动前完成 inbox/outbox 崩溃重分类（`dispatched`/`running`/`sending`→`unknown`，超时 `admitted`/`queued`→`expired`）、租约回收、unknown 和解与保留期裁剪，运行期 `Reap`/`Prune` 每分钟/每 6h；inbox unknown 仅在副作用可证明完成时关闭（app 侧 `subagentNoticeReconciler` 按 `subagent_jobs.delivered_at` 记 `reconciled_delivered`），outbox unknown 仅 `KindMessage` 以 `replay_<id>` 幂等键重放一次、非消息/损坏/replay 行保持人工；`internal/gateway/event_cursor.go` 新增 `evt_<seq>` 有界游标（limit 1–1000、裁剪/超前/空投影 `Reset`、仅读 `gateway_events` 观测投影）；`internal/app/gateway_recovery.go` 仅在 `gateway.control_plane.enabled` 时于 `serve` 启动前执行 30s 有界恢复并在关闭时先停；store/gateway/app 测试覆盖启动顺序/中止/裁剪失败/和解矩阵/重放去重/跨数据库重启续传/生命周期；`make check` 与四包 `-race` 通过；限制：Runtime 先打开以获得 Store（恢复期间无在途 turn）、事件游标未挂 Local API SSE（留 M5-11）；下一步 M5-11）；此前 M5-09 已完成（2026-12-02；Subagent Internal Origin：`internal/gateway/subagent_origin.go` 新增 `SubagentOriginRouter`（`subagent` internal origin、system principal/空 scope、父会话 key 的路由级 binding；internal `subagent_event` 经持久 inbox 推进 `received→…→running→completed`，默认幂等键 `subagent:<batchID>:notice`、bulk 优先级、64 KiB 清洗/截断；sink 失败记 `unknown`（`sink_error`）供下轮重试，重放 canonical 行不重复写父会话；`EnqueueResult` 解析 binding 后写 outbox 作为可选外部投递）；`internal/subagent/notice.go` 新增 `BatchNotice`/`NoticeDeliverer`/`StoreNoticeDeliverer`/`NoticeMessages`，`Manager.Options.Notices` 可注入且默认保持直接 SQLite 写入，worker pool/隔离工具集/task_index 排序摘要/取消语义不变；`internal/app/subagent_control_plane.go` 仅在 `gateway.control_plane.enabled` 时装配，经 `ActiveSessionKey` 对有 binding 的父会话走 gateway inbox、无 binding（standalone chat）回退直接写入，启动先执行 inbox recovery；测试覆盖身份/绑定/幂等/unknown 重试/文本清洗截断/外部 outbox、manager 注入、app 两条路径与重启去重；`make check` 通过；限制：外部投递目标无配置入口，控制面通知上限 64 KiB，崩溃遗留 unknown 行和解留待 M5-10；下一步 M5-10）；此前 M5-08 已完成（2026-12-02；Cron Internal Origin：`internal/gateway/internal_origin.go` 新增 `InternalOriginRouter`（校验 job/run/delivery；`cron` internal origin、system principal/空 scope 二次强制；job 级 `cron:<jobID>` binding；outbound `job_event` + 64 KiB 文本清洗/rune 截断；默认幂等键 `cron:<jobID>:<runID>:delivery`，重复入队返回 canonical 行）；`internal/cron/delivery.go` 新增 `RunDeliverer`/`DeliveryText`，`Engine.deliver` 优先 `DeliverRun` 并保留旧 `Deliverer` 回退；`internal/app/outbox.go` 新增 `startOutbox`（Recover+ExpireLeases+worker）/`stopOutbox` 与包装 legacy `Delivery` 的 `deliveryOutboxSender`（保留分片/Markdown 降级，渠道不匹配/空文本→permanent、附件→unsupported、可重试/限流/不可用/永久/未知分类），`gatewayRunner` 暴露 `SenderForChannel`；`internal/app/cron_control_plane.go` 新增 `cronInternalDeliverer`（旧 `Deliver` 明确报错要求 run identity）与 `recoverCronDeliveries`（最近 24h、最多 500 条，job 已删除或无 delivery 跳过）；`internal/store/sqlite/cron.go` 新增 `RecoverableCronRuns`（success/error/timeout、`ended_at >= since`、倒序）；`serve.go` 仅在 `gateway.control_plane.enabled` 且 cron 启用时启动 outbox、恢复并交给 cron internal deliverer，关闭时旧路径完全不变，关闭顺序 cron→outbox→gateway；测试覆盖身份/绑定/幂等/清洗/截断/非法输入、engine RunDeliverer 与旧回退、恢复查询过滤/窗口/排序、app 入队去重/恢复幂等/无 delivery 跳过与 worker 实发落 `sent`；`make check` 通过；偏差/限制：恢复窗口 24h/单次 500 条，控制面关闭期间已完成投递的 run 在首次启用后 24h 内可能再投递一次，未配置 adapter 时结果重试后 dead；下一步 M5-09）；此前 M5-07 已完成（2026-12-02；持久 Outbox：`internal/model/gateway.go` 新增与 §26.9 逐边一致的 outbox 状态机（`pending`/`sending`/`retry_wait`/`sent`/`failed`/`dead`/`cancelled`/`unknown`）、终态判定与记录校验（`gwo_`/`gwe_`/`gwb_` 前缀、payload ≤256 KiB 稳定 JSON、receipt ≤64 KiB、attempts 1–1000、UTC）；`internal/store/sqlite/gateway_outbox.go` 实现幂等入队（重复返回 canonical 行）、非终态容量 10,000（`GATEWAY_QUEUE_FULL`）、`priority DESC, created_at ASC, id ASC` 原子 claim（到期 `retry_wait` 先提升、attempts+1、60s 租约）、owner 校验续租（`GATEWAY_LEASE_LOST`）、表内转移校验与幂等重复、receipt/`sent_at`、同事务 `gateway_events`、启动恢复（`sending`→`unknown` `recovery_unknown`）、过期租约回收、按状态计数（含 dead/unknown）；`internal/gateway/outbox.go` 新增 `OutboxManager`（实现 `OutboundDelivery`：仅 outbound Envelope、按 kind 优先级、默认 8 次、`ResolveUnknown` 仅 sent/failed/dead）与 `OutboxWorker`（健康探测、30s 发送超时、20s 续租且租约丢失取消发送、成功 receipt、限流尊重 `Retry-After` 封顶 15m、指数退避 1s×2 封顶 5m、永久/不支持→`failed`、未分类/超时/停止→`unknown`、耗尽→`dead`）；测试覆盖 64 条转移边、幂等/容量/优先级/恢复/对账、17 类非法记录、重进程 + SIGKILL 崩溃持久性、worker 重试/死信/`Retry-After`/渠道降级/重复 enqueue 只发一次/损坏 payload；`make check` 与 `go test -race ./internal/gateway/ ./internal/store/sqlite/ ./internal/model/` 通过；偏差：冻结转移表无 `sending → dead`，耗尽时先 `sending → unknown` 再 `unknown → dead`；worker 尚未接入 `app` 与实际平台发送路径（切换留 M5-08/M5-10/M5-12），开关仍默认 `false`；下一步 M5-08）；此前 M5-06 已完成（2026-12-02；Local Channel 与 CLI/attach 接入：新增 `internal/gateway/local_channel.go`（仅记录 `AuthLocalToken`，route peer 为请求的 session key）与 `internal/app/local_control_plane.go`（LocalChannel + `StorePrincipalResolver` 映射 canonical `local_owner`、binding policy 保持请求 key 并二次校验、`CommandService` handlers 实现 `/new`/`/stop`/`/status`/`/queue`、技能展开与 live actor idle-only；`runtimeApprovalGate` 先按该 session 已知段过滤 pending 再交 Broker，`(sessionKey, principalID, approvalID)` 跨 session/principal 零调用拒绝）；`internal/localapi` 新增 `FeatureControlPlane`、`CommandRuntime`、`CommandResponse` 与 `POST /local/sessions/{key}/commands`（`/local/health` 仅在 Commands 非空时广告 feature），`attach` 遇 feature 时除 `/exit` 外全部经服务端命令面并保留 SSE/session/重连行为，`chat` 新增嵌入式 `internal/app/chat_control_plane.go`（固定内存 principal/binding，命令委托既有实现），`serve.go` 仅在开关打开时挂载；开关默认 `false` 时旧路径与协议不变，attach 仍不打开 DB；`internal/app/local_control_plane_test.go` 覆盖 canonical 身份、共享命令、跨 session 审批拒绝（Broker 零调用）与 owner 解析、attach TCP 控制面、嵌入式 chat；`make check` 与 `-race` 通过；本地入站尚未经 `gateway_inbox` 持久化，留待 M5-10；下一步 M5-07）；此前 M5-05 已完成（2026-12-02；统一 Command Service：`internal/gateway/command_service.go` 的 `CommandService.Execute` 以已校验 Envelope + verified Principal/Binding 为输入，交叉校验 principal/binding/session/channel/direction，复用 `internal/command` 注册表且只产生单一动作（message/skill/handled/rejected），未知斜杠经 `SkillExpander` 展开、找不到即拒绝不进入模型，歧义/非法参数/非法 envelope/运行中/不可用/越权/未找到返回稳定 rejection 与 gateway 错误码；优先级 approval/deny/stop=100、status/help=90（新增 `InboxPriorityStatus`）、其他命令=80、消息/技能=50；idle-only 经 `CommandStateReader` 检查 running/queued，reader 缺失 fail-closed；`ApprovalGate` 以 `(sessionKey, principalID, approvalID, decision)` 调用 Broker，服务只接受同时匹配当前 session+principal 的审批，跨 session/principal 零调用拒绝；`ApprovalPresenter`/`DefaultApprovalPresenter` 仅格式化请求/结果，Broker 仍是唯一决策点；local vs Telegram 逐字段对照、技能展开、审批绑定、idle-only 与单动作测试通过；`make check` 与 `-race` 通过；未接入 `app`，开发期开关仍默认 `false`；下一步 M5-06）；此前 M5-04 已完成（2026-12-02；持久 Inbox：`internal/model/gateway.go` 定义 `received→admitted→queued→dispatched→running→completed` 状态机（终态 rejected/expired/failed/cancelled，异常 unknown）与 `GatewayInbox` 记录校验；`internal/store/sqlite/gateway_inbox.go` 提供幂等唯一键（重复返回 canonical 行且 dedupe 先于容量）、非终态容量 10,000（超出 `GATEWAY_QUEUE_FULL`）、按 `priority DESC, received_at ASC, id ASC` 原子 claim（attempts+1、60s 租约）、owner 校验续租（过期返回 `GATEWAY_LEASE_LOST`）、启动恢复（dispatched/running→unknown `recovery_unknown`，admitted/queued 超 24h→expired `queue_timeout`，received 保留）与过期租约回收，同事务写 `gateway_events` 并填充 envelope `event_id`；`internal/gateway/inbox.go` 提供 `InboxStore` 消费者接口、`InboxManager`、优先级映射（approval 100/command 80/message 50/bulk 10）与 `InboxWorker`（20s 续租、handler 失败→failed `handler_error`、worker 停止→unknown `worker_stopped`、租约丢失取消 handler）；新增 store 侧 `queue_full`/`invalid_transition`/`lease_lost` 并映射为 gateway 结构化错误；测试覆盖生命周期/幂等/容量/非法转移/租约/并发 claim/启动恢复与 kill -9 持久性；`make check` 与 `-race` 通过；未接入 `app`，`gateway.control_plane.enabled` 开发期仍默认 `false`，终态保留期 GC 留待后续；下一步 M5-05）；此前 M5-03 已完成（2026-12-02；Principal 与 Binding 持久化：迁移 `0005_gateway_control_plane.sql` 按 §26.18.6 仅增 `gateway_principals`/`gateway_bindings`/`gateway_inbox`/`gateway_outbox`/`gateway_events` 五表与索引，`session_bindings` 与 pairing JSON 仍是 canonical 事实源；v4→v5 升级验证迁移前备份（0600）、既有 session key/会话/消息可读与重复打开幂等；新增 `internal/model/gateway.go` 持久化记录与校验、`internal/store/sqlite/gateway.go` principal/binding repository（identity 规范 ID、revoked/pending 不可复活、kind 不可变、跨 principal 需 `allowReassign`、unified 查询）与同事务 `gateway_events` 审计（created/updated/reassigned 含 previous principal、status 变更）、`internal/gateway/resolver.go` 消费者侧 `PrincipalStore`/`BindingStore` 接口、`StorePrincipalResolver`（local token→local_owner/trusted_local、pairing/allowlist→external_user、HMAC→service、internal→system，payload 自报身份被忽略，channel 不匹配/伪造 AuthKind/非 active 拒绝）与 `StoreBindingResolver`（精确 route→同 principal 父 thread 回退→显式/已有 unified（仅本地）→新建 isolated 或 `GATEWAY_UNAUTHORIZED`，跨 principal 仅 `AllowCrossPrincipal`，审计同事务）、`RouteSessionKey` 复用 `session.BuildKey`；`make check` 与 `-race` 通过；未接入 `app`，`gateway.control_plane.enabled` 开发期仍默认 `false`，旧路径不变；下一步 M5-04）；此前 M5-02 已完成（2026-12-02；Telegram 与 Webhook 包装为 Channel：新增 `internal/gateway/channel_adapter.go`（`NewInboundFromEvent` 保留 origin/claims/附件引用/topic-thread、chat_type 走 `content.metadata`、幂等键 `DeriveIdempotencyKey(origin)`；`PlatformChannel` 实现 Channel 生命周期/Health/`Send`，Markdown 能力降级、媒体与超限文本/附件结构化 `ChannelErrorUnsupported`，发送错误归类 Retryable/RateLimited/Permanent/Unsupported/Unknown）与可选 `gateway.InboundResultSink`（webhook sink 失败返回 HTTP 500 并释放 dedupe 供重试，Telegram offset 即 ack 仅记录失败并降级健康）；Telegram/Webhook `Capabilities()` 补齐 Approval/Commands（文本承载、gateway 解析），pairing/Authorizer/HMAC/附件下载/敏感文件阻断未改，adapter 不调用 Runtime、不解析业务命令；新增 `channel_adapter_test.go` 与两平台 `channel_test.go`（含旧 Router user+assistant+审计行为对照）；`make check` 与 `go test -race ./internal/gateway/...` 通过；未接入 `app`，旧路径与 `gateway.control_plane.enabled=false` 回退不变）；此前 M5-01 已完成（2026-12-02；Gateway Core 契约与骨架：新增 `internal/gateway/errors.go`（14 个结构化错误码）、`validation.go`（Envelope/Inbound 上限、ID 前缀、UTC、metadata 敏感键/深度、raw_ref 逃逸）、`envelope.go`（严格未知字段拒绝、`Inbound` 与已验证 `Principal`/`Binding` 分离、`NewInboundEnvelope` 仅接受 active 且通道一致的主体、幂等键派生）、`controlplane.go`（Principal/Claims/AuthKind、Binding/Admission/Route/EnvelopeRouter/OutboundDelivery）与 `channel.go`（`InboundEventSink`、EventSource/InternalOrigin/Channel、Health、5 类 ChannelError）；`gateway.control_plane.enabled` 加入配置与文档，开发期默认 `false` 且未接入 `app`；契约 fixture 改用真实 Envelope 校验，新增 fake channel 入站→准入→路由→出站闭环测试；`make check` 通过；旧 Telegram/Webhook/Local API 路径行为不变；下一步 M5-02）；此前 M5-00 已完成（2026-12-02；v1.1 Gateway Foundation 设计冻结与任务切分：用户确认全量 M5-00..M5-12、迁移 0005 新增 5 表、开发期 `gateway.control_plane.enabled=false` / v1.1.0 发布默认 `true`；`design.md` §26.18 定稿 Envelope/Principal/Binding/Channel 契约、Inbox/Outbox 租约与重试、14 个结构化错误码、表结构、§26.16 七项决策与旧路径回滚边界；新增 `internal/gateway/testdata/m5/contract.json` 与 `internal/gateway/m5_contract_test.go`；顺带修复 attach 测试的 turn 完成时序 flake；`make check` 通过；无运行时行为变化）；此前 M4-05 已完成（2026-12-02；v1.0.0 发布清单：新增 `CHANGELOG.md`、`SECURITY.md`、`docs/release-notes-v1.0.0.md` 与 `docs/v1-release-checklist.md`，README/ARCH/docs 与 CLAUDE 同步；LICENSE 经用户确认不添加（保留所有权利）；新增 `scripts/upgrade-smoke.sh` 与 `make upgrade-smoke`（上一版本 → v1.0.0，配置/`.env`/记忆逐字节保留、权限 0600、doctor、升级后备份恢复）；`make release VERSION=v1.0.0` 五平台归档 + `sha256sum -c`、`make release-smoke`、`DEPLOY_SMOKE_VERSION=v1.0.0 make deploy-smoke`、`UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke` 全部 PASS；P0 为 0，P1 记录在 limitations；tag/push、GitHub Release/GHCR 与真实平台门禁留待发布日；`make check`/Markdown 检查通过）；此前 M4-04 已完成（2026-12-02；性能、稳定性与崩溃恢复演练：新增 `internal/store/sqlite/m4_bench_test.go`（搜索/写延迟 benchmark、`SQLITE_FULL` 恢复、损坏 DB fail-closed）、`internal/ctxmgr/m4_bench_test.go`、`cmd/shelton/m4_gate_test.go`（真实二进制冷启动/RSS/100 会话/8 并行工具、provider 全挂、webhook 回调断网、DB 损坏 + 备份恢复）、`scripts/m4-gate.sh` 与 `make m4-gate`；实测冷启动 42ms、空闲 RSS 21.4 MiB、100 空闲会话 30.4 MiB/317 goroutines、8 并行 `sleep 1` 工具 1.02s、SQLite append P50 0.41ms/P95 0.86ms、搜索 ASCII/trigram/LIKE 5.23/5.71/0.29ms、60s soak 120 turns/0 失败/WAL 0；kill -9/磁盘满/DB 损坏/provider 全挂/gateway 断网演练全部通过，未修改生产代码；新增 `docs/m4-perf-report.md` 并更新文档索引/README/testing/limitations；已知限制：运行时 session actor 无 LRU/空闲淘汰（100 key 约 +9 MiB，1000 key 会超 80MB 目标）；`make m4-gate`/`make check`/Markdown 检查通过）；此前 M4-03 已完成（2026-12-02；用户与开发者文档：新增 `docs/getting-started.md`、`configuration.md`、`providers.md`、`tools.md`、`memory.md`、`skills.md`、`automation.md`、`gateways.md`、`security.md`、`troubleshooting.md`、`faq.md`、`migration.md`、`development.md`、`testing.md`、`limitations.md` 与 `docs/README.md` 索引；重写 `README.md` 与 `ARCH.md`；内容以实际 config/CLI/包行为为准，标注 webhook loopback 未强制、预算不硬停止、Dashboard 写边界、checkpoint/SSH 限制与发布前门禁；Markdown 链接/围栏检查与 `make check` 通过）；此前 M4-02 已完成（2026-12-02；安装与常驻部署：`install.sh` 支持 release 下载/校验安装（`--version`/`latest`/`--base-url`/`--archive`，仅 HTTPS 或 `file://`，`SHA256SUMS`/`--sha256` 校验，归档成员白名单）；新增 `internal/store/sqlite/backup.go`、`internal/app/backup.go` 与 `shelton backup|restore`（`VACUUM INTO` 快照 + manifest，排除 `.env`/checkpoint/artifacts/logs/gateway/run/curator，恢复前校验并移走现有数据、要求 `--yes`，离线持有 profile 锁）；新增 systemd 用户 unit、launchd plist、Docker Compose 示例、`docs/deploy.md` 与 `scripts/deploy-smoke.sh`/`make deploy-smoke`（`file://` release 安装、拒绝篡改归档、权限/doctor 检查、`systemd-run --user` 启动 serve 后 SIGKILL 并确认 systemd 以新 PID 重启、备份恢复；Linux/amd64 `deploy-smoke: PASS`）；发布归档包含模板并上传 `install.sh`；`make check`、未缓存 race、五平台交叉编译与五归档校验和通过；Docker/macOS/Windows/干净 VM 与真实 systemd reboot 列为发布前门禁）；此前 M4-01 已完成（2026-12-02；跨平台构建与打包：新增 `scripts/release.sh` 以 `CGO_ENABLED=0` 交叉编译 linux/darwin amd64+arm64 与 windows/amd64，`-trimpath -buildvcs=false` + `-ldflags` 注入 version/commit/date，Unix 确定性 tar.gz、Windows zip、`SHA256SUMS` 自检、可选 GPG 签名与可选 Docker 镜像；新增 `TestReleaseSmoke` 按发布参数构建二进制、校验 `shelton version` 并完成回环 fake provider 最小对话与 SQLite 落盘；`main.go` 嵌入 `time/tzdata`；新增 `Dockerfile`（distroless/static nonroot）、`.github/workflows/release.yml`（tag → GitHub Release + GHCR）、CI package/smoke job、`docs/release.md` 与 `docs/windows.md`；Linux 本机通过，macOS/Windows/WSL/Docker 运行时验证列为 CI/发布门禁；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-09 已完成（2026-12-02；M3 集成与门禁：新增 `cmd/shelton/m3_demo_test.go`，`TestM3GateDemo` 构建真实二进制并以回环 TCP `serve` + fake docker CLI 驱动验收——加固容器（只读根、cap-drop、no-new-privileges、pids/网络限制、bind mount、宿主 UID）与 `docker exec` 内不可信 terminal 任务、主 provider 429→备份 provider 服务全部 3 次调用、1000 输入/800 缓存读/100 输出 ×3 记录 cache read 2400 与成本 `$0.007020`（无缓存 `$0.013500`，-48%）、Dashboard 公开外壳与 bearer 数据 API/配置无密钥、官方技能安装 lock SHA256/scan/verify 与 started/completed 审计、回环导入 dial 前拒绝（0 请求、退出 1、`install.rejected`）、全局审计无密钥、checkpoint 回滚删除 terminal 写入文件、SIGINT 退出 0；`TestM3CompactionTokenEstimate` 记录 20040→7887 token（-60.6%）；新增 `scripts/m3-gate.sh`、`make m3-gate` 与 `docs/m3-gate-report.md`；本机无 Docker daemon，真实容器集成测试 skip 并列为发布前门禁；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-08 已完成（2026-12-02；Checkpoint / Rollback：`internal/checkpoint` 为每个规范化 workspace 在 `<home>/checkpoints/<key>/` 维护 bare shadow git（root commit + refs、隔离 git 配置/hooks/attributes、git 子进程仅继承白名单环境、`state.json`/`audit.jsonl`/`state.lock`）；`Begin` 写前快照、文件工具记录调用方路径、前台 terminal 重扫后 `diff-tree` 发现 shell 改动，后台 terminal 不覆盖；内置排除 `.env*`/密钥/凭据/VCS/依赖缓存，超过 `max_file_bytes` 的文件跳过且不进入回滚目标；数量与仓库大小配额剪枝最旧已关闭记录并 gc，先写 state 再删 ref（被裁剪 session 的会话级回滚 fail-closed）；回滚逐路径恢复或删除、符号链接 containment、拒绝目录替换、原子写、开放式记录需显式路径，会话级取最早快照并汇总已完成路径；`write_file`/`patch`/前台 `terminal` 审批后执行前自动 checkpoint、失败 fail-closed；`shelton checkpoint list/rollback/rollback-session/audit` 不取 profile 锁；chat/serve、cron workdir 与 subagent 均装配；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-07 已完成（2026-12-02；Memory/Skill Curator：`internal/curator` 以 `<home>/curator/` 文件保存 usage/suggestions/audit 与跨进程锁，`skill.UsageSink` 记录 View/Command/bundle 的成功、失败与估算 token；确定性检查覆盖记忆 ≥85% 容量、30 天未使用本地非只读技能与高失败率技能，可选 `auxiliary.curator` 审查最近 40 条消息（严格 JSON、仅记忆类、扫描后与现有条目精确匹配）；建议默认 pending，apply 前保存完整记忆快照、rollback 经 `memory.Manager.Restore` 恢复，`memory.auto_curate` 仅自动应用 ≤500 rune 的 `memory_add`；JSONL 审计与 `shelton curator status/suggestions/review/apply/dismiss/rollback/audit` CLI，serve 成功 turn 后 2 分钟防抖空闲审查；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-06 已完成（2026-12-02；Skills Hub 与 Bundles：`internal/skill/hub` 支持 HTTPS `SKILL.md`、GitHub codeload 子目录与内嵌官方目录导入，`skills/.hub/quarantine` 暂存、UTF-8/注入/凭据扫描、只复制正文显式引用的支持文件、SHA256 lock/verify 与 JSONL 审计；默认 HTTP client 拒绝私网地址；`skill-bundles/*.yaml` 多技能别名、缺失跳过、展开为 user 消息且 system prompt 字节不变；`shelton skills list/install/lock/verify/bundle ...` CLI；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-05 已完成（2026-12-02；Web Dashboard：`web/` 静态资源 `go:embed`、`internal/dashboard` 只读数据 API 挂载 `/dashboard/` 与 `/local/dashboard/`、bearer token 保护、会话/记忆/技能/cron/配置/日志/用量/健康页面、活跃会话 SSE、同源+`confirm` 保护的 cron 操作与 `dashboard.action` 审计；`make check`、未缓存 race 与五平台交叉编译通过）；此前 M3-04 已完成（2026-12-02；OpenAI Responses adapter：input items、`function_call`、message/function_call item id 保留、SSE/JSON；fallback 链：429/5xx/auth/超时、连续 3 次失败熔断 60 秒、标注实际 provider/model/Info；credential pool：多 key least-recently-failed + round-robin、401/403/429 轮换与 60 秒冷却、密钥不泄漏；`auxiliary.compression` 独立 provider/model/fallback 链；配置校验与契约/策略测试）；下一步为 `PLAN.md` 中的 `M3-09`（M3 集成与门禁）；M3-03 已完成（2026-12-02；Anthropic Messages adapter：system blocks、thinking/redacted_thinking 签名重放、tool_use/tool_result、每请求最多 3 个显式 `cache_control` 断点（API 上限 4）与 5m/1h TTL、cache usage 归一化、SSE 流式、错误分类、非流式回退与契约 fixture）；M3-02 已完成（2026-12-02；SSH 执行后端、fake `ssh` CLI 单元/装配测试与 `SHELTON_SSH_TEST_*` opt-in 真实集成测试）；M3-01 已完成（2026-12-01；Docker 执行后端）；M2-10 已完成（2026-11-29；10 分钟缩放 soak 1783 turns/0 失败通过；72h soak 与真实 Telegram 手工验收列为发布前门禁）。`shelton chat` 可用 OpenAI-compatible 端点连续对话，assistant 文本流式输出到 stdout，消息持久化到 SQLite，支持 `-q`、`--resume`、`/help`、`/new`、`/stop`、`/queue`、`/queue <msg>`、`/compact`、`/<skill> [args]`、`/exit` 和 Ctrl-C；`internal/tool` 已提供 Tool 接口、严格 schema 校验、Registry/Toolset 冻结与结构化错误；`internal/env` 与 local 后端提供进程组清理、超时、cwd、env 白名单、有界输出，以及有界读取、原子写入、Stat/Glob/Grep；`internal/security.PathGuard` 统一执行 workspace containment、符号链接解析与受保护路径检查；`terminal`、`process`、`read_file`、`write_file`、`patch`、`search_files` 已实现；`internal/approval` 提供硬黑名单分类器与审批 Broker，`terminal` 在执行前通过 Broker 授权（`off` 仍拒绝硬黑名单、超时拒绝、session 授权隔离、`always` 二次确认）；`internal/prompt` 已按 8 层固定顺序组装系统 prompt，支持 profile `SOUL.md`、项目根上下文文件（含 `.cursor/rules`）、20k rune 头尾截断与缓存边界，`PromptSnapshot` 可编码并持久化到 session，Runner 每会话冻结并在 resume 兼容时复用；`internal/security` 提供上下文注入扫描，并新增 `ScanMemory` 叠加凭据/持久化检测；`internal/memory` 已实现 `MEMORY.md`/`USER.md` 的 rune 上限、独立行 `§` 条目、add/replace/remove、唯一子串匹配、重复/超限返回当前状态、原子写 `0600` 与跨 Manager 的目录级进程锁，`MemorySnapshot` 生成设计规定的标题/百分比格式；Runner 仅在新 prompt 快照构建时读取记忆并在会话内冻结，`app.Chat` 已接入；`memory` 工具（toolset `memory`）返回实时 entries/usage，cron/subagent/readonly 预设排除该工具；`internal/skill` 已实现 `SKILL.md` YAML frontmatter 校验、本地与只读 external 目录发现（深度 4、隐藏/符号链接目录跳过、本地同名优先）、平台/工具条件过滤、按类别+名称稳定排序的 token 预算 L0 索引、L2 正文与受支持目录 L3 文件读取（每技能 PathGuard、符号链接逃逸/二进制/恶意内容拒绝）、六种 `skill_manage` 动作（外部只读、patch 唯一匹配、原子 `0600` 写入、目录逐级防符号链接）；`security.ScanSkill` 复用凭据模式与通用注入扫描但允许系统管理技能讨论 cron/systemd；`skills_list`、`skill_view`、`skill_manage` 工具（toolset `skills`）返回结构化错误；Runner 仅在新 prompt 快照构建时读取技能索引并冻结，resume 复用；`app.Chat` 接入技能索引，并在交互与 `-q` 模式把 `/<skill> [args]` 展开为带 `<skill>` 块的 user 消息，system prompt 字节不变；subagent 预设排除 `skill_manage`，readonly 预设保持排除。M1-09 新增 `internal/ctxmgr`：确定性 token 估算（含 tool call/reasoning）、usage 校准（只上调不低估）、preflight 50%/输入+输出 80% 触发、保护最后 N 条且不拆 tool 对的压缩计划、结构化摘要（复用主 provider）与确定性兜底、大工具结果 artifact+头尾预览；prompt 在 skills 后新增 cacheable `BlockContextSummary`；Store 新增原子 `CompactSession`（`parent_session_id`、binding 重定向、父段 `ended/compressed`、旧消息与 FTS 保留、失败回滚）与 `SearchMessages`（trigram FTS + 短查询 LIKE）；Runner 每次模型调用前预检、压缩后切换子 session/刷新快照/发 `context.compressed`、按实际 usage 校准，并提供公开 `Compact`；`app.Chat` 接入 `context.*` 配置与 artifacts 目录，`--resume` 已结束压缩段时自动跟随 active 子段。`internal/session` 新增 `Actor` 状态机（idle/running/compressing/closing）、有界 mailbox 与 turn 串行：非 queue 模式下新消息取消当前 turn 后排队，`SubmitQueued` 显式排队，`Interrupt`/`Compact`（仅 idle）/`Close`，outcome 经内部转发不阻塞 turn 循环；Runner 已接入冻结工具快照，每轮下发工具定义并执行 assistant `tool_calls` 后继续模型循环，同批调用并行上限 8、interactive 工具整批串行、结果按原始调用顺序落盘，取消时先持久化 assistant tool-call 与 `CANCELED` 结果且不产生部分 assistant；`internal/tool` 统一脱敏、超限结果 artifact（0600/路径净化/containment）、头尾预览与写失败截断；`internal/app/tools.go` 组合本地环境、进程管理器与 artifacts 并注册 terminal/process/文件/memory/skills 工具，技能可用性来自 probe-freeze，非 local 后端拒绝，无审批前端时危险命令 fail-closed；TTY chat 改为 Actor 异步 REPL，新增 `/stop`、`/queue` 开关与 `/queue <msg>`，`/new` 取消并重建，管道输入保持顺序。M1-11 新增 `internal/command` 集中命令注册表（规范名/别名、大小写不敏感精确匹配、唯一前缀、歧义/未知类型化错误、原始参数保留、`bypass`/`interrupt`/`idle-only` 运行策略），默认注册 `/new`（`/reset`）、`/stop`、`/status`、`/model`、`/queue`、`/approve`、`/deny`、`/skills`、`/memory`、`/compact`、`/resume`、`/help`、`/exit`（`/quit`）；CLI 用统一 `handleSlashCommand` 执行，未知斜杠先尝试 `/<skill>` 展开再提示且不进模型，运行中 idle-only 命令拒绝、`/new` 关闭并重建 Actor、`/model` 重建 Runner 并重启空闲 Actor、`/skills reload` 经新增 `agent.Runner.ReloadPrompt` 重建并持久化 prompt 快照、`/resume` 切换 session 并清理审批 grant、`/compact` 经 Actor/Runner 压缩并跟随子段；交互式非 one-shot CLI 注入审批 Broker 并渲染 `approval.requested`/`approval.resolved`，`/approve`/`/deny` 由 REPL 直接调用 Broker（不经 Actor），`/status` 在审批阻塞期间仍可查看状态、待审批与运行中工具；管道/one-shot manual 模式无审批前端时保持 fail-closed。docker/ssh、gateway 会话 Actor 与命令适配器、`/cron`、`/reload`、排队持久化留后续。M1-12 新增 `internal/app/m1_demo_test.go`：脚本化 fake OpenAI-compatible endpoint 驱动真实 `app.Chat` 完成临时项目读取→`check.sh` 失败→`patch` 修复→复检→`memory add`→`skill_manage create`→新会话复用的可重复 demo，并在 app 层回归硬黑名单（manual/`off`）、危险命令 fail-closed、路径穿越、注入记忆、超限记忆与审批超时；`docs/m1-demo.md` 汇总 demo 步骤、安全语料、测试报告、门禁表与工具/记忆/技能/审批用法。M2-01 新增 `internal/localapi`：HTTP/JSON + SSE server/client，Unix socket 与回环 TCP bearer token，严格 JSON、有界请求/响应、结构化错误码到 HTTP 状态映射；`internal/app.Runtime` 常驻装配 profile 锁、SQLite、provider、审批 Broker 与按 session/approval 的事件路由、memory/skills/工具冻结，以及每个 session key 的 Actor + 事件总线 + binding，启动/重启从 `session_bindings` 恢复 active 段并跟随压缩子段；`shelton serve` 支持 Unix socket（目录 `0700`/socket `0600`，仅清理死 socket）与 `--listen tcp://127.0.0.1:PORT`（仅回环、随机 32 字节 token 写入 `0600` 文件、不打印），`BaseContext` 让 SSE 在 SIGINT/SIGTERM 下优雅退出；`shelton attach` 是无 DB 的瘦客户端，SSE 渲染回复与审批、支持 `/help`/`/new`/`/stop`/`/status`/`/queue [msg]`/`/approve`/`/deny`/`/exit`/`/<skill> [args]`，断线指数退避重连并保持 session key；`session` 新增 `BuildKey`/`ValidateKey`/`LocalCLIKey`。测试覆盖 local API 路由/认证/错误映射/SSE/Unix 客户端、Runtime 对话与重启恢复、session key 隔离、审批往返、profile 双进程锁、TCP token/socket 权限、真实 `Serve`+`Attach` Unix socket 对话与运行时重启后的自动重连；`make check`、未缓存 race 与五平台交叉编译通过。Windows 命名管道与 `server.auto_start` 留后续（Windows 使用回环 TCP）；attach 暂不提供 `/compact`/`/model`/`/resume`/`/skills`/`/memory`，继续使用 standalone chat。M2-02 在既有 profile flock/独占句柄锁上补齐冲突提示（PID + `shelton attach`）；由于 schema 只有 `active|ended|interrupted`、没有 `running`，用 `state_meta` 的 `runtime.running_turn.<turnID>` 标记运行中 turn：`turnStateSink` 在 `turn.started` 同步写入、`turn.finished`（含取消/失败）清除；`Store.Recover` 启动时执行 WAL `wal_checkpoint(TRUNCATE)`、`quick_check(1)`，把标记所属 conversation 的 active 段标记 `interrupted` 并清空标记（turn 中压缩则命中 active 子段），Runtime 与 standalone Chat 启动均执行，访问 binding 或 `--resume` 到 interrupted 段时用 `ReactivateSession` 原 session id 重开并保留历史；优雅退出顺序为 Serve `Shutdown` → Actor 取消/落盘 → tools close → `Store.Close`（TRUNCATE checkpoint）→ 释放锁；测试覆盖 store 恢复/WAL、Chat 与 Runtime 启动恢复、turn 标记，以及真实二进制 kill -9（并发启动拒绝、崩溃后 WAL 非空、死 socket 替换、同 session id/历史可读、SIGTERM 后 WAL 0 与 socket 清理）；cron 状态恢复由 M2-05 完成。M2-03 新增 `internal/gateway` 平台无关层：`PlatformAdapter`（Name/Start/Stop/Send/Capabilities）、规范化 `MessageEvent`、`Router`（授权 → 命令 → 运行中守卫 → Submit/事件订阅 → turn 完成投递）、`Authorizer`（平台全放行 → DM 配对 → 平台 allowlist → 全局 allowlist → 全局全放行 → 默认拒绝；未知群组静默）、`Delivery`（rune 分片/围栏代码块保护、Markdown→纯文本降级、指数退避与 `Retry-After`、reply/topic、媒体单独发送、凭据型文件名阻断）、workspace/artifacts PathGuard 媒体解析与 TTL 去重；新增 `internal/gateway/pairing`：8 位无歧义码、1h TTL、每用户 10min 限流、每平台 3 pending、5 次错误锁定 1h、`0600` JSON 状态与跨进程文件锁；新增 `internal/gateway/platform/telegram`：`getMe` + long polling、私聊/群组/超级群组/forum topic 与文本/caption/photo/document/audio/video 规范化、群组 mention 与 `@otherbot` 过滤、multipart 发送、图片降级文档、`FetchAttachment` 大小限制、`sendChatAction`、token 校验与错误/日志脱敏；`app.startGateway` 仅在 `gateway.enabled && gateway.telegram.enabled` 时启动，token 只从 profile `.env` 读取且缺失时只报环境变量名，入站附件写入 workspace 内 `.shelton/gateway-inbox`（`0700`/`0600`，拒绝符号链接逃逸）；`Runtime.MessagesForSession` 按 session 取最终 assistant 文本（跳过 tool-call 与取消 turn）。`shelton pairing list|approve|revoke` 管理配对且不显示码。Telegram 命令支持 `/new`、`/stop`、`/status`、`/queue [msg]`、`/approve [id] [once|session|always|confirm]`、`/deny [id]`、`/help`、`/<skill>`；运行中普通消息默认中断、queue 模式排队，审批/停止/状态旁路，`/model`、`/compact` 等 idle-only 运行中拒绝；`gateway.default_deny: false` 是文档化 opt-out，默认仍拒绝。测试覆盖 httptest 长轮询/发送/下载、授权顺序、配对限流/锁定/权限、命令与审批、分片/降级/重试、媒体与敏感文件、app 装配与 inbox 逃逸、pairing CLI；`make check`、未缓存 test+race 与五平台交叉编译通过。M2-04 新增 `internal/gateway/platform/webhook`：常驻 HTTP adapter，route 固定映射 `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`；入站 `POST application/json` 以共享密钥对 `timestamp\nrequest-uri\nbody` 做 HMAC-SHA256（`X-Shelton-Timestamp` ±5 分钟、`X-Shelton-Signature: sha256=<hex>`）、64 KiB 上限、严格 JSON、按 route+message_id 10 分钟幂等、sink panic 保护与结构化状态码（401/400/413/415/404/405/500/503）；出站签名 POST 到 route `callback_url`，不跟随重定向，429/408/5xx/网络错误映射为 `RetryableError` 并由 `Delivery` 有界重试（默认 3 次）；`app.startGateway` 拆分 `startTelegramGateway`/`startWebhookGateway` 并以 `gatewayRunner.routers` 统一启停，webhook 的 Authorizer 使用 `AllowAllUsers`（HMAC 即凭证，绕过用户 allowlist/配对）且不配置 inbox/media roots；共享密钥只从 `.env` 读取（≥16 字节，错误只报环境变量名）且不写日志，`config.validate` 校验 route 路径/标识/chat_type/callback 与重复项。测试覆盖固定签名向量、错误密钥/篡改/缺失/过期签名、两种超限路径、重放与跨 route 隔离、严格 JSON、回调签名/query 绑定/重定向/重试上界、config 解析/校验与 app 装配启停。`/skills`、`/memory`、`/compact`、`/resume`、语音发送、消息编辑与轮次间后台压缩留后续。M2-05 新增 `internal/cron`：cron（五段，名称/范围/列表/步长、Vixie DOM/DOW OR、周 7 归一）/`every`/`every 1d at HH:MM`/RFC3339 `at` parser 与 IANA 时区；新增 `cron_jobs`/`cron_runs` 迁移与 Store 的 CRUD、原子 `ClaimCronRun`（旧 next 校验、暂停、一次性置空）、`FinishCronRun`/`SetCronJobResult`，`Store.Recover` 把遗留 `running` run 标为 `interrupted` 并返回 ID；Engine 每秒 tick，同 job 重叠记 `skipped_overlap`，全局 `max_parallel_jobs`，每次 run 默认 30 分钟超时，catch-up grace（默认 1h，至少 2 tick）内补跑一次、超出记 `missed`；`Service` 校验名称/prompt/script/skills/workdir/delivery/paused 并提供 list/show/pause/resume/run-now/delete/runs；`app` executor 创建独立 `conversation(kind=cron)` + `session(source=cron)`，按序注入技能正文，固定 workdir，cron 工具预设排除 `cronjob`/`memory`，脚本模式绕过 LLM，结果按 job 投递 gateway；无头审批 `approvals.cron_mode=deny|allow_safe`（`allow_safe` 额外放行 `command_allowlist`，硬黑名单始终优先）；`cronjob` 工具（create/list/show/pause/resume/run/delete/runs，隐藏脚本正文）与 `shelton cron ...` 离线 CLI；`startCron` 在 gateway 之后启动、`stopCron` 有界等待；启动恢复清理暂停任务的 next、为缺失 next 的循环任务重算，被抢占的一次性任务不重跑。测试覆盖 parser/engine/service/store/恢复/headless 审批/工具/executor/gateway 投递/CLI；`make check`、未缓存 test+race 与五平台交叉编译通过。默认回原会话投递、失败重试与 gateway 高级命令留后续。M2-06 新增 `internal/subagent`：`Manager` 固定 worker pool（`delegation.max_concurrent_children` 默认 3）、有界队列、单批最多 10 任务、goal 4000/context 20000 rune 上限；`subagent_jobs` 新增 `batch_id`/`task_index` 迁移与索引，Store 提供原子建批、条件 `Start`/`Finish`、排队取消、整批终态未投递选择、同事务追加通知并写 `delivered_at`、启动恢复 queued/running 为 unknown；`delegate_task` 工具支持 `goal/context` 或 `tasks`（二选一）并立即返回 handle，错误码 `DELEGATION_INVALID_REQUEST`/`DELEGATION_BUSY`/`DELEGATION_UNAVAILABLE`；`subagentExecutor` 为每个子 Agent 新建 `conversation(kind=subagent)` + `session(source=subagent,parent_session_id)`，无父历史、不加载 SOUL、注入项目上下文与只读记忆快照，继承父当轮冻结工具并扣除 `delegate_task`/`clarify`/`send_message`/`cronjob`/`code_execution`/`memory`/`skill_manage`，重建本地 terminal/process/文件/技能工具并在 M2-07 后注册父冻结工具名中的 MCP 工具，使用独立 local environment/process manager 并在结束时清理，迭代预算 `delegation.max_iterations`（默认 50），模型优先级 `delegation.model` → 请求模型 → 父 session → 默认，无交互前端时沿用 `approvals.cron_mode` 无头审批；Runner 新增 `NoticeProvider`，每个父 turn 构建 prompt 前最多投递一个已完成批次并重载历史，通知为带 `subagent_batch.batch_id` 的 user 消息加合成 assistant 确认，按 `task_index` 排序且只含 summary；`/stop`、`/new`、`/resume`、Runtime `Interrupt`/`NewSession`/`Close` 取消对应父 conversation 的子批次。新增 `docs/m2-subagent.md`；测试覆盖 manager 并发/顺序/取消/关闭、store 生命周期与恢复、delegate 工具、真实 Chat 的隔离与摘要投递、禁用工具继承、`/stop` 后 job 在退出前 cancelled 且真实子进程退出；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：固定深度 1（`max_spawn_depth` 预留 P2）、通知仅在父会话下一轮投递、无子 Agent 列表 UI/CLI、子会话保持 active 供审计。M2-07 新增 `internal/mcp`：stdio JSON-RPC 2.0（协议 `2024-11-05`）懒启动、`initialize`/`notifications/initialized`、分页 `tools/list`、`tools/call`、按 id 多路复用、进程组清理与 stderr 有界；工具命名 `mcp__<server>__<tool>`、toolset `mcp:<server>`、include/exclude 精确过滤，非法/超长名称、未闭合 schema、命中注入扫描的描述被跳过，schema 递归关闭 `additionalProperties`；env 只传安全基线（PATH/HOME/temp/locale）+ 显式 `env` + `PWD`；单请求超时映射 `MCP_TIMEOUT`，崩溃/启动失败以 250ms→30s 指数退避按需重启并串行化启动，进程退出映射 `MCP_UNAVAILABLE`；结果包装为 `untrusted:true` JSON envelope，文本 100k/结构化 32k rune 上限，image/audio/resource blob 只返回 MIME 与长度；新增 `approval.ToolRequest`/`Broker.RequestTool` 非 shell 审批路径，manual/smart 每次询问、`off` 放行、无前端 `APPROVAL_REQUIRED`、headless `deny` 全拒、`allow_safe` 仅放行 readOnly 注解工具，`always` 只写 Broker 内存不写 shell allowlist；`app.setupMCP` 注册到父 Agent、子 Agent 与 cron 注册表，Runtime/chat 关闭时统一清理；新增 `docs/m2-mcp.md` 与 `config.example.yaml` 示例。测试覆盖真实子进程崩溃恢复、超时、env 隔离、分页/过滤、审批路径、结果截断与并发；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：stdio-only、仅 tools 能力、无工具列表热刷新、协议版本不匹配仅记日志、Windows 不杀子进程树。M2-08 新增会话检索：`internal/model` 增加 `SessionSearchQuery/Hit/Result`；`Store.SearchSessionMessages` 以参数化 SQL 跨会话检索，纯 ASCII 走 `messages_fts`（unicode61），含非 ASCII 且每个词 ≥3 rune 走 `messages_fts_trigram`，短 CJK 词回退多词 `LIKE ... ESCAPE '\'`（转义 `\`/`%`/`_`）；用户输入解析为短语/词/前缀（`"..."`、`""`、`\"`、尾 `*`）后每词加引号，FTS 运算符不会进入语法；支持 `after`（含）/`before`（不含）/`source`/`session_id` 过滤、同 session 前后文窗口、固定最新优先、`limit+1` 探测 hasMore，以及 base64url 不透明双向 scroll 游标（消息 id keyset + 查询/过滤指纹，指纹不含 limit）；`session_search` 工具（toolset `memory`，schema 封闭，`context` 用 `*int` 区分省略与显式 0，结构化错误 `INVALID_QUERY`/`INVALID_FILTER`/`INVALID_SCROLL`/`SEARCH_FAILED`）注册到父 Agent、子 Agent（只读，父冻结工具名决定继承）与 cron（按工具名而非 toolset 排除 memory，因此可用）；`app.SessionSearchCLI` 与 `shelton session search` 离线 CLI（`--limit`/`--context`/`--before`/`--after`/`--source`/`--session`/`--scroll`/`--json`，持有 profile 锁需先停止 serve）；新增 `docs/m2-session-search.md`。测试覆盖 FTS/trigram/LIKE 路由、CJK 与特殊字符不产生 SQL 错误、时间/来源/会话过滤、前后文、双向游标与指纹校验、参数校验、工具 schema/错误映射、CLI 参数与 profile 隔离，以及 cron/子 Agent 工具集可见性；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：CLI 需停 serve；每页最多 50 条；短 CJK 词走 LIKE 扫描；FTS `content` 列为消息 JSON，按 `<`/`>`/`&` 等被 JSON 转义的标点检索可能不匹配；无 `session list/show/delete` 与正则/布尔查询。M2-09 新增用量、成本、审计与 doctor：迁移 0004 新增 `usage_events`/`approvals`/`tool_audit`（含 `turn_id`/`tool_call_id` 关联）；`internal/model` 新增 `UsageRecord/UsageFilter/UsageSummary/UsageGroup`、`ToolAuditRecord`、`ApprovalRecord`；`internal/provider` 新增 `Pricing`/`Estimate`/`Validate`，`model.pricing` 经 factory 注册到 router，按百万 token 计费并扣除 cache read/write，成本按 micro-dollar 取舍；`Store.RecordUsage` 原子更新 `sessions` 聚合并插入 `usage_events`（含压缩摘要调用），`QueryUsage` 支持 since/until/session/model 与按模型/会话/UTC 日聚合；`RecordToolAudit`/`RecordApproval` 只存脱敏截断摘要，审批请求先插入 pending、决定后 upsert；新增只读 `OpenReadOnly`（`mode=ro` + `query_only` + WAL reader）与 `Inspect`（`quick_check`/schema/大小/WAL）、`Ping`/`SchemaVersion`/`LatestSchemaVersion`；Runner 通过 `UsageRecorder` 记录每次模型调用并在每个工具调用后写 `ToolAuditSink`（turn/tool call、参数/结果摘要、状态、耗时；审批按 `tool_call_id` 关联）；`app.auditSink` 同时实现 `approval.AuditSink`/`agent.ToolAuditSink`/`gateway.AuditSink`，按 `logging.audit_file` 的目录/前缀输出每日 `audit-YYYY-MM-DD.jsonl`（默认 `logs/`，`0700`/`0600`、Detail 再脱敏并截至 2000 rune），事件含 `session.start`/`turn.*`/`tool.call`/`approval.*`/`context.compressed`/`session.error`/`cron.run.*`/`subagent.completed`/`gateway.denied`，best-effort（2s 超时、失败仅 warn）；`shelton usage`（`--today`/`--session`/`--model`/`--since`/`--until`/`--json`，退出码 0/1/2）只读聚合，可在 serve 运行时执行；`shelton doctor` 检查 profile 目录/config/`.env` 权限/DB 完整性/schema/迁移/文件锁/磁盘（Unix statfs；Windows skip）/可选 `--connectivity`，退出码 0/1/2，支持 `--json`；localapi 新增认证之外的 `GET /healthz`（`{status,version,checks[]}`，检查 DB/迁移、profile 锁、gateway、cron；仅总体 `error` 返回 503）；新增 `docs/m2-observability.md` 与定价示例。测试覆盖 usage 聚合/过滤/只读 WAL 可见性、审计 JSONL/脱敏/审批 upsert、Runner 用量与工具审计、pricing、doctor 权限/损坏 DB/锁、healthz 认证旁路与状态码、CLI 输出与退出码；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：`/metrics`（P1）与预算预警/停止未实现、JSONL 不自动轮转、Windows 磁盘检查 skip、成本依赖配置定价、审计 best-effort 可能丢失。M2-10 新增 M2 集成、Soak 与 MVP 门禁：`cmd/shelton/m2_demo_test.go` 以真实二进制、脚本化 OpenAI-compatible provider 和回环 webhook 完成 `serve` → local API `write_file` → `cronjob` 一次性任务 → 签名 webhook 入站/回调 → `/healthz` → SIGINT 优雅退出，再离线校验 `usage --json`、`cron runs`、`doctor --json` 与每日 JSONL 审计（session/turn/tool.call），入口 `make mvp-demo`/`scripts/mvp-demo.sh`；`cmd/shelton/m2_soak_test.go` 提供 opt-in soak（`SHELTON_SOAK_DURATION` ≥10s，workers 1–16，`every 1m` cron），采样 `/proc` RSS/线程/FD、SQLite/WAL 大小、`/healthz` 状态与 goroutine gauge，断言健康、线程/FD/goroutine/RSS/DB 增长上界、SIGTERM 退出码 0、WAL ≤1MiB、usage 调用数 ≥ turn 数、cron run 无失败，并可写 JSON 报告；入口 `make soak`/`scripts/soak.sh`（默认 10m，`SOAK_DURATION=72h` 为发布门禁）；`/healthz` 新增无用户数据的 `runtime` check（goroutine 数），`localapi.Client.HealthReport` 读取该报告；`internal/app/m2_gate_test.go` 覆盖 provider 429、连接中断后恢复、并行子 Agent 隔离（两个 child 同时阻塞、父历史只含按 `task_index` 排序的摘要、child transcript 不泄漏）、审计写失败 best-effort；doctor 磁盘检查支持注入 free-space probe 以测试 warn/error 阈值；修复 `openai_chat` 在 cancel request context 后才分类传输错误、导致断网被误报为 `canceled` 的 bug；`docs/m2-mvp-demo.md` 与 `docs/m2-soak-report.md` 记录 demo、soak 方法/结果、故障注入、已知问题与验收映射。限制：本次仅执行 10 分钟缩放 soak，72 小时长稳与真实 Telegram 端到端需在发布前按文档复跑；soak 不覆盖 gateway 流量；无 `/metrics`；Windows 跳过 soak/demo。M3-01 新增 `internal/env/docker`：每个 Runtime/cron run/subagent 创建单个长生命周期加固容器（`--read-only`、`--cap-drop=ALL`、`--security-opt=no-new-privileges`、`--pids-limit=256`、`--init`、默认 `--network=none`、受限 tmpfs `/tmp`、workspace 以宿主绝对路径 bind mount、默认宿主 UID:GID），terminal/process 经 `docker exec`，文件工具复用 bind mount 宿主侧的 `local.Local` 以保持 `PathGuard`/原子写/错误分类一致；容器后端跳过宿主审批但保留硬黑名单；启动、清理、命令超时与取消有界，启动失败与退出均 `docker rm -f`；`app.newExecutionEnvironment` 统一 local/docker 选择（当时拒绝未实现的 ssh），`config.validate` 校验 image/network，fake Docker CLI 覆盖生命周期/加固参数/环境/超时/文件边界/清理，真实 Docker 集成测试在 CLI/daemon/镜像缺失时 skip；`make check`、未缓存 race 与五平台交叉编译通过。限制：Windows 宿主拒绝 Docker 后端，文件操作走 bind mount 而非 `docker exec`，强杀 docker exec 客户端不保证立即向容器内进程发信号。M3-02 新增 `internal/env/ssh`：使用系统 OpenSSH 的单 multiplex master（`-M -N -S`、私有 `0700` control dir、`-O check` 启动轮询、`-O exit` + 兜底 kill 清理），固定 `BatchMode=yes`、`StrictHostKeyChecking=yes`、`ConnectTimeout=15`、`ServerAliveInterval=30`、`IdentitiesOnly=yes`，支持 `known_hosts` 与私钥路径但从不读取/记录私钥内容，连接/认证/主机密钥/control socket 错误（exit 255）映射 `UNAVAILABLE`；远端 workspace 必须为绝对已存在目录，握手用 `realpath -e` 解析并拒绝 `/`、系统目录与 `$HOME/.ssh`、`$HOME/.shelton`、`/etc` 内路径；Exec/Start 经 master 执行 `cd <cwd> && <command>`，超时/ctx 取消杀死本地 ssh 客户端进程组并按字节有界捕获输出；文件工具通过远程 POSIX 辅助脚本实现 `realpath` containment + 保护路径（125/126）、有界读取（默认 8 MiB、offset/limit）、`mktemp`+`chmod`+`mv` 原子写、GNU/BSD `stat`、`find -print0` + 本地 `path.Match` 的 Glob（1000 条）与逐文件取回 + 本地 Go regexp 的 Grep（候选 5000/单文件 1 MiB/结果上限），退出码映射 `FILE_NOT_FOUND`/`FILE_TOO_LARGE`/`SECURITY`/`TOOL_ERROR`/`UNAVAILABLE`；SSH 不是一次性沙箱，保留宿主审批与硬黑名单（`containerBackend=false`），忽略并警告 `terminal.env_passthrough`；`app.newExecutionEnvironment` 接入 ssh，cron/subagent 各自创建并清理；配置新增 `terminal.ssh.port/known_hosts/workspace` 校验与 warning；fake ssh CLI 覆盖生命周期/参数/cwd/退出码/超时/取消/后台 kill/连接失败/非法选项/系统目录/文件读写/大小限制/offset/逃逸/保护路径/含空格与引号路径/Glob/Grep/文件操作取消，真实 SSH 集成测试通过 `SHELTON_SSH_TEST_*` opt-in 且缺省 skip；`make check`、未缓存 race 与五平台交叉编译通过；限制：文件操作不是 SFTP、远端需 POSIX 工具、Glob/Grep 候选截断、Grep 逐文件往返、不转发环境变量、远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离、cron workdir 仍本地解析、远端 kill 非同步；本机无 sshd，真实集成未执行。M3-03 新增 `internal/provider/anthropic`：Messages API 适配器（`x-api-key` + `anthropic-version: 2023-06-01`，base URL 支持裸域名、`/v1` 与完整 `/v1/messages` 三种形式），system 转为 text blocks 并在最后一个 cacheable 块打 `cache_control`，最后一个 tool definition 与历史尾部各打一个断点（每请求最多 3 个，上限 4，`cache_ttl` 配置 `5m`/`1h`）；assistant 的 thinking/redacted_thinking 块按原始顺序存入 `Message.Extras["anthropic_thinking"]` 并在后续轮次优先重放（签名缺失的块不重放），text 与 tool_use 按顺序转换，连续 tool 消息合并为单个 user 消息的 tool_result 块并保留 `is_error`；响应与 SSE 流共用同一组装路径，流式支持 thinking/signature/text/input_json 增量、`message_start`/`message_delta`/`message_stop` 生命周期、usage 缓存字段合并与工具调用按到达顺序发出；Anthropic cache usage 归一化为 InputTokens 总数（含 cache write/read）加 CacheRead/CacheWrite 子集，以匹配 `Pricing.Estimate`；HTTP 状态与 `error` 事件映射为 `model.Error`（认证/权限/未找到/限流/超时/上下文超限/可重试 provider 错误），错误文本显式移除 API key 并经脱敏截断；流在任何可见文本/推理之前失败时单次回退非流式请求，已产生可见输出后不再重试；factory 接入 `anthropic_messages` 并更新 unavailable 测试，`config.validate` 校验 `cache_ttl` 仅用于 anthropic_messages 且值只能是 5m/1h；新增 golden 多轮请求 fixture、非流式响应与 SSE 契约 fixture（thinking/redacted、签名、文本、工具参数增量、缓存 usage），覆盖端点/请求头、思考重放、tool_result 分组、缓存断点数量与位置、图片 URL/base64、错误分类与脱敏、流式契约错误、非流式降级、可见输出后不降级和取消；`make check`、未缓存 race 与五平台交叉编译通过。限制：非流式回退只覆盖“尚无可见输出”的失败；内置模型目录尚未收录 Claude 模型（使用 32k/8k 保守元数据）；不实现 Anthropic server tools、citations、files API 与 message batches。M3-04 新增 `internal/provider/openai_responses`：Responses API `/v1/responses`（base URL 支持裸域名、`/v1`、完整端点），system 合并为 `instructions`，user/assistant/tool 转为 input items（`input_text`/`input_image`、`output_text`、`function_call`、`function_call_output`），扁平 function tools、`prompt_cache_key` 与 `store:false`；message/function_call item id 存入 `Message.Extras["openai_responses_items"]` 并在后续轮次回放；响应与 SSE 共用组装路径（text/refusal/reasoning delta、completed/incomplete/failed/error），usage 归一化为 Input（含 cached）/CacheRead 子集/Output/Reasoning，可见输出前单次非流式回退；错误映射与 key 脱敏。新增 `internal/provider/fallback.go`：按配置顺序切换，429/5xx retryable/auth/timeout/unavailable 可回退，非 retryable provider/context overflow/invalid/canceled 不回退；连续 3 次可回退失败熔断 60 秒、成功清零，全部熔断返回 `UNAVAILABLE`；切换改写 model 并按目标 MaxOutputTokens 收敛，成功事件标注实际 provider/model/Info，可见输出后不再切换。新增 `internal/provider/pool.go`：多 key least-recently-failed + round-robin，401/403/429 轮换并冷却 60 秒，5xx/超时不换 key，全冷却返回 `UNAVAILABLE`，`String`/stats 不含 key。Router 新增 `SetFallbacks`/`ResolveChain` 与共享 `BreakerRegistry`；factory 注册 `openai_responses`、多 key 自动 pool、`model.fallbacks` 与 `auxiliary` 独立链；config 支持 `api_key_env` 标量/列表、`keys`、`model.fallbacks`、`auxiliary.fallbacks` 及保留字段校验、字面量密钥 warning；Runner 新增 `SummaryTarget`，压缩摘要、成本与 usage 使用辅助目标，子会话继续主模型；Runtime/chat/cron/subagent 装配辅助目标；新增 `docs/m3-responses-fallback.md` 与契约/策略/factory/配置/辅助压缩测试；`make check`、未缓存 race 与五平台交叉编译通过。限制：fallback 不改变会话默认模型；熔断与 key 冷却仅进程内；无退避重试；辅助路由目前仅压缩；Responses 不实现 server tools/remote MCP/files/background/stored responses。M3-05 新增 `web/`（`embed.go` + `static/index.html`/`app.js`/`style.css`）与 `internal/dashboard`：静态外壳公开无数据，`/local/dashboard/` 数据 API 继续走 localapi bearer 认证；sessions（含绑定 key 与有界 transcript）、memory、skills、cron/runs、secret-free config、审计日志与 usage；Dashboard 通过 `dashboard.Data` 由 `app.Runtime` 复用 Store/memory/skill/cron，不直接打开 SQLite；前端 token 仅存 `sessionStorage`，用 `fetch` 解析 `/local/events?session=` SSE 跟随活跃会话，DOM 不使用 `innerHTML`；cron pause/resume/run 同时要求 `X-Shelton-Dashboard`、同源 `Sec-Fetch-Site`/`Origin` 与 `{"confirm":true}`，成功/失败写 `dashboard.action`；新增 `docs/m3-dashboard.md` 与静态/CSP、认证、CSRF、密钥脱敏、审计、usage、store 限界测试；`make check`、未缓存 race 与五平台交叉编译通过。限制：仅 cron 操作可写，记忆/技能/配置/会话只读；日志仅最新每日审计文件；浏览器需回环 TCP；无多用户/RBAC/分页/全文搜索 UI。M4-03 已完成，下一步是 `PLAN.md` 中的 `M4-04`（性能、稳定性与崩溃恢复演练）。

## 2. 唯一事实来源

| 文件 | 作用 | 修改规则 |
|---|---|---|
| `design.md` | 架构、模块边界、数据模型、安全模型、取舍 | 架构变更必须先改这里并经用户确认 |
| `PLAN.md` | 唯一下一步执行清单、任务状态、验收标准 | 可更新任务状态/备注；新增/删除任务需说明理由 |
| `CLAUDE.md` | Claude Code 工作约定 | 仅在用户要求或项目约定变化时更新 |

工作方式：

1. 读 `PLAN.md`，找到当前阶段第一个 `[ ]` 任务。
2. 读 `design.md` 中与该任务相关的章节（不必每次通读全文；先看 §0–§4，再按需看 §5–§19）。
3. 把任务标记为 `[~]`，实现最小可验证增量。
4. 跑质量门禁，更新 `PLAN.md` 状态与备注。
5. 进入下一任务；阶段门禁通过前不跳到下一阶段。

若 `PLAN.md` 与 `design.md` 冲突，以 `design.md` 为准，并在 `PLAN.md` 记录冲突与解决方案。

## 3. 当前阶段与优先级

- **M1（可用 Agent）已完成，M1 门禁已通过**（2026-11-28）；**M2-01（常驻运行时、本地 API 与 attach 客户端）已完成**（2026-11-28）；**M2-02（运行时锁、恢复与优雅退出）已完成**（2026-11-28）；**M2-03（Telegram Adapter）已完成**（2026-11-28）；**M2-04（通用 Webhook Adapter）已完成**（2026-11-28）；**M2-05（Cron）已完成**（2026-11-28）；**M2-06（子 Agent）已完成**（2026-11-29）；**M2-07（MCP Client）已完成**（2026-11-29）；**M2-08（`session_search` 与 FTS 查询）已完成**（2026-11-29）；**M2-09（用量、成本、审计与 doctor）已完成**（2026-11-29）；**M2-10（M2 集成、Soak 与 MVP 门禁）已完成**（2026-11-29；10 分钟缩放 soak + 可重复 72h harness；真实 Telegram 手工清单待发布前执行）；**M3-01（Docker 执行后端）已完成**（2026-12-01）；**M3-02（SSH 执行后端）已完成**（2026-12-02）；**M3-03（Anthropic Messages Adapter）已完成**（2026-12-02）；**M3-04（OpenAI Responses Adapter、Fallback 与 Credential Pool）已完成**（2026-12-02）；**M3-05（Web Dashboard）已完成**（2026-12-02）；**M3-06（Skills Hub 导入与 Bundles）已完成**（2026-12-02）；**M3-07（Memory/Skill Curator）已完成**（2026-12-02）；**M3-08（Checkpoint / Rollback）已完成**（2026-12-02）；**M3-09（M3 集成与门禁）已完成**（2026-12-02；`make m3-gate` 通过；真实 Docker 集成测试本机 skip，列为发布前门禁）；**M4-01（跨平台构建与打包）已完成**（2026-12-02；五平台 CGO-free 归档 + SHA256、可选 GPG 签名、Dockerfile/GHCR release workflow、版本注入与 `TestReleaseSmoke`、Windows/WSL 文档；Linux 本机验收，macOS/Windows/Docker 运行时验证列为 CI/发布门禁）；**M4-02（安装与常驻部署）已完成**（2026-12-02；`install.sh` release 下载/校验安装、`shelton backup/restore` 一致性备份与安全恢复、systemd/launchd/Compose 示例、`docs/deploy.md` 与 `make deploy-smoke`；Linux/amd64 smoke 通过，干净 VM/真实 systemd reboot/macOS/Docker/Windows 原生服务列为发布前门禁）；**M4-03（用户与开发者文档）已完成**（2026-12-02；新增 `docs/` 入门/配置/provider/工具/记忆/技能/自动化/gateway/安全/排障/FAQ/迁移/开发/测试/限制文档与索引，重写 README 与 ARCH，Markdown 链接/围栏检查通过）；**M4-04（性能、稳定性与崩溃恢复演练）已完成**（2026-12-02；新增性能基准与故障演练、`make m4-gate` 与 `docs/m4-perf-report.md`；冷启动 42ms、空闲 RSS 21.4 MiB、100 会话 30.4 MiB、SQLite append P95 0.86ms、kill -9/磁盘满/DB 损坏/provider 全挂/gateway 断网演练通过；session actor 无 LRU 淘汰列为当时已知限制，M6-01 已补齐）；**M4-05（v1.0 发布清单）已完成**（2026-12-02；新增 CHANGELOG/SECURITY/发布说明/发布检查清单，LICENSE 经用户确认不添加，`make release VERSION=v1.0.0` 五平台归档与校验、`deploy-smoke`/新增 `upgrade-smoke` PASS；tag/push 与真实平台门禁留待发布日）；**M5-00（v1.1 Gateway Foundation 设计冻结与任务切分）已完成**（2026-12-02；`design.md` §26.18 定稿 Envelope/Principal/Binding/Channel 契约、Inbox/Outbox 参数、14 个错误码与 5 表结构；契约 fixture/测试通过；`make check` 通过；无运行时行为变化）；**M5-01（Gateway Core 契约与骨架）已完成**（2026-12-02；Envelope/Principal/Binding/Channel/Admission/Route/OutboundDelivery 接口与校验、14 个错误码、严格 JSON 解码、敏感 metadata 拒绝、fake channel 闭环测试、`gateway.control_plane.enabled` 配置（开发期默认 `false`）；`make check` 通过；开关未接入运行时，旧路径行为不变）；**M5-02（Telegram 与 Webhook 包装为 Channel）已完成**（2026-12-02；`channel_adapter.go` 映射与稳定幂等键、`PlatformChannel` 实现 Channel、能力降级/结构化失败、webhook sink 失败 withholding ack、两平台契约与旧 Router 行为对照测试；`make check` 与 `-race` 通过；未接入 `app`，旧路径与回退开关不变）；**M5-03（Principal 与 Binding 持久化）已完成**（2026-12-02；迁移 0005 五表/索引与 v4→v5 升级/幂等测试；`internal/model/gateway.go` 持久化记录、`internal/store/sqlite/gateway.go` principal/binding repository 与同事务 `gateway_events` 审计、`internal/gateway/resolver.go` 按 AuthKind 映射 principal 与精确/thread 回退/unified/isolated binding 策略（跨 principal 需显式授权）；`make check` 与 `-race` 通过；未接入 `app`，开关仍默认 `false`）；**M5-04（持久 Inbox）已完成**（2026-12-02；`internal/model/gateway.go` inbox 状态机/记录校验、`internal/store/sqlite/gateway_inbox.go` 幂等/容量/claim/续租/启动恢复/过期回收与同事务 `gateway_events`、`internal/gateway/inbox.go` `InboxStore`/`InboxManager`/`InboxPriorityForKind`/`InboxWorker`；kill -9 后已持久化行不丢且 dispatched/running 恢复为 unknown；`make check` 与 `-race` 通过；未接入 `app`，开关仍默认 `false`）；**M5-05（统一 Command Service）已完成**（2026-12-02；`CommandService` 以 Envelope 为输入复用 `internal/command`，统一单一动作结果、优先级、idle-only 策略、技能展开不进入模型与审批 `(approval_id, session_key, principal)` 绑定；`ApprovalGate` 保持 Broker 为唯一决策点，`ApprovalPresenter` 仅负责展示；local/Telegram 对照、跨 session 审批拒绝与单动作测试通过；`make check` 与 `-race` 通过）；**M5-06（Local Channel 与 CLI/attach 接入）已完成**（2026-12-02；`internal/gateway/local_channel.go` 以连接鉴权材料（`AuthLocalToken`）构造入站，`internal/app/local_control_plane.go` 将 local transport 解析为 canonical `local_owner` 并复用 `CommandService`（`/new`/`/stop`/`/status`/`/queue`、技能展开、live idle-only）、`runtimeApprovalGate` 按 session 已知段过滤并绑定 `(sessionKey, principalID, approvalID)`，跨 session 审批拒绝且 Broker 零调用；`internal/localapi` 新增 `FeatureControlPlane`/`CommandRuntime`/`CommandResponse` 与 `POST /local/sessions/{key}/commands`，attach 遇 feature 后除 `/exit` 外全部经服务端命令面且保留 SSE/session/重连行为，standalone chat 新增嵌入式 Gateway 命令面；开关默认 `false` 时旧路径与协议不变，attach 仍不打开 DB；`internal/app/local_control_plane_test.go` 覆盖 canonical 身份、共享命令、跨 session 审批隔离、attach TCP 控制面与嵌入式 chat；`make check` 与 `-race` 通过；本地入站尚未经 `gateway_inbox` 持久化，留待 M5-10）；**M5-07（持久 Outbox）已完成**（2026-12-02；`internal/model/gateway.go` 新增 outbox 状态机/终态/记录校验，`internal/store/sqlite/gateway_outbox.go` 提供幂等入队、非终态容量 10,000、优先级 claim、租约续租/回收、启动恢复、过期租约与按状态计数（同事务 `gateway_events`），`internal/gateway/outbox.go` 新增 `OutboxManager`（实现 `OutboundDelivery`，支持 `ResolveUnknown` 仅 sent/failed/dead）与 `OutboxWorker`（健康探测、30s 发送超时、20s 续租并在租约丢失时取消发送、`Retry-After` 封顶 15m、指数退避 1s×2 封顶 5m、永久/不支持→failed、未分类/超时/停止→unknown、耗尽→dead）；测试覆盖 64 条转移边、恢复/对账、17 类非法记录、kill -9 持久性与 worker 重试/死信/幂等/损坏 payload；`make check` 与三包 `-race` 通过；未接入 `app` 与实际发送路径（切换留 M5-08/M5-10/M5-12），开关仍默认 `false`；死信按冻结转移表经 `sending → unknown → dead`）；**M5-08（Cron Internal Origin）已完成**（2026-12-02；`InternalOriginRouter` 以 `cron` internal origin + system principal（空 scope）+ job 级 binding 将 cron 结果写入持久 outbox，幂等键 `cron:<jobID>:<runID>:delivery`；`RunDeliverer` 保留旧投递回退；`startOutbox`/`stopOutbox` 与 `deliveryOutboxSender` 包装 legacy Delivery；`recoverCronDeliveries` 在启动时恢复最近 24h/最多 500 条已结束 run，skipped/missed/interrupted 不重跑；`gateway.control_plane.enabled=false` 时旧路径不变；测试覆盖入队/去重/恢复幂等/无 delivery 跳过与 worker 实发；`make check` 通过；M5-09（Subagent Internal Origin）已完成**（2026-12-02；`SubagentOriginRouter` 以 `subagent` internal origin + system principal（空 scope）+ 父会话 key 的路由级 binding 将批次通知写入持久 inbox，`subagent:<batchID>:notice` 幂等、bulk 优先级、64 KiB 清洗/截断、`running→completed`/失败转 unknown；`DefaultNoticeDeliverer`/`Manager.Options.Notices` 保持默认直接 SQLite 路径，`app` 仅在 `gateway.control_plane.enabled` 时装配并仅对已绑定父会话走 gateway inbox、standalone chat 回退直接写入；`EnqueueResult` 提供可选外部 outbox 投递；测试覆盖幂等/unknown 重试/排序/截断与 app 双路径；`make check` 通过；限制：外部投递无配置入口，unknown 行统一和解留待 M5-10）；**M5-10（恢复、幂等与事件游标）已完成**（2026-12-02；`internal/gateway/recovery.go` 新增 `RecoveryCoordinator`（`Startup`/`Reap`/`Prune`）与 `RetentionPolicy`：启动时在 Channel 与 worker 接收前完成 inbox/outbox 崩溃重分类、过期租约回收、unknown 和解与保留期裁剪（重分类/租约失败中止启动，裁剪失败仅计数），运行期每分钟 `Reap`、每 6h `Prune`；inbox unknown 仅在可证明副作用已完成时关闭（`subagentNoticeReconciler` 以 `subagent_jobs.delivered_at` 记 `reconciled_delivered`，不重跑 sink），outbox unknown 仅 `KindMessage` 以 `replay_<id>` 确定性幂等键重放一次、非消息/损坏/replay 行留人工；`internal/gateway/event_cursor.go` 新增 `evt_<seq>` 有界游标（limit 1–1000、fresh reader 从最老保留事件开始、裁剪/超前/空投影返回 `Reset` 与可续传游标、仅读 `gateway_events`）；`internal/app/gateway_recovery.go` 仅在控制面开关开启时于 `serve` 启动前执行 30s 有界恢复并在关闭顺序中先停恢复、后关 Runtime；测试覆盖启动顺序/中止/裁剪失败/和解矩阵/重放去重/跨数据库重启续传/生命周期；`make check` 与 `-race` 通过；偏差：Runtime 先打开以获得 Store（恢复期间无在途 turn）、事件游标暂未挂 Local API SSE（留 M5-11）、`startOutbox`/`newSubagentNoticeDeliverer` 的 `Recover` 保留为幂等安全网；下一步 M5-11）；**M5-11（可观测性、安全与限流）已完成**（2026-12-02；`internal/gateway/ratelimit.go` 新增入站限流（principal 60/min、channel 120/min、突发 1/4、key 上限 10,000），`CommandService` 仅对消息/技能消耗配额并返回 `GATEWAY_RATE_LIMITED` + `RetryAfter`，命令/审批旁路；`CommandAuditSink` 记录 `gateway.command.rejected`（不含正文）；`GatewayInboxStats`/`GatewayOutboxStats` 与 `/healthz` 的 inbox/outbox 积压、worker/恢复、已启用渠道与限流计数（阈值 8,000/5m，关闭开关行为不变）；附件引用-only + PathGuard 解析 + 敏感文件名阻断；Channel receipt 校验与错误摘要脱敏；outbox 事件按 §26.14 对齐 `gateway.delivery.*`（failed/dead/unknown 分开）；`m5_security_test.go` 七类安全语料通过；`make check` 与四包 `-race` 通过；偏差：限流/容量/健康阈值硬编码、限流尚未接 Telegram/Webhook 控制面、事件游标未挂 SSE、审批 `gateway.approval.*` 的 `gateway_events` 投影，均留 M5-12；下一步 M5-12）；**M5-12（集成、迁移与 v1.1 门禁）已完成**（2026-12-03；`internal/app/gateway_channels.go` 抽取共享 external channel spec，`internal/app/gateway_control_plane.go` 装配外部渠道/单 inbox worker/outbox 入队/审批投影/渠道健康，`serve.go` 按 recovery→local plane→channels→outbox→cron internal origin 顺序接线且关闭开关保持 legacy 路径，`local_control_plane.go` 改用 context 传递已验证 principal，`gateway.control_plane.enabled` 默认改为 `true`；`m5_12_test.go` 覆盖 Telegram fake、Webhook HMAC、审批投影、健康聚合、回滚/备份、未授权零状态、重复 stop；`make check`、`go test -race ./...`、15s soak（60 turns/0 失败/WAL 0）、kill -9 持久性、安全语料与 Markdown 检查通过；文档新增 v1.1 发布说明/检查清单并更新 gateways/configuration/automation/limitations/CHANGELOG/README；边界（2026-12-03 用户确认）：CLI/attach/Local API 保留 v1.0 同步请求/响应，不写 `gateway_inbox`/`gateway_outbox`；design.md §26.18.9 已记录理由与影响，§26.15 第 2 条据此限定为外部渠道与 internal origin。剩余仅为发布日人工门禁）；**M6-00（v1.2 多入口与本地连续性设计冻结）已完成**（2026-12-03；`design.md` §27 定稿 ACP v1 瘦客户端、Web chat shell、本地 gateway 事件游标、session actor LRU 128/45m、零迁移与 Windows 配置 smoke 修复；`PLAN.md` 新增 M6-00..M6-06、里程碑、依赖与 v1.2 门禁；无代码/运行时/schema 变化；下一步 M6-01）；**M6-01（Session actor LRU 与健康计数）已完成**（2026-12-03；`server.session_cache_size` 默认 128/1–10000 与 `server.session_idle_timeout_seconds` 默认 2700/60–86400，严格校验、样例与文档；`runtimeSession.lastUsed` 在 Submit/Subscribe/Status/Messages/Interrupt/NewSession/命令/审批访问时刷新；容量在 acquire/create 后同步检查并排除当前 key，1 分钟 idle reaper，只淘汰 idle、`Pending()==0`、无订阅者、无 pending approval、无未完成子 Agent 批次的 actor，删 map+`beginClose` 在 `Runtime.mu` 内、close 在锁外；无可淘汰项时保留超额并 warning/计数，不阻塞新会话；`/healthz` runtime 只输出 `sessions N/L; evictions; over_cap` 计数；测试覆盖容量/重开历史/idle/订阅/软上限/运行中排队/审批/并发，`make check` 通过；零迁移；下一步 M6-02）；**M6-02（ACP v1 编辑器桥）已完成**（2026-12-03；`internal/acp` 与 `cmd/shelton/acp.go` 提供 `shelton acp`：stdin/stdout JSON-RPC 2.0，复用运行中的 `shelton serve`，不打开 SQLite、不取 profile 锁、不自动启动第二个 runtime；支持 `initialize`、`session/new`、`session/prompt`、`session/cancel`、`session/request_permission`，prompt 文本 ≤64 KiB，workspace 必须等于 runtime workspace，会话 key `acp:local:<hex>`；先订阅 SSE 再提交，`message`/`skill` 结果不重复 POST `/messages`；审批选项映射与取消/错误/EOF 一律 deny；`/local/health` 新增 `workspace` 加法字段；E2E 用真实二进制确认 ACP 进程在 serve 持锁时可运行、不写 SQLite、stderr 无 prompt/密钥；`make check` 与 `-race` 通过；下一步 M6-03）；**M6-03（Web chat shell）已完成**（2026-12-03；Dashboard `web/` 新增 Chat 面板，只经 Local API 工作：token 仅存 `sessionStorage`，`/local/health` 探测 feature/workspace，默认 key `web:local:default` 并校验切换；`fetch` + Authorization 读取 SSE，断线重连后重载历史；控制面开启时走 `/commands`（`message`/`skill` 已由命令端点提交，前端不再 POST `/messages`），关闭时降级为 `/messages` 且斜杠命令客户端拒绝；渲染流式文本、thinking、工具活动、审批 once/session/deny、压缩提示、错误、Stop 与 New session，全部 `textContent`/`pre`，无 `innerHTML`/第三方脚本/cookie/localStorage/URL token；新增 `TestChatShellUsesSafeRenderingAndLocalEndpoints`、`TestWebChatFlowFeatureAndDegradedPaths` 与 opt-in `TestWebChatBrowserSmoke`（真实 serve + fake provider + headless Chrome DevTools pipe，控制面/降级、审批、取消、新会话与无重复提交，本机 PASS）及 `docs/web-chat.md`；`make check` 与 `-race` 通过；限制：纯文本、100 条历史、单 key、需回环 TCP、不写 gateway inbox/outbox；下一步 M6-04）；**M6-04（本地 gateway 事件游标）已完成**（2026-12-03；Local API 新增 `GET /local/gateway/events`：bearer、`session` 必填并经 `session.ValidateKey`、`cursor=evt_<seq>`、`limit` 1–1000 默认 100；仅在控制面开启时装配 `gateway.EventCursor`，关闭时 404 且不读旧事件；响应含 `events/cursor/has_more/reset/oldest_seq/latest_seq`，投影仅 `seq/event_id/type/channel/session_key/summary/created_at`，不含 principal/inbox/outbox/payload；`internal/app/local_gateway_events.go` 为 consumer-side adapter 并将 gateway 错误映射为 model 错误；`localapi.Client.GatewayEvents` 可读；端点不创建 session/不触发 turn/不写数据库；测试覆盖分页/过滤/裁剪 Reset/超前 cursor/空投影/非法 cursor/无认证/关闭开关/投影脱敏；docs/m2-observability §6、testing §3.10、README/CHANGELOG/limitations/ARCH 更新；`make check` 与 `-race` 通过；下一步 M6-05）；**M6-05（Windows 配置 smoke 修复）已完成**（2026-12-03；`config.example.yaml`、文档示例与 `cmd/shelton` 测试夹具中 `${SHELTON_HOME}` 路径改 YAML 单引号，避免 Windows `C:\Users\...` 在双引号标量触发 `\U` 非法转义；新增 `internal/config.TestExampleConfigLoadsWithWindowsStyleHome` 以 Windows 风格 home 加载真实样例；`.github/workflows/ci.yml` 恢复 `Release smoke (windows-latest)` 为必过项；`make check` 通过；Windows runner 实际通过需下一次 CI）；**M6-06（v1.2 集成与门禁）已完成**（2026-12-03；新增 `cmd/shelton/m6_demo_test.go`（`TestM6GateDemo` 以真实 `serve` + fake provider 覆盖 ACP 多轮/工具审批/取消/安全拒绝、Web chat `/commands`+SSE 单次提交、gateway 事件游标原始投影、LRU 驱逐与历史重开）、`TestM6VersionInterop`、`scripts/m6-gate.sh` 与 `make m6-gate`；零迁移验证 schema 仍 v5、`doctor`/`backup`/`restore` 与 v1.1 二进制互开；修复 ACP fake SSE 单通道竞争与 demo 的 idle 等待；`make check`、未缓存 `go test -race -count=1 ./...`、`make m6-gate`（demo 1.27s/互开 1.06s）、15s soak（60 turns/0 失败/WAL 0）、安全语料与 Markdown 检查通过；无 P0；v1.2.0 与 v1.2.1 已发布（v1.2.0 Windows SQLite URI 启动缺陷由 v1.2.1 修复）；真实平台与 72h soak 留发布日）；**M7-00（v1.3 可靠运营设计冻结）已完成**（2026-12-03；`design.md` §28 定稿预算硬保护（token 按 turn、成本按 conversation、80% 警告、`budget_exceeded`）、会话 `list/show/delete`（离线、`--yes`/`--dry-run`、conversation 级联）、`GET /local/metrics` 手写 Prometheus 文本与低基数指标、gateway 限流/容量/健康阈值/保留期可配置且默认不变、P1 保留治理与 attach 命令对齐、legacy 删除与 ACP `session/load` 仅评估；`PLAN.md` 新增 M7-00..M7-06；零迁移，schema 保持 v5；无代码/运行时/schema 变化；下一步 M7-01）。
- 不提前实现后续里程碑的 gateway、cron、子 Agent、UI；只做 `PLAN.md` 当前任务及必要依赖。
- MVP 切割线是 **M2 结束**；M3/M4 是 v1.0 强化与发布。
- 不实现 `design.md` 明确列为非目标的功能：多租户、20+ 平台、云沙箱、Python 插件、Electron、语音唤醒、RL 训练、向量数据库。

## 4. 技术栈与命令

### 4.1 技术栈（已定）

- Go 1.25+，`CGO_ENABLED=0`。
- Go module path：`shelton`（D1 已确认；发布到远程仓库前如需改名，统一执行并更新文档）。
- 许可证：暂不添加 LICENSE（D2 已确认）；不要自行创建许可证文件。
- SQLite：`modernc.org/sqlite`（纯 Go，FTS5）。
- CLI：`spf13/cobra`。
- 配置：`gopkg.in/yaml.v3`。
- 日志：标准库 `log/slog`。
- TUI：M0 纯 REPL；M2 起可引入 Bubble Tea。
- 不使用：cgo、Go `plugin`、ORM、Redis/Postgres/Kafka、外部消息队列、向量数据库。

### 4.2 构建与检查命令

Makefile 已提供以下目标：

```bash
make fmt        # gofmt -w
make vet        # go vet ./...
make test       # go test ./...
make test-race  # go test -race ./...
make lint       # staticcheck（若安装）
make build      # CGO_ENABLED=0 go build -o bin/shelton ./cmd/shelton
make check      # fmt-check + vet + test + test-race + build
make m3-gate    # M3 集成门禁：真实二进制 + fake docker + 回环 provider；有 Docker 时再跑真实容器测试
make m4-gate    # M4 性能与故障演练：冷启动/RSS/100 会话/并行工具、provider/gateway/DB 故障、kill -9、benchmark、60s soak
make release    # 五平台 CGO-free 归档 + SHA256SUMS（dist/）
make deploy-smoke # 部署烟雾：安装、systemd 重启、备份/恢复（Linux）
make upgrade-smoke # 升级烟雾：上一版本 → v1.0.0，配置/.env/记忆保留 + 备份/恢复
make release-sign # 额外生成 GPG 分离签名 SHA256SUMS.asc
make release-smoke # 当前平台版本注入 + 回环 fake provider 最小对话
make docker     # 构建 distroless 镜像
```

如需手动执行等价命令：

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go build -o bin/shelton ./cmd/shelton
```

当前（M2-01）可用：

```bash
go run ./cmd/shelton          # 打印版本
go run ./cmd/shelton config check --home /tmp/shelton-home --config config.example.yaml
go run ./cmd/shelton chat     # standalone REPL（需要可用的模型配置与密钥）
go run ./cmd/shelton chat -q  # 从 stdin 单轮对话
go run ./cmd/shelton chat --resume <session-id>
go run ./cmd/shelton serve    # 常驻运行时；默认 Unix socket，可 --listen tcp://127.0.0.1:PORT
go run ./cmd/shelton attach   # 附着到 serve 的瘦客户端；--session 指定 key
go run ./cmd/shelton pairing list                    # 列出 pending/approved 配对（不显示码）
go run ./cmd/shelton pairing approve telegram <code> # 批准配对
go run ./cmd/shelton pairing revoke telegram <id>    # 撤销配对
go run ./cmd/shelton cron list                       # 列出 cron 任务
go run ./cmd/shelton cron add nightly --schedule-kind every --schedule "every 2h" --prompt "summarize the day"
go run ./cmd/shelton cron show|pause|resume|run|runs|delete <job>
go run ./cmd/shelton session search "query"           # 跨会话检索；--limit/--context/--before/--after/--source/--session/--scroll/--json
go run ./cmd/shelton usage                            # 用量与估算成本；--today/--session/--model/--since/--until/--json
go run ./cmd/shelton doctor                           # 离线诊断；--connectivity/--json
go run ./cmd/shelton backup                           # 离线备份 profile（需停止 serve）；--out/--force/--json
go run ./cmd/shelton restore --from <archive> --yes   # 校验后恢复；现有数据移到 backups/pre-restore-<UTC>/
```

Telegram gateway：在 profile `.env` 设置 `TELEGRAM_BOT_TOKEN`，在 `config.yaml` 打开 `gateway.enabled`、`gateway.telegram.enabled`，然后 `shelton serve`。未授权私聊收到配对码；群组默认只响应 @bot 和斜杠命令。详见 `docs/m2-telegram-gateway.md`。

Webhook gateway：在 profile `.env` 设置 ≥16 字节的 `WEBHOOK_SECRET`，配置 `gateway.webhook.enabled`、`listen` 与 `routes`，然后 `shelton serve`。调用方对 `timestamp\nrequest-uri\nbody` 做 HMAC-SHA256 并发送 `X-Shelton-Timestamp`/`X-Shelton-Signature`；助手回复签名 POST 到路由 `callback_url`。HMAC 即凭证，路由绕过用户 allowlist/配对，应只监听回环地址。详见 `docs/m2-webhook-gateway.md`。

交互命令：`/help`、`/new`（`/reset`）、`/stop`、`/status`、`/model [name]`、`/queue [msg]`、`/approve`、`/deny`、`/skills [reload]`、`/memory`、`/compact`、`/resume <id>`、`/exit`、`/<skill> [args]`。`attach` 支持其中 `/help`、`/new`、`/stop`、`/status`、`/queue [msg]`、`/approve`、`/deny`、`/exit`、`/<skill> [args]`；高级命令继续使用 standalone chat。

`chat` 默认请求 SSE 流式响应：文本增量写 stdout，工具进度/错误写 stderr；端点返回普通 JSON 时按非流式处理，流在可见输出前失败时自动重试一次非流式请求。交互式非 one-shot TTY 会显示审批请求并接受 `/approve`/`/deny`；管道/`-q` 模式无审批前端，需要审批的命令 fail-closed。

`shelton serve`、`shelton doctor`、`shelton usage` 均已可用；M3+ 的 Dashboard、`/metrics`（Prometheus）与预算硬停止尚未实现，不要把它们当作已可用功能。

### 4.3 环境与数据目录

- 默认 home：`~/.shelton`（Linux/macOS）、`%LOCALAPPDATA%\shelton`（Windows）。
- 覆盖：`SHELTON_HOME`、`--home`、`--profile`。
- 测试**必须**使用临时 `SHELTON_HOME`（`t.TempDir()`），绝不读写真实 `~/.shelton`。
- 不把真实 API key、Telegram token、SSH key 写入仓库、测试 fixture 或日志。

当前开发机备忘（仅本机，不写入代码）：

```bash
export PATH=/home/bot/.local/go/bin:$PATH
export GOCACHE=/tmp/shelton-go-cache   # 默认 ~/.cache/go-build 当前不可写
```

其他机器按实际 Go 安装路径调整；`Makefile` 通过 `GO`/`GOFMT` 变量支持覆盖。

### 4.4 配置约定（M0-03 起）

- `internal/config` 是配置唯一入口；不要在业务包里直接读 `config.yaml` 或散落 `os.Getenv`。
- 默认 home：`~/.shelton`；命名 profile 使用 `<home>/profiles/<name>/`，`default` 使用根目录。
- 优先级：CLI flags > 进程环境 > `.env` > `config.yaml` > 内置默认值。命名 profile 先加载 base `.env`，再由 profile `.env` 覆盖（进程环境始终最高）。
- YAML 使用严格字段校验；新增配置字段必须同时更新 `Config` 类型、默认值、样例、校验和测试。
- 密钥只放在 `.env`/进程环境；provider 使用 `api_key_env`，不要新增会打印密钥的日志或错误。
- `${VAR}` 插值在 YAML 解析前进行；引用环境变量时在 YAML 中加引号，避免值含 `#`、`:` 等字符破坏解析。
- 测试配置必须使用 `t.TempDir()`；不要触碰真实 `~/.shelton` 或真实 `.env`。
- `config check` 的警告不失败，错误退出码为 1，参数错误为 2。

### 4.5 日志与 panic 约定（M0-04 起）

- 统一使用 `observability.NewLogger`；不要在业务包里另建未脱敏的 `slog` handler。
- 使用 `observability.Component/SessionID/TurnID/ToolCallID/ToolName/Err` 生成标准字段。
- 日志 message 和 attrs 都经过脱敏 handler；但脱敏只是纵深防御，禁止主动记录密钥、token、私钥。
- 文件日志权限 `0600`，目录 `0700`；测试使用 `bytes.Buffer` 或 `t.TempDir()`。
- session/tool 边界必须捕获 panic：优先 `observability.Protect`，或显式 `recover()` 后调用 `observability.Recover(value, logger, component)`。
- `Recover` 不自己调用 `recover()`；必须在 deferred 函数中把 `recover()` 的返回值传给它。
- 不要把 panic 静默吞掉；返回 `*PanicError` 并记录 stack。

### 4.6 领域模型约定（M0-05 起）

- `internal/model` 只依赖标准库；禁止引入 provider/store/tool/session 等上层包。
- 所有历史在交给 provider、压缩或存储前，先 `ValidateSequence`；损坏的持久化历史在边界处用 `Repair` 修复并记录 `RepairIssue`。
- `Repair`/`ValidateSequence` 的输入消息不可被原地修改；新增修复行为必须有表驱动测试和随机性质测试。
- 消息 JSON / prompt 相关序列化使用 `MarshalStable`；需要规范化 raw JSON（工具参数、provider extras）时使用 `CanonicalJSON`，不要手写 map 迭代生成 JSON。
- 跨模块错误使用 `model.NewError`/`WrapError`/`WrapErrorf` 和 `ErrorCode`；不要用字符串比较错误。
- provider 不透明字段放 `Message.Extras` 或 `Reasoning`，不要往 `Message` 顶层添加 provider 专属字段。
- `ToolCall.Arguments` 必须是合法 JSON；工具调用 ID 在一条 assistant 消息内唯一。
- 新增消息/状态字段时同步更新校验、修复、稳定序列化测试和 design.md。

## 5. 目录与依赖规则

目标目录（详见 `design.md` §20）：

```text
cmd/shelton/              # main，仅解析参数、调用 internal/app
internal/app/             # composition root：唯一允许同时依赖所有实现包
internal/config/          # config、home、profile
internal/model/           # Message/Event/Usage 等纯类型，只依赖标准库
internal/agent/           # AgentRunner、turn 状态机、预算、错误分类
internal/prompt/          # PromptBuilder、快照、上下文文件、缓存边界
internal/ctxmgr/          # token 估算、压缩、微压缩（不要命名为 context）
internal/provider/        # provider 接口、router、openai_chat/anthropic/responses
internal/tool/            # Tool 接口、registry、schema、内置工具
internal/env/             # local/docker/ssh 执行环境
internal/memory/          # MEMORY.md/USER.md、扫描、curator
internal/skill/           # SKILL.md、索引、管理、hub
internal/session/         # SessionActor、SessionManager、binding、LRU
internal/command/         # 斜杠命令注册表、别名/前缀解析、运行策略
internal/store/           # SQLite、migrations、repository、FTS
internal/gateway/         # adapter、auth、pairing、delivery、platform/*
internal/localapi/        # Unix Socket HTTP + SSE
internal/cron/            # schedule parser、scheduler、runner
internal/subagent/        # delegation、worker pool、结果事件
internal/mcp/             # MCP client
internal/approval/        # 审批、硬黑名单、broker
internal/security/        # 注入扫描、路径、SSRF、脱敏
internal/observability/   # slog、audit、metrics、usage、doctor
internal/tui/             # REPL/Bubble Tea
skills/                   # 内置技能
web/                      # 可 embed 的 Dashboard 静态资源
config.example.yaml       # 配置样例
.env.example              # 环境变量样例（无真实密钥）
```

依赖方向：

```text
cmd/app → agent/gateway/cron/subagent
        → provider/tool/store/memory/skill
        → model/config/security/observability
```

规则：

- `model` 不依赖业务包。
- `store` 不依赖 `agent`/`gateway`；只依赖 `model`、`config`。
- `provider` 不依赖 `tool`/`session`。
- `agent` 只依赖抽象接口（Store、ToolRegistry、ProviderRouter、EventSink、ApprovalBroker）。
- `gateway`/`cron`/`subagent` 依赖 `session.Manager` 或 `agent.Runner` 接口，不直接依赖具体实现。
- `app` 是唯一 composition root；显式注册 tool/provider/platform，不使用 `init()` 副作用。
- 不要创建 `internal/context` 包（与标准库 `context` 冲突），使用 `internal/ctxmgr`。

## 6. 实现不变量（必须守住）

1. **单运行时/profile**：同一 profile 只能有一个 `serve`/standalone Runtime；使用 profile 锁。
2. **会话串行**：同一 session key 同时只有一个运行中 turn；由 SessionActor 拥有历史，禁止多 goroutine 并发改消息。
3. **Prompt 稳定**：系统 prompt 无显式操作时字节级稳定；不得加入时间戳、随机数、session id、实时 token 数。
4. **冻结快照**：记忆与技能索引在会话开始时冻结；变更下次会话/显式 reload 生效。
5. **消息合法**：严格角色交替；tool_call 与 tool_result 成对；并行工具结果按原始调用顺序落盘。
6. **持续落盘**：user/assistant/tool 消息产生后尽快写 SQLite；压缩创建新 session segment，不删除历史。
7. **工具契约**：参数必须按 JSON Schema 校验；错误以结构化 JSON 返回模型；大输出落 artifacts + 预览。
8. **审批底线**：硬黑名单永远不可绕过；gateway 默认拒绝未知用户；审批超时默认拒绝。
9. **记忆边界**：字符上限按 rune；原子写；去重；注入/凭据/不可见字符扫描。
10. **路径边界**：所有文件工具解析符号链接并限制在允许根目录内；拒绝敏感路径。
11. **密钥不泄漏**：不写日志、不进 prompt、不进记忆、不进审计参数原文。
12. **单写者**：所有 SQLite 写通过 Store 的写队列/mutex；所有 SQL 参数化。

## 7. Go 编码约定

- 使用 `context.Context` 作为第一个参数；不要把它存进 struct；所有长操作必须可取消并设置超时。
- 并发必须有界：`errgroup`、worker pool、信号量；不要起无法回收的 goroutine。
- 错误使用 `fmt.Errorf("...: %w", err)` 包装；在模块边界映射为类型化错误/错误码；不要用字符串比较错误。
- 不要在库代码 panic；panic 只用于不可恢复的编程错误，并在 session/tool 边界 recover。
- 锁的持有范围尽量小；不要在锁内做网络/磁盘 I/O。
- 接口定义在消费者侧，保持小；不要为“未来可能用到”造大接口。
- 优先标准库；新增第三方依赖需用户确认，并说明用途/体积/许可证。
- 序列化必须稳定：使用结构体/有序字段，不依赖 map 迭代；prompt/tool schema 的顺序参与缓存。
- 日志用 `slog` 字段，不拼字符串；错误日志包含 component/session/tool 标识；不要记录密钥。
- 测试表驱动；使用 `httptest`、fake provider、临时目录；CI 不依赖真实网络/真实模型/真实 Telegram。
- 包名短小；避免 `util`/`common` 垃圾包；具体类型放在使用处附近。
- 注释解释“为什么”，不重复代码；导出的 API 写 GoDoc。
- 代码标识符、日志、工具错误消息使用英文；文档和面向用户的 CLI 帮助可使用中文。

### 7.1 SQLite 约定

- 使用 `modernc.org/sqlite`；不要引入 cgo 驱动。
- 连接打开即设置 WAL、`foreign_keys=ON`、`busy_timeout`、`synchronous=NORMAL`。
- 迁移使用 `go:embed` + `schema_version`；迁移前备份；迁移必须幂等。
- 所有写操作通过 Store 的串行写路径；不要在 handler/tool 中直接开写事务。
- 查询必须参数化；FTS 查询要转义用户输入，避免语法错误。
- 大字段/JSON 明确标注；时间统一使用 Unix 毫秒或秒（选定后全项目一致，优先 Unix 秒，与 design 一致）。

## 8. 安全规则（强制）

- 不把 secrets 写入代码、config.yaml、测试、日志、memory、prompt；使用 `.env`/环境变量，文件权限 0600。
- 不实现绕过审批的“捷径”；不要关闭硬黑名单；不要为了测试方便默认 `approvals.mode=off`。
- gateway 默认拒绝；未授权用户不能触发 Agent；配对码不写日志。
- 工具输出、网页、技能、记忆、MCP 结果视为不可信数据；不要拼进 system prompt 作为指令。
- 文件工具必须做路径规范化 + 符号链接解析 + 根目录约束；不要信任模型提供的相对路径。
- 网络工具必须做 SSRF 防护：拒绝 loopback/private/link-local/元数据地址；重定向逐跳校验。
- 外部命令/子进程使用进程组、超时、输出上限、env 白名单；取消时杀死整个进程组。
- 审计记录工具调用与审批，但参数只存脱敏摘要。

## 9. 测试与验证

- 每个任务至少包含：相关单元测试 + 必要的集成测试。
- 安全相关改动（审批、路径、注入、gateway 授权、密钥）必须新增/更新安全语料测试。
- prompt/消息/压缩改动必须有 golden 或不变量测试。
- 涉及并发/取消的改动必须跑 `go test -race`。
- 测试不访问真实模型、真实 Telegram、真实用户目录；用 fake/httptest/临时 home。
- 不在测试中执行 `rm -rf`、格式化磁盘、修改系统配置等破坏性命令；需要 shell 行为时使用临时目录和受控脚本。
- 测试失败必须修复或明确标记 `t.Skip` 并说明原因；不能静默忽略。

## 10. 工作流程（每个任务）

1. 阅读 `PLAN.md` 中当前任务及依赖；阅读 `design.md` 对应章节。
2. 将任务状态改为 `[~]`（只改这一项）。
3. 写一个最小垂直切片；先写测试（尤其是安全/存储/prompt 不变量）。
4. 实现，保持改动范围最小；不顺手重构无关代码。
5. 运行 `make check`（或第 4.2 节等价命令）；涉及 UI/gateway 时跑对应手工 demo。
6. 更新 `PLAN.md`：勾选任务，写一行备注（偏差/后续事项）。
7. 更新必要文档/配置样例。
8. 向用户报告：完成内容、验证命令/结果、遗留问题、下一步。
9. 不要自行提交 commit 或 push；只有用户明确要求时才执行。

## 11. 何时必须先问用户

- 修改 `design.md` 中的架构、数据模型、公共接口、安全默认值。
- 新增/替换第三方依赖、引入 cgo、修改 Go 版本基线。
- 新增数据库表/迁移、改变 session/message schema。
- 扩大 v1 范围（新平台、新工具、新 provider、Dashboard、插件机制）。
- 关闭/放宽任何安全策略（审批、黑名单、gateway 默认拒绝、路径限制）。
- 删除用户数据、修改真实 `~/.shelton`、运行破坏性命令。
- 需要真实 API key/Telegram token/外部服务才能继续。
- 发现 `design.md` 与 `PLAN.md` 冲突，且无法从文档中确定取舍。

不需要问的小事：变量命名、内部函数拆分、测试组织、日志措辞。按现有风格自行决定。

## 12. 完成定义（Definition of Done）

任务完成必须同时满足：

- 验收标准全部满足；可复现 demo/测试。
- 新增行为有测试；修复有回归测试；并发改动通过 `-race`。
- `make check` 通过（fmt-check/vet/test/test-race/build）。
- CI workflow 仍可通过（本地无法运行 GitHub Actions 时，至少本地模拟交叉编译）。
- 无密钥/敏感信息泄漏；无新增未批准依赖；无范围外功能。
- 文档、配置注释、PLAN 状态已更新。
- 没有遗留的调试代码、临时开关、`TODO` 未记录。
- 不破坏第 6 节不变量。

阶段门禁未通过时，不进入下一阶段；把阻塞原因写入 `PLAN.md` 进度日志。

## 13. 计划更新约定

- 任务状态：`[ ]` → `[~]` → `[x]`；阻塞用 `[!]` 并写原因。
- 不改任务编号；新增任务追加到当前阶段末尾，格式 `Mx-NN`。
- 删除任务用 `[-]` 并写明原因，不直接删行。
- 每个阶段结束时更新“进度日志”。
- 若实现与设计不一致，先更新 `design.md` 并记录决策，再改 `PLAN.md`。

## 14. 参考

- 架构与设计：[design.md](./design.md)
- 执行计划与当前任务：[PLAN.md](./PLAN.md)
- 上游参考：Hermes Agent 官方文档 <https://hermes-agent.nousresearch.com/docs>；仓库 <https://github.com/NousResearch/hermes-agent>

最后更新：2026-12-03（M7-00 v1.3 可靠运营设计冻结：`design.md` §28 定稿预算硬保护、会话生命周期、Prometheus 指标与可配置限制；`PLAN.md` 新增 M7-00..M7-06；零迁移，无代码变化；此前 v1.2.1 已发布并修复 v1.2.0 Windows SQLite URI 启动缺陷，v1.2 M6-06 集成门禁 `make m6-gate` 通过；v1.1 互开、`doctor`/`backup`/`restore`、15s soak、`make check`、未缓存 `-race` 与 Markdown 检查通过；真实平台与 72h soak 留发布日）
