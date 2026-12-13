# Shelton 执行计划（Implementation Plan）

- 依据：[design.md](./design.md) v0.1
- 计划版本：v1.12（2026-12-13 会话恢复、分支与归档 M17；v1.11.3 已发布）
- 日期：2026-12-13
- 执行方式：单人 + Claude Code，按阶段顺序推进，阶段门禁通过后才进入下一阶段
- 预估总量：v1.0 约 75–85 人日（M0–M4；其中 M0–M2 为 MVP 约 54 人日，单人全职约 15–17 周）；v1.1 追加约 22 人日（M5）；v1.2 追加约 10.5 人日（M6）；v1.3 追加约 14 人日（M7，其中 P0 约 10.5 人日）；v1.4 追加约 9 人日（M8，其中 P0 约 5.5 人日）；v1.5 追加约 11 人日（M9，其中 P0 约 8 人日）；v1.6 追加约 9.5 人日（M10，其中 P0 约 7 人日）；v1.7 追加约 11.5 人日（M11，其中 P0 约 9.5 人日）；v1.8 追加约 13 人日（M12，其中 P0 约 9 人日）；v1.9 追加约 15 人日（M13，其中 P0 约 10 人日）；v1.10 追加约 13.5 人日（M14，其中 P0 约 9.5 人日）；v1.11 追加约 17 人日（M15，其中 P0 约 8.5 人日）
- 状态：v1.12.0 已发布（2026-12-13；tag `v1.12.0` → `dfa30df`，Release run `49069565296`；M17-00..M17-06 完成；schema v7；Resume/Fork/Archive、CLI、Dashboard；ACP 跨入口限制已记录）。此前 v1.2.2 已发布（2026-12-05；M7-07 ACP `session/load` 与 M7-08 per-session workspace 及 provider 工具调用修复进入 v1.2.2；零迁移，schema 仍 v5；本机门禁与发布材料见 `docs/v1.2.2-release-checklist.md`）。M7-01（预算硬保护）已完成（2026-12-06；`agent.Runner` 按 turn 累计 `Usage.Total()`（含压缩摘要）、按 conversation 从 `usage_events` 读取成本基线且读取失败 fail-closed；模型调用边界检查，越界落盘确定性摘要并以 `budget_exceeded` 结束，工具调用越界写 assistant tool-call + 全部 `CANCELED` 结果，最终回答越界仍完成；80% 每 turn/维度一次 `budget.warning`，越界 `budget.exceeded`，未知定价 `budget.cost_unknown` 且 token 上限仍生效，`doctor` 对未定价模型 warn；chat/serve/gateway/cron/subagent 全部装配并共享进程计数，gateway 投递预算摘要；`internal/agent/budget_test.go` 与 `internal/app/budget_app_test.go` 覆盖边界/累计/子 Agent 独立/`0` 关闭/未知定价/各入口；零迁移，schema 仍 v5）。M7-02（会话生命周期 CLI）已完成（2026-12-06；新增只读 `shelton session list`（默认 20、上限 200、可按 source 过滤）与 `shelton session show <session-id|session-key>`，二者使用 `OpenReadOnly`、不取 profile 锁，serve 运行时可执行，`show` 输出元数据/usage/绑定/压缩与子 Agent 血缘；新增 `shelton session delete`（独占 profile 锁、`--yes` 必需、`--dry-run` 零写入预览、`--json`），以 conversation 为单位在单个事务内按 §28.3.2 级联压缩段与 subagent 子孙、messages/FTS、usage、approvals/tool_audit、session/gateway bindings、gateway 终态队列与终态子 Agent job，`cron_runs.session_id` 置 NULL 保留历史，`gateway_principals`/`gateway_events` 保留；存在 queued/running 子 Agent job 或非终态 gateway 队列行时整体拒绝（回滚），删除后逐表验证零残留，提交后写不含正文的 `session.deleted` 审计；`internal/model/session_admin.go`、`internal/store/sqlite/session_admin.go`、`internal/app/session_admin.go`、`cmd/shelton/session.go` 与 store/app/CLI 三层测试覆盖级联计数、拒绝、外键回滚、锁冲突、dry-run 与审计；`docs/session-lifecycle.md` 新增并同步 README/ARCH/docs/limitations/CHANGELOG；零迁移，schema 仍 v5；`make check` 与 `make m6-gate` 通过；下一步 M7-03）。M7-03（Prometheus 指标与可配置限制）已完成（2026-12-06；Local API 新增 Bearer 认证的 `GET /local/metrics`（`text/plain; version=0.0.4; charset=utf-8`，手写 exposition，5s 上限，只读零写入），输出 build/uptime、session LRU、turn 状态、预算、gateway inbox/outbox 状态与最老待处理、渠道健康、限流拒绝与 cron job 状态；控制面/cron 关闭时省略对应分组，单源失败只递增 `shelton_metrics_collect_errors_total{source}` 并仍返回 200，标签仅固定枚举/渠道名/build 信息；新增 `gateway.control_plane.limits`（13 字段，默认等于 v1.2 硬编码值，`0` 取默认，越界被 `config validate` 拒绝）并装配到 limiter、inbox/outbox 容量、`/healthz` backlog/oldest 阈值与 `RetentionPolicy`；v1.2 默认行为不变，回滚 v1.2 需删除 `limits` 块；零迁移，schema 仍 v5；`make check` 与 `make m6-gate` 通过；下一步 M7-04）。M7-04（保留期与磁盘治理）已完成（2026-12-06；`context.artifact_ttl_days` 生效，`serve`/standalone `chat` 启动后立即执行一次、之后每 6 小时清理 `<home>/artifacts` 下 mtime 超窗的普通文件（符号链接/目录/非普通文件跳过，0 关闭）；新增 `logging.audit_retention_days`（默认 30）与 `cron.run_retention_days`（默认 90，0 取默认），启动后与每天清理历史 `audit-YYYY-MM-DD.jsonl`（当天文件与其他文件永不删除）和超过窗口的终态 cron run（每个 job 最新终态结果与全部 running 保留），1000 行有界批次与短事务；`shelton doctor` 新增只读 `capacity` 报告（DB+WAL/artifacts/审计/checkpoints、最大子目录、>2 GiB warn、200k 条目上限、从不删除）；清理失败 best-effort 并写仅含计数的 `retention.prune` 审计，不触碰消息/usage/会话/记忆/gateway 队列；零迁移，schema 仍 v5；`make check` 与 `make m6-gate` 通过；下一步 M7-05）。M7-05（attach 命令对齐）已完成（2026-12-06；`localCommandPlane` 经既有 `POST /local/sessions/{key}/commands` 注册 `/compact`（仅 idle，经 Runtime Actor 压缩并跟随新段/刷新 binding/清理旧段审批）、只读 `/skills` 与 `/memory`；格式化抽到 `internal/app/command_format.go` 并与 standalone chat 共用，输出一致；`CommandServiceOptions.HelpSuffix` 说明 `/model`、`/resume`、`/skills reload` 仅 standalone chat；attach 客户端仅为 `/compact` 使用 5 分钟超时，控制面关闭时客户端拒绝三命令；测试覆盖平面输出/压缩/binding、TCP e2e（运行中拒绝→空闲压缩→新段）、降级路径与 help suffix；零迁移，schema 仍 v5；`make check`、`make m6-gate` 与 Markdown 检查通过；下一步 M7-06）。此前 M2-10 已完成（2026-11-29；10 分钟缩放 soak 1783 turns/0 失败通过；72h soak 与真实 Telegram 手工验收留作发布前门禁）；M3-01 Docker 执行后端已完成（2026-12-01；本机无 Docker，真实集成测试待有 daemon 的机器执行）；M3-02 SSH 执行后端已完成（2026-12-02；本机无可用 sshd，真实集成测试待有远端主机的环境执行）；M3-03 Anthropic Messages Adapter 已完成（2026-12-02；golden 请求、非流式响应与 SSE 契约 fixture 通过）；M3-04 OpenAI Responses Adapter、Fallback 与 Credential Pool 已完成（2026-12-02；契约/策略/factory/配置/辅助压缩测试通过）；M3-05 Web Dashboard 已完成（2026-12-02；嵌入静态资源、bearer 保护的只读数据 API、同源/确认保护的 cron 操作与 dashboard.action 审计；`make check`/未缓存 race/五平台交叉编译通过）；M3-06 Skills Hub 导入与 Bundles 已完成（2026-12-02；URL/GitHub/官方导入、quarantine/扫描/SHA256 lock/审计、引用文件复制、bundle 解析与 `shelton skills` CLI；`make check`/未缓存 race/五平台交叉编译通过）；M3-07 Memory/Skill Curator 已完成（2026-12-02；技能使用统计、确定性/可选模型审查、建议 apply/dismiss/rollback、`memory.auto_curate` 低风险新增、JSONL 审计与 `shelton curator` CLI；`make check`/未缓存 race/五平台交叉编译通过）；M3-08 Checkpoint / Rollback 已完成（2026-12-02；shadow git 快照、写前/终端自动 checkpoint、文件级/会话级回滚、配额裁剪、JSONL 审计与 `shelton checkpoint` CLI；`make check`/未缓存 race/五平台交叉编译通过）；M3-09 M3 集成与门禁已完成（2026-12-02；真实二进制 demo 覆盖容器内不可信任务、429 fallback、缓存成本、Dashboard 认证/脱敏、技能导入审计与 SSRF 拒绝、checkpoint 回滚与压缩 token 对比；`make m3-gate` 通过，真实 Docker 集成测试本机 skip 并列为发布前门禁）；M4-01 跨平台构建与打包已完成（2026-12-02；五平台 CGO-free release 归档 + SHA256、可选 GPG 签名、Dockerfile/GHCR release workflow、版本注入与 `TestReleaseSmoke`、Windows/WSL 文档；Linux 本机验收，macOS/Windows/Docker 运行时验证依赖 CI/人工门禁）；M4-02 安装与常驻部署已完成（2026-12-02；release 下载/校验安装、`shelton backup/restore`、systemd/launchd/Compose 示例与 `deploy-smoke` 通过；干净 VM/真实 systemd reboot/macOS/Docker/Windows 原生服务列为发布前门禁）；M4-03 用户与开发者文档已完成（2026-12-02；新增入门/配置/provider/工具/记忆/技能/自动化/gateway/安全/排障/FAQ/迁移/开发/测试/限制文档与索引，重写 README 与 ARCH；Markdown 链接与围栏检查通过）；M4-04 性能、稳定性与崩溃恢复演练已完成（2026-12-02；冷启动 42ms、空闲 RSS 21.4 MiB、100 会话 30.4 MiB、8 并行工具 1.02s、SQLite append P95 0.86ms；kill -9/磁盘满/DB 损坏/provider 全挂/gateway 断网演练通过；`make m4-gate`）；M4-05 v1.0 发布清单已完成（2026-12-02；CHANGELOG/SECURITY/发布说明/发布检查清单；LICENSE 经用户确认不添加；`make release VERSION=v1.0.0` 五平台归档、`deploy-smoke` 与新增 `upgrade-smoke` PASS；tag/push 与平台门禁留待发布日）；M5-00（v1.1 Gateway Foundation 设计冻结与任务切分）已完成（2026-12-02；design.md §26.18 定稿，用户确认全量 M5、迁移 0005 五表与开关默认策略；契约 fixture/测试就绪）；M5-01（Gateway Core 契约与骨架）已完成（2026-12-02；Envelope/Principal/Binding/Channel/Admission/Route/OutboundDelivery 接口与校验、14 个错误码、严格 JSON 解码、敏感 metadata 拒绝、fake channel 闭环测试与 `gateway.control_plane.enabled` 配置；`make check` 通过；开关未接入运行时，旧路径行为不变）；M5-02（Telegram 与 Webhook 包装为 Channel）已完成（2026-12-02；`NewInboundFromEvent` 映射与稳定幂等键、`PlatformChannel` Channel 实现、能力降级/结构化失败、webhook 失败 withholding ack、Telegram/Webhook 契约与旧 Router 行为对照测试）；M5-03（Principal 与 Binding 持久化）已完成（2026-12-02；迁移 0005 五表与索引、v4→v5 备份/幂等测试、canonical `session_bindings`/消息保持可读；`internal/model/gateway.go` 持久化记录、`internal/store/sqlite/gateway.go` principal/binding repository 与同事务 `gateway_events` 审计；`internal/gateway/resolver.go` 按 AuthKind 映射 principal、精确/thread 回退/unified/新建 binding 策略、跨 principal 显式授权；`make check` 与 `-race` 通过；未接入 `app`，开发期开关仍默认 `false`）；M5-04（持久 Inbox）已完成（2026-12-02；`gateway_inbox` 幂等/容量/状态机/租约/启动恢复与 kill -9 持久性测试；`InboxManager`/`InboxWorker` 消费者与续租；`make check` 与 `-race` 通过；未接入 `app`，开关仍默认 `false`；下一步 M5-05）；M5-05（统一 Command Service）已完成（2026-12-02；`CommandService` 以 Envelope 为输入统一解析/优先级/运行策略/审批绑定，`ApprovalPresenter` 与 `ApprovalGate` 分离展示与决策，local/Telegram 跨入口对照测试通过；`make check` 与 `-race` 通过）；M5-06（Local Channel 与 CLI/attach 接入）已完成（2026-12-02；`LocalChannel` + canonical `local_owner` 解析、`localCommandPlane` 统一命令面与 session 级审批门禁、`POST /local/sessions/{key}/commands` 与 `FeatureControlPlane`、attach/chat 控制面接线、跨 session 审批拒绝与嵌入式 chat 测试；开关默认 `false` 时旧路径与协议不变；`make check` 与 `-race` 通过；本地入站尚未经 `gateway_inbox` 持久化，留待 M5-10；下一步 M5-07）；M5-07（持久 Outbox）已完成（2026-12-02；`gateway_outbox` 幂等/容量/优先级 claim/租约续租/启动恢复/过期租约/死信与 `gateway_events` 审计；`OutboxManager` 实现 `OutboundDelivery`（outbound Envelope 稳定 JSON、按 kind 优先级、`ResolveUnknown` 仅 sent/failed/dead）；`OutboxWorker` 探测渠道健康、30s 发送超时、20s 续租并在租约丢失时取消发送，成功写 receipt，限流尊重 `Retry-After`（封顶 15m），指数退避 1s×2 封顶 5m，永久/不支持→failed，未分类/超时/停止→unknown，耗尽→dead；`gateway_outbox` 测试覆盖 64 条转移边、恢复/对账、17 类非法记录与 kill -9 持久性，gateway 测试覆盖重试/死信/幂等/损坏 payload；`make check` 与三包 `-race` 通过；未接入 `app` 与实际发送路径（切换留 M5-08/M5-10/M5-12），开关仍默认 `false`；死信按冻结转移表经 `sending → unknown → dead`；下一步 M5-08）；M5-08（Cron Internal Origin）已完成（2026-12-02；`internal/gateway/internal_origin.go` 新增 `InternalOriginRouter`，cron 结果以 `cron` internal origin（system principal、空 scope、job 级 `cron:<jobID>` binding）构造 outbound `job_event` 并写入持久 outbox，默认幂等键 `cron:<jobID>:<runID>:delivery`；`internal/app/outbox.go` 新增 `startOutbox`/`stopOutbox` 与包装 legacy `Delivery` 的 `deliveryOutboxSender`，`gatewayRunner` 暴露 `SenderForChannel`；`internal/app/cron_control_plane.go` 新增 `cronInternalDeliverer` 与 `recoverCronDeliveries`（24h/500 条），`internal/store/sqlite/cron.go` 新增 `RecoverableCronRuns`，`serve.go` 仅在控制面开启时接入 outbox、恢复与 internal deliverer，关闭时旧路径不变；`make check` 通过；M5-09（Subagent Internal Origin）已完成（2026-12-02；`internal/gateway/subagent_origin.go` 新增 `SubagentOriginRouter`：批次完成通知以 `subagent` internal origin（system principal、空 scope、父会话 key 的路由级 binding）构造 internal `subagent_event` 进入持久 inbox，稳定幂等键 `subagent:<batchID>:notice`，优先级 bulk；`DeliverNotice` 驱动 `received→…→running` 后调用可注入 sink，成功关闭为 `completed`，sink 失败置 `unknown`（`sink_error`）供下轮重试；`EnqueueResult` 为可选外部投递解析 binding 后写 outbox（`subagent:<batchID>:delivery`）；`internal/subagent/notice.go` 抽取 `BatchNotice`/`NoticeDeliverer`/`StoreNoticeDeliverer`/`NoticeMessages`，`Manager` 默认仍直接写 SQLite；`internal/app/subagent_control_plane.go` 仅在 `gateway.control_plane.enabled` 时装配，经 `ActiveSessionKey` 判定有 binding 的会话走 gateway inbox、无 binding（standalone chat）回退直接写入，并在启动时先执行 inbox recovery；测试覆盖身份/绑定/幂等重放/sink 失败转 unknown/崩溃遗留 unknown/文本清洗与 64 KiB 截断/外部投递 outbox、manager 注入 deliverer、app 有 binding 与无 binding 两条路径及重启去重；`make check` 通过；限制：子 Agent 外部投递目标尚无配置入口，控制面通知上限 64 KiB，崩溃遗留 unknown 行的统一和解留待 M5-10）；M5-10（恢复、幂等与事件游标）已完成（2026-12-02；`internal/gateway/recovery.go` 新增 `RecoveryCoordinator`/`RetentionPolicy`：`Startup` 在 Channel 与 worker 启动前依次做 inbox/outbox 崩溃重分类、过期租约回收、unknown 和解与保留期裁剪（失败语义明确），`Reap`/`Prune` 供运行期每分钟/每 6h 调用；inbox unknown 仅在能证明副作用已完成时关闭（app 侧 `subagentNoticeReconciler` 依据 `subagent_jobs.delivered_at` 以 `reconciled_delivered` 关闭且不重跑 sink），outbox unknown 仅 `KindMessage` 以确定性 `replay_<id>` 幂等键自动重放一次、非消息/损坏/replay 行保持人工；`internal/gateway/event_cursor.go` 新增 `evt_<seq>` 有界游标（limit 1–1000、fresh reader 从最老保留事件开始、裁剪/超前/空投影返回 `Reset` 与可续传游标，仅读 `gateway_events` 观测投影）；`internal/app/gateway_recovery.go` 仅在控制面开关开启时于 `serve` 启动前执行 30s 有界恢复并在关闭时先停止；store/gateway/app 三层测试覆盖启动顺序/中止/裁剪失败/和解矩阵/重放去重/跨数据库重启续传/生命周期；`make check` 与四包 `-race` 通过；偏差：Runtime 为取得 Store 先打开，但恢复在无在途 turn 的窗口内完成；事件游标暂未挂 Local API SSE，留 M5-11；`startOutbox`/`newSubagentNoticeDeliverer` 的 `Recover` 保留为幂等安全网）；M5-11（可观测性、安全与限流）已完成（2026-12-02；`internal/gateway/ratelimit.go` 新增 per-principal/channel 入站限流（60/120 每分钟、突发 1/4、key 上限 10,000），`CommandService` 仅对消息/技能消耗配额并返回结构化 `GATEWAY_RATE_LIMITED` + `RetryAfter`，命令/审批旁路；`CommandAuditSink` 记录 `gateway.command.rejected` 且不含正文；`GatewayInboxStats`/`GatewayOutboxStats` 暴露全状态计数、深度与最老等待；`/healthz` 在控制面开启时新增 inbox/outbox 积压与 worker/恢复检查、已启用渠道与限流计数（阈值 8,000/5m，关闭开关行为不变）；附件引用拒绝绝对路径/`~`/盘符/`..` 并经 PathGuard 解析；Channel receipt 校验与错误摘要脱敏；outbox 观测事件按 §26.14 对齐 `gateway.delivery.*`（failed/dead/unknown 分开）；`m5_security_test.go` 覆盖伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、outbox 泄漏、恶意 Channel 七类语料；`make check` 与四包 `-race` 通过；偏差：限流/容量/健康阈值硬编码、重试率仅以 `retry_wait` 计数呈现、限流尚未接 Telegram/Webhook 控制面、事件游标未挂 SSE、审批 `gateway.approval.*` 的 `gateway_events` 投影，均留 M5-12；下一步 M5-12）；M5-12（集成、迁移与 v1.1 门禁）已完成（2026-12-03；`internal/app/gateway_channels.go` 抽取共享 external channel spec，`internal/app/gateway_control_plane.go` 装配外部渠道/inbox worker/outbox 入队/审批投影/渠道健康，`serve.go` 按 recovery→local plane→channels→outbox→cron 顺序接线且关闭开关保持 legacy 路径，`local_control_plane.go` 改用 context 传递已验证 principal，`gateway.control_plane.enabled` 默认改为 `true`；`m5_12_test.go` 覆盖 Telegram fake/Webhook/审批投影/健康聚合/回滚备份/未授权零状态/重复 stop，`make check`、`go test -race ./...`、15s soak（60 turns/0 失败/WAL 0）、kill -9 持久性与安全语料通过；文档新增 v1.1 发布说明/检查清单并更新 gateways/configuration/automation/limitations/CHANGELOG/README；边界（2026-12-03 用户确认）：CLI/attach/Local API 保留 v1.0 同步请求/响应，不写 `gateway_inbox`/`gateway_outbox`；design.md §26.18.9 已记录理由与影响，§26.15 第 2 条按“外部渠道与 internal origin”限定。剩余仅为发布日人工门禁）；M6-00（v1.2 多入口与本地连续性设计冻结）已完成（2026-12-03；design.md §27 定稿 ACP v1 瘦客户端、Web chat shell、本地 gateway 事件游标、session actor LRU 128/45m、零迁移与 Windows 配置 smoke 修复；PLAN 新增 M6-00..M6-06、里程碑、依赖与 v1.2 门禁；无代码/运行时/schema 变化；下一步 M6-01）；M6-01（Session actor LRU 与健康计数）已完成（2026-12-03；`server.session_cache_size` 128/1–10000 与 `server.session_idle_timeout_seconds` 2700/60–86400；`lastUsed` LRU 与审批 touch、1 分钟 idle reaper、容量检查排除当前获取 key、只淘汰 idle+无排队+无订阅+无待审批+无未完成子 Agent 的 actor、软上限保留超额；`/healthz` runtime 输出 `sessions N/L; evictions; over_cap` 仅计数；容量/重开历史/idle/订阅/软上限/运行中排队/审批/并发测试通过；`make check` 通过；零迁移；下一步 M6-02）；M6-02（ACP v1 瘦客户端）已完成（2026-12-03；新增 `internal/acp` 按行 JSON-RPC 2.0 stdio 桥（1 MiB 帧/64 KiB prompt、严格 v1 initialize、`session/new` workspace 符号链接相等与 `acp_<hex>`↔`acp:local:<hex>`、idle-only 单 in-flight prompt、订阅 SSE 先于 `/commands` 且 message/skill 不重复提交、事件/stopReason/审批 once-session-deny/取消/错误脱敏映射）；`/local/health` 新增 `workspace` 加法字段与 `Options.Workspace`；`cmd/shelton acp` 以 `--socket/--server/--token(-file)` 覆盖薄客户端连接，不打开 SQLite/不取 profile 锁/不自动启动 serve；fake Local API 契约/安全测试与真实 `serve`+`acp` stdio e2e 通过，`go test -race ./internal/acp/ ./cmd/shelton/` 通过；design §27.3.1/§27.3.4 更新，新增 docs/acp.md；`make check` 通过；限制：无 loadSession/ACP MCP/client fs/terminal，仅文本；下一步 M6-03）；M6-03（Web chat shell）已完成（2026-12-03；Dashboard `web/` 新增 Chat 面板：token 仅 `sessionStorage`，`/local/health` 探测 control_plane/workspace，默认 key `web:local:default` 并校验切换，加载 `/local/sessions/{key}` 与 `/messages?limit=100`，`fetch`+Authorization 读 SSE 并在重连/`turn.finished` 后重拉历史；控制面开启发送走 `/commands` 且 `message`/`skill` 不重复 POST `/messages`（单 turn），关闭时纯文本降级 `/messages`、斜杠命令客户端拒绝；渲染流式文本/thinking/工具/审批 once-session-deny/压缩/错误/Stop/New，全部 `textContent`/`pre`，无 `innerHTML`/第三方脚本/cookie/localStorage/URL token；`TestChatShellUsesSafeRenderingAndLocalEndpoints`、`TestWebChatFlowFeatureAndDegradedPaths` 与 opt-in `TestWebChatBrowserSmoke`（真实 serve+fake provider+headless Chrome，控制面/降级/审批/取消/新会话/无重复提交，本机 PASS）通过；新增 `docs/web-chat.md`；`make check`、`go test -race ./...` 与标记检查通过；限制：纯文本/100 条历史/单 key/需回环 TCP/不写 gateway inbox-outbox；下一步 M6-04）；M6-04（本地 gateway 事件游标）已完成（2026-12-03；Local API 新增 `GET /local/gateway/events`：bearer、session 必填并 `session.ValidateKey`、cursor `evt_<seq>`、limit 1–1000 默认 100；仅控制面开启时装配 `gateway.EventCursor`，关闭 404；响应 events/cursor/has_more/reset/oldest_seq/latest_seq，投影仅 seq/event_id/type/channel/session_key/summary/created_at；`localapi.Client.GatewayEvents` 与 app adapter；测试覆盖分页/过滤/裁剪 Reset/超前 cursor/空投影/非法 cursor/认证/关闭/脱敏；真实 serve 手工验证 200/401/400/404；`make check` 与 `-race` 通过；下一步 M6-05）；M6-05（Windows 配置 smoke 修复）已完成（2026-12-03；`config.example.yaml`、文档示例与测试夹具中 `${SHELTON_HOME}` 路径改 YAML 单引号，避免 Windows `C:\Users\...` 在双引号标量触发 `\U` 非法转义；新增 Windows 风格 home 加载真实样例的 `TestExampleConfigLoadsWithWindowsStyleHome`；`.github/workflows/ci.yml` 恢复 `Release smoke (windows-latest)` 为必过项；`go test ./internal/config`、Linux `TestReleaseSmoke`、`make check` 与 Markdown 检查通过；Windows runner 实际通过需下一次 CI 确认）；M6-06（v1.2 集成与门禁）已完成（2026-12-03；新增 `cmd/shelton/m6_demo_test.go`（`TestM6GateDemo` 以真实 `serve` + fake provider 覆盖 ACP 多轮/工具审批/取消/安全拒绝、Web chat `/commands`+SSE 单次提交、gateway 事件游标原始投影、LRU 驱逐与历史重开）、`TestM6VersionInterop`、`scripts/m6-gate.sh` 与 `make m6-gate`；零迁移验证 schema 仍 v5、`doctor`/`backup`/`restore` 与 v1.1 二进制互开；修复 ACP fake SSE 单通道竞争与 demo 的 idle 等待；`make check`、未缓存 `go test -race -count=1 ./...`、`make m6-gate`（demo 1.27s/互开 1.06s）、15s soak（60 turns/0 失败/WAL 0）、安全语料与 Markdown 检查通过；无 P0；v1.2.0 tag/GitHub Release 已发布（Windows 归档因 SQLite URI 启动缺陷由 v1.2.1 修复并重新发布，发布 workflow 现以 windows-latest 冒烟为 publish/docker 前置门禁）；真实平台与 72h soak 仍留发布日）；M7-00（v1.3 可靠运营设计冻结）已完成（2026-12-03；design.md §28 定稿预算硬保护（token 按 turn、成本按 conversation、80% 警告与 `budget_exceeded`）、会话 list/show/delete（离线、`--yes`/`--dry-run`、conversation 级联）、`/local/metrics` 手写 Prometheus 文本与低基数指标、gateway 限流/容量/保留可配置且默认不变、P1 保留治理/attach 命令对齐、legacy 删除仅评估，ACP `session/load` 后经用户确认提前实现；PLAN 新增 M7-00..M7-06；零迁移与 v1.2 互开；无代码/运行时/schema 变化）；M7-07（ACP `session/load` 与有界历史重放）已完成（2026-12-04；`internal/acp/load.go` 将 `acp_<32 hex>` 映射为 `acp:local:<hex>`，校验 workspace/mcpServers 后以只读 `GET /local/sessions/{key}/exists` 探测持久绑定，未知 id 返回 `-32602` 且不创建会话，旧 serve 404→`-32001`；`GET .../messages?limit=100&max_text_bytes=4096` 重放最近 100 条 user/assistant 展示消息（每条 ≤4 KiB，工具/审批不重放）后返回 `{}`，同一进程重复 load 不二次重放；`initialize` 广告 `loadSession: true`；Local API 新增只读 exists 端点与 `max_text_bytes` 展示截断（不改存储），并修复响应截断别名修改存储消息的问题；`internal/acp`/`localapi`/`app` 测试与 `-race` 通过；零迁移；下一步 M7-01）；M7-08（per-session workspace）已完成（2026-12-05；一个 `serve` 服务多个 ACP session，每个 session 绑定自己的 cwd：`agent.workspace_roots` 白名单（默认仅 `agent.workspace`，允许子目录，解析符号链接与已存在目录校验）、`conversations.metadata["workspace"]` 零迁移持久化、`Runtime.OpenSession` + `POST /local/sessions/{key}/open`、`/new` 沿用 key 当前 workspace、已绑定不同 workspace 返回 conflict、失效保存值 fail closed；每 workspace 独立执行环境/checkpoint/进程管理器/冻结工具集，默认栈共享、非默认栈引用计数并在 LRU 驱逐时关闭，MCP 保持进程级；ACP `session/new` 使用 editor cwd、`session/load` 要求 cwd 等于保存 workspace，旧 serve 单 workspace 降级明确报错；`design.md` §29 定稿并同步 §27；`make check`（含全量 `-race`）通过；限制：subagent/cron/standalone chat 仍用默认 workspace，不支持 session 内切换与每 session MCP；下一步 M7-01）。M7-06（v1.3 集成与门禁）已完成（2026-12-06；新增 `cmd/shelton/m7_demo_test.go`：`TestM7GateDemo` 以真实 `serve` + fake provider + 回环 TCP 覆盖匿名/错误 token 401 与正确 token 的 `/local/metrics` 格式、80% `budget.warning`、预算越界 `budget.exceeded` 与工具未执行、子 Agent/cron 共享预算计数、cron run 成功、SIGTERM 退出 0、serve 停止后 `session list/search`/`delete --dry-run` 零写入/实际级联计数/FTS 归零/`session.deleted` 审计与 `doctor` schema 5；`TestM7VersionInterop` 以 v1.2.2 二进制打开 v1.3 profile 验证 `doctor`/`session search`/`backup`，v1.3 `restore` 后数据仍可检索；新增 `scripts/m7-gate.sh` 与 `make m7-gate`；验证 `make check`、未缓存 `go test -race -count=1 ./...`、`make m7-gate`（demo 2.46s/互开 1.42s）、15s soak（60 turns/0 失败/WAL 0）、安全语料、`make m6-gate`（demo 1.51s/互开 1.28s）与 Markdown（64 个文件）全部通过，无 P0；文档新增 v1.3 发布说明/检查清单并同步 CHANGELOG/README/ARCH/docs/PLAN/CLAUDE；零迁移，schema 仍 v5；v1.3.0 已发布（tag `v1.3.0` → `da46091`，Release run `47622668098` 四个 job success，GitHub Release 7 资产与 GHCR 镜像就绪；本机 `make release`/`sha256sum -c`/`release-smoke`/`deploy-smoke`/`upgrade-smoke` 通过）；剩余真实平台与 72h soak 等发布后人工验收）

- 当前规划：v1.11.3「Dashboard 单页导航」已发布（2026-12-12；tag `v1.11.3` → `ddac72e`，Release run `48955661843`；v1.11.2 已发布）；v1.10「可观测性与自动化收尾」M14 P0+P1 已发布（2026-12-08；tag `v1.10.0` → `a700538`，Release run `47999265774`；design.md §36；队列面板、预算树、附件扫描、延迟指标、长稳门禁、持久授权与 profile 导出/擦除；待发布）；v1.9.0 已发布（tag `v1.9.0` → `c91ca1c`，Release run `47950928486`）；v1.8.0 已发布（tag `v1.8.0` → `bd3266d`，Release run `47860423606`）。
- 当前状态：v1.11.3「Dashboard 单页导航」已发布（2026-12-12；tag `v1.11.3` → `ddac72e`，Release run `48955661843`；GitHub Release 7 资产与 GHCR `v1.11.3`/`latest`）；v1.11.2 已发布（tag `v1.11.2` → `6664b26`，Release run `48948119720`）；v1.11.0 已发布（tag `v1.11.0` → `2715bf7`，Release run `48196864483`）；GitHub Release 7 资产与 GHCR `v1.11.0`/`latest`；P0+P1/P2：ACP 就绪、命令发现、`/session`/`/budget`、附件路由、`shelton status`、`/doctor`/`/logs`/`/find`/`/sessions`、completion 与 `paseo setup`；零迁移 schema v6）。

---

## 0. 使用说明

### 0.1 这份文件是什么

本文件是 Shelton 的**唯一执行清单**。`design.md` 负责“为什么这样设计”，本文件负责“按什么顺序做、做到什么程度算完成”。

执行时遵守：

1. **只做当前阶段**：M0 门禁未通过前，不实现 M1+ 功能。
2. **任务可追踪**：开始任务时把 `[ ]` 改为 `[~]`，完成改为 `[x]`；阻塞改为 `[!]` 并记录原因。
3. **验收先于进度**：任务完成必须满足“验收”条目，不能只以“代码能编译”为准。
4. **设计变更先改文档**：任何偏离 `design.md` 的实现决策，先更新 `design.md` 并在本文件记录，再写代码。
5. **一个任务一个可验证增量**：优先垂直切片（端到端可演示），避免先堆大量孤立基础设施。
6. **测试与实现同交**：涉及 prompt 稳定性、消息合法性、安全、存储迁移的改动必须先写测试。
7. **不做范围外功能**：新增平台、工具、provider、外部依赖、数据库表，必须先在 `PLAN.md` 增加任务并说明理由。

### 0.2 状态图例

| 标记 | 含义 |
|---|---|
| `[ ]` | 未开始 |
| `[~]` | 进行中 |
| `[x]` | 已完成（验收通过） |
| `[!]` | 阻塞（写明原因与下一步） |
| `[-]` | 明确不做/已取消（写明原因） |

### 0.3 任务完成定义（Task DoD）

每个任务完成时至少满足：

- 代码通过 `gofmt`、`go vet`、相关单元测试；涉及并发的包通过 `-race`。
- 新增行为有测试；修复 bug 有回归测试。
- 不引入未批准的依赖、cgo、外部服务。
- 日志无密钥；新增文件权限正确。
- 相关文档/示例/配置注释已更新。
- `PLAN.md` 勾选完成并写一行备注（若与原计划不同）。
- 没有把设计中的 P1/P2 功能顺带实现（除非任务明确要求）。

### 0.4 阶段门禁（Phase Gate）

阶段门禁不是“全部任务做完”，而是“该阶段的可演示能力 + 质量底线”：

- 所有任务 `[x]` 或有明确说明的 `[-]`。
- 阶段验收 demo 可重复执行。
- `make check` 通过（fmt/vet/test/race/build）。
- 无已知 P0 级缺陷；P1 缺陷记录在案。
- 文档与配置样例可用。
- 安全相关测试（审批、路径、密钥、gateway 授权）通过。
- 更新本文件“进度日志”。

---

## 1. 不可变约束（实现时必须遵守）

这些约束来自 `design.md`，除非用户明确同意，不得在实现中改变：

| # | 约束 | 验证方式 |
|---|---|---|
| 1 | 单二进制、`CGO_ENABLED=0`、无 Python/Node 运行时依赖 | CI 构建矩阵 |
| 2 | 每个 profile 一个运行时进程；CLI 通过本地 IPC 附着 | profile 锁测试、并发启动测试 |
| 3 | 同一会话同一时刻只有一个运行中 turn | SessionActor 并发测试 |
| 4 | 系统 prompt 无显式操作时字节级稳定 | prompt golden test |
| 5 | 记忆/技能索引在会话中冻结 | snapshot 测试 |
| 6 | 消息角色交替合法；tool_call/tool_result 成对且顺序正确 | 消息 invariant 测试 |
| 7 | 消息持续落盘；压缩创建新 segment，不删除历史 | store/压缩集成测试 |
| 8 | gateway 默认拒绝未知用户；硬黑名单不可绕过 | 授权/审批安全测试 |
| 9 | 记忆有字符上限、原子写入、注入扫描 | memory 测试 |
| 10 | 技能路径不能逃逸技能目录 | 路径穿越测试 |
| 11 | 工具大输出落 artifacts；密钥脱敏 | 工具结果测试 |
| 12 | 不使用 Go `plugin`、不引入 Redis/Postgres/消息队列/向量库作为 v1 依赖 | 依赖审查 |
| 13 | 所有 SQL 参数化；单写者；迁移可回滚/可备份 | store 测试 + 代码审查 |
| 14 | 所有外部内容视为不可信数据；不直接拼入 system prompt | prompt/security 审查 |

---

## 2. 交付策略

### 2.1 Walking Skeleton（M0 必须交付）

M0 的目标不是“搭完所有框架”，而是打通最小垂直切片：

```text
CLI 输入 → config → provider（OpenAI-compatible）→ Agent 循环
        → SQLite 持久化 → 输出 → 重启后 resume
```

这条链路打通后，后续能力都在这条骨架上增量扩展。

### 2.2 MVP 切割线

**M2 结束 = MVP**，应具备：

- CLI/TUI + 常驻 `serve` + 本地 API。
- 真实模型对话、流式输出、工具调用、危险命令审批。
- 终端/文件/网页/记忆/技能/会话检索。
- 上下文压缩与长对话。
- Telegram 或等价消息平台。
- cron 定时任务。
- 子 Agent 委派。
- MCP 工具。
- 7×24 常驻、审计、用量统计、崩溃恢复。

M3/M4 属于 v1.0 强化与发布，不阻塞 MVP 演示；M5 属于 v1.0 之后的 v1.1 Gateway Foundation，不阻塞 v1.0，也不改变 `PLAN.md` 当前任务的优先级。

### 2.3 并行工作流

在 M0 门禁通过后，可按以下流并行（单人时按优先级串行）：

| 工作流 | 内容 | 主要阶段 |
|---|---|---|
| A. Agent/Prompt | PromptBuilder、压缩、记忆、技能 | M1 |
| B. Tool/Security | Registry、终端/文件、审批、路径安全 | M1 |
| C. Provider | OpenAI Chat 流式、Anthropic、Responses、fallback | M0/M1/M3 |
| D. Runtime/Gateway | serve、本地 API、Telegram、Webhook | M2 |
| E. Automation | cron、子 Agent、MCP | M2 |
| F. Hardening | Docker/SSH、Dashboard、Hub、Curator | M3 |
| G. Release | 跨平台、安装、文档、性能、发布 | M4 |
| H. Gateway Foundation | Gateway Core、Local Channel、持久 Inbox/Outbox | M5（v1.1） |

### 2.4 技术基线（M0 锁定）

| 项 | 默认选择 | 变更条件 |
|---|---|---|
| Go | 1.25+ | 用户指定或 CI 不支持 |
| SQLite | `modernc.org/sqlite`（纯 Go，FTS5） | 需要 C 扩展时重新评估 |
| CLI | `spf13/cobra` | 无 |
| 配置 | `gopkg.in/yaml.v3` | 无 |
| 日志 | `log/slog` | 无 |
| TUI | M0 纯 REPL；M2 起 Bubble Tea | 用户偏好 |
| 首个 provider | OpenAI-compatible（`openai_chat`） | 无 |
| 首个消息平台 | Telegram（design 默认） | 网络/使用场景不适合时改用 Webhook/飞书 |
| 目标平台 | Linux amd64/arm64、macOS；Windows 尽力/WSL | 用户指定 |

---

## 3. 里程碑总览

| 里程碑 | 对应设计阶段 | 任务估算 | 核心产出 | 门禁 |
|---|---|---|---|---|
| M0 | Phase 0 | 约 12 人日 | 可对话、可持久化、可恢复的最小闭环 | 重启后 resume；race 通过 |
| M1 | Phase 1 | 约 22 人日 | 可用 Agent：工具、审批、记忆、技能、压缩 | 完成真实多步任务；安全测试通过 |
| M2 | Phase 2 | 约 20 人日 | 常驻运行时 + Telegram + cron + 子 Agent + MCP | 7×24 常驻；MVP demo |
| M3 | Phase 3 | 约 16 人日 | Docker/SSH、更多 provider、Dashboard、Hub | 不可信任务可隔离；成本可观测 |
| M4 | Phase 4 | 约 8 人日 | 跨平台、安装、文档、稳定性、v1.0 | 干净机器 5 分钟跑通 |
| M5（v1.1，v1.0 后） | §26 Gateway-centric | 约 22 人日 | Gateway 控制面、Local Channel、持久 Inbox/Outbox | 所有入口/出口经 Gateway；崩溃不丢入站与最终回复 |
| M6（v1.2，v1.1 后） | §27 多入口/本地连续性 | 约 10.5 人日 | ACP v1、Web chat、事件游标、session LRU | 多入口可用；零迁移 |
| M7（v1.3，v1.2 后） | §28 可靠运营 | 约 14 人日（P0 约 10.5） | 预算硬保护、会话生命周期、Prometheus 指标、可配置限制 | 预算可停止；会话可清理；状态可采集 |
| M8（v1.4，v1.3 后） | §30 会话连续性与统一入口 | 约 9 人日（P0 约 5.5） | 只读在线检索、命令面对齐、在线删除、事件 SSE、自动标题 | 所有入口语义一致；零迁移 |
| M9（v1.5，v1.4 后） | §31 联网与互操作 | 约 11 人日（P0 约 8） | 安全 Web 读取/检索、SSRF 底线、MCP Streamable HTTP | Agent 可受控联网；远程 MCP 可用；零迁移 |
| M10（v1.6，v1.5 后） | §32 模型与上下文韧性 | 约 9.5 人日（P0 约 7） | 模型目录/元数据覆盖、Provider 超时/重试、模型诊断、上下文可见性 | 模型窗口准确；流式可恢复；诊断不误报；零迁移 |
| **v1.0 合计（M0–M4）** | | **约 78 人日** | | |
| **v1.1 追加（M5）** | | **约 22 人日** | | |
| **v1.2 追加（M6）** | | **约 10.5 人日** | | |
| **v1.3 追加（M7）** | | **约 14 人日（P0 约 10.5）** | | |
| **v1.4 追加（M8）** | | **约 9 人日（P0 约 5.5）** | | |
| **v1.5 追加（M9）** | | **约 11 人日（P0 约 8）** | | |
| **v1.6 追加（M10）** | | **约 9.5 人日（P0 约 7）** | | |
| **总计（至 v1.6）** | | **约 154 人日** | | |

> 上述为按任务自下而上的估算；单人按 5 天/周计，v1.0 约 15–17 周（含 20% 缓冲约 18–20 周），v1.1 再增加约 5–6 周。`design.md` 的 10–14 周是理想估算；若必须压缩到 10–14 周，优先并行投入或裁剪 M3-05 Dashboard、M3-06 Hub、M3-07 Curator，而不是压缩测试与安全任务。
>
> M5/M6/M7/M8/M9/M10 均不属于前一版本的发布门禁，只有对应版本（v1.0/v1.1/v1.2/v1.3/v1.4/v1.5）发布后才启动实现。M5 见 `design.md` §26，M6 见 §27，M7 见 §28，M8 见 §30，M9 见 §31，M10 见 §32（M10-00 产出）；任务依赖与版本门禁见第 4 节对应章节。M7-10 与 M7-01..M7-06 已完成，v1.3.0 已发布；v1.4 的 M8-00..M8-06 已完成，v1.4.0 已发布；v1.5 的 M9-00..M9-05 已完成，v1.5.0 已发布（tag `d05cc52`，Release run `47724063981`）；v1.6.0 的 M10-00..M10-06 已发布（tag `v1.6.0`，Release run `47823294043`）。

---

## 4. 工作分解

### M0：骨架与最小闭环（Phase 0）

**目标**：`shelton chat --standalone` 能与 OpenAI-compatible 模型连续对话，消息落 SQLite，重启后可恢复；`make check` 通过。

#### M0-01 仓库骨架与工程基线

- [x] 状态：done（2026-11-25）
- 依赖：无
- 设计依据：design.md §2.4、§20
- 内容：
  - 初始化 `go.mod`，module path 已确认为 `shelton`。
  - 创建 `cmd/shelton`、`internal/{app,config,model,store,provider,agent,prompt,observability}` 目录及包声明。
  - 添加 `Makefile`：`fmt`、`fmt-check`、`vet`、`test`、`test-race`、`lint`、`build`、`check`、`run`、`clean`。
  - `.gitignore`（`bin/`、`dist/`、`.env`、`*.db`、`artifacts/` 等）、`.editorconfig`。
  - 最小 `main.go` 仅打印版本并退出；`README.md` 骨架。
  - D2 已确认：暂不添加 LICENSE 文件。
- 产出：可编译的工程骨架；`make build` 生成 `bin/shelton`。
- 验收：`go build ./...`、`make check` 通过；`./bin/shelton` 输出版本；目录与 PLAN 的 M0-01 范围一致。
- 完成备注：Go 1.27.2 下验证通过（`fmt-check`/`vet`/`test-race`/`CGO_ENABLED=0 build`）；当前二进制只打印版本，CLI 在 M0-10 接入。
- 预估：0.5d

#### M0-02 CI 基线

- [x] 状态：done（2026-11-25）
- 依赖：M0-01
- 设计依据：design.md §22.3
- 内容：
  - 新增 `.github/workflows/ci.yml`：Linux/amd64 执行 fmt-check、vet、test、test-race、CGO_ENABLED=0 build、版本 smoke test。
  - `cross-build` 矩阵：Linux amd64/arm64、macOS amd64/arm64、Windows amd64。
  - `make check` 扩展为 `fmt-check + vet + test + test-race + build`，与 CI 本地等价。
  - 可选 staticcheck/govulncheck 暂未加入阻塞门禁；`make lint` 在工具缺失时跳过。后续 M4 再评估加入。
- 产出：CI workflow + 本地等价检查 + README CI 说明。
- 验收：workflow YAML 可解析；本地 `make check` 通过；交叉编译矩阵本地模拟通过。GitHub Actions 的远程首次运行待仓库推送后确认（当前无 remote）。
- 完成备注：本机 Go 1.27.2 下 `make check` 通过；本地模拟 5 个 GOOS/GOARCH 目标均构建通过。未执行 `staticcheck`/`govulncheck`。
- 预估：0.5d

#### M0-03 配置、Home 与 Profile

- [x] 状态：done（2026-11-25）
- 依赖：M0-01
- 设计依据：design.md §18
- 内容：
  - `internal/config` 类型：server/model/providers/auxiliary/agent/context/memory/skills/terminal/approvals/gateway/cron/delegation/mcp/security/logging。
  - 默认值、严格 YAML（未知字段报错）、`config_version` 校验、`${VAR}` 插值。
  - `.env` 解析与权限警告；优先级 flags > 进程环境 > `.env` > YAML > 默认值；命名 profile 的 `.env` 覆盖 base `.env`。
  - `SHELTON_HOME`、`--home`、`--profile`、`--config`；profile 名称校验与 `profiles/<name>/` 隔离。
  - 路径 helpers：`Home()`、`ConfigFile()`、`EnvFile()`、`StateDB()`、`MemoriesDir()`、`SkillsDir()`、`RunDir()`、`SocketFile()` 等；`EnsureDirs()`。
  - 语义校验与警告：阈值、并发、日志级别、gateway 凭据、终端后端、MCP 等。
  - `shelton config check` 子命令（临时 stdlib flag 实现；M0-10 接入完整 CLI）。
  - `config.example.yaml`、`.env.example`。
- 产出：`internal/config` + 测试 + 配置样例 + config check。
- 验收：缺失/未知字段/非法值有清晰错误；profile 隔离路径正确；`.env` 权限过宽有警告；样例配置通过校验；密钥不出现在错误/警告/日志中。
- 完成备注：`go test -race ./...` 与 `make check` 通过；`config check --config config.example.yaml` 通过且无警告；缺失配置时使用默认值并输出警告。插值在 YAML 解析前进行，环境变量值包含 YAML 特殊字符时应在引用处加引号。
- 预估：1.5d

#### M0-04 日志、脱敏与 panic 边界

- [x] 状态：done（2026-11-25）
- 依赖：M0-01
- 设计依据：design.md §17.8、§19.1
- 内容：
  - `observability.NewLogger`：slog text/json、debug/info/warn/error 过滤、stderr 或文件输出；文件 0600、目录 0700。
  - 脱敏：`RedactString` 覆盖 API key、Bearer/Authorization、password/token/secret、私钥块、URL 凭据、常见 token 格式；`RedactingHandler` 对 message、attrs、group、error、`LogValuer`/`Stringer` 做过滤，并按敏感字段名整体脱敏。
  - 字段 helpers：`Component`、`SessionID`、`TurnID`、`ToolCallID`、`ToolName`、`Err`。
  - panic 边界：`Recover(value, logger, component)` 将 `recover()` 值转为 `*PanicError` 并记录 redacted stack；`Protect` 提供封装。
- 产出：`internal/observability` 基础包 + 测试。
- 验收：日志中不出现测试密钥；panic 不导致进程退出（边界测试）；JSON 日志脱敏后仍合法；文件权限正确。
- 完成备注：`go test -race ./...`、`make check` 通过；覆盖 text/json、With/WithGroup、error/LogValuer/Stringer、文件日志、panic 恢复与脱敏。日志轮转/审计文件写入留到后续。
- 预估：0.5d

#### M0-05 领域模型与消息不变量

- [x] 状态：done（2026-11-25）
- 依赖：M0-01
- 设计依据：design.md §5.2、§9、§19
- 内容：
  - `Message`、`ContentPart`（text/image/file）、`ToolCall`、`ToolResult`、`Reasoning`、`Usage`、`Event`、`Session`、`Conversation`。
  - `Message.Validate`：角色、内容、tool 字段、tool call 唯一性、JSON 参数、extras、token count。
  - `ValidateSequence`：system 位置、user/assistant 交替、tool call/result 顺序与名称匹配；允许历史以 user 或完整 tool block 结尾。
  - `Repair`：丢弃非法/孤儿消息，合并连续同角色消息，修正 tool 名称，按调用顺序重排/补齐/去重 tool 结果；报告 `RepairIssue`。
  - `MarshalStable`、`CanonicalJSON`、`ToolCall.CanonicalizeArguments`；依赖 encoding/json 的字段顺序与 map key 排序。
  - 类型化错误 `model.Error` + 错误码（provider/tool/store/security/…）；`CodeOf`/`IsCode`/`IsRetryable`。
- 产出：`internal/model` + 表驱动测试 + 随机修复性质测试。
- 验收：非法序列被拒绝或可修复；序列化结果可复现；修复输出可再次通过 `ValidateSequence` 且幂等。
- 完成备注：`go test -race ./...`、`make check` 通过；`Repair` 对 2000 组随机序列生成有效且幂等的结果。
- 预估：1d

#### M0-06 SQLite 存储与迁移

- [x] 状态：done（2026-11-28）
- 依赖：M0-03、M0-05
- 设计依据：design.md §9
- 内容：
  - `modernc.org/sqlite` 打开：WAL、foreign_keys、busy_timeout、synchronous。
  - schema v1：`conversations`、`sessions`、`session_bindings`、`messages`、`messages_fts`、`state_meta`、`schema_version`。
  - FTS5 触发器；CJK trigram 表可先建表并留回填逻辑。
  - 单写者队列/mutex；事务封装；迁移前备份；迁移幂等。
  - Repositories：创建会话、追加消息、读取活跃分段、绑定 session key、恢复会话。
  - `shelton session list/show` 最小命令（可选）。
- 产出：`internal/store/sqlite` + migrations + repository + 测试。
- 验收：临时 home 中创建/恢复会话；并发读+单写无 `database is locked`；迁移重复执行安全。
- 完成备注：schema v1 + FTS5/trigram 触发器 + `VACUUM INTO` 迁移前备份 + 单写锁 + repository（会话/分段/消息/绑定/重开恢复）；`modernc.org/sqlite` 固定 v1.59.0 以保持 Go 1.25 基线（v1.60+ 要求 Go 1.26）。`go test -race`、`make check` 与 5 平台交叉编译通过。可选 `shelton session list/show` 未纳入 M0-10（该任务通过显式 session id 实现 `--resume`），延后到后续 CLI 任务。
- 预估：2d

#### M0-07 Provider 契约与 OpenAI Chat（非流式）

- [x] 状态：done（2026-11-28）
- 依赖：M0-05
- 设计依据：design.md §6
- 内容：
  - `Provider`/`Request`/`Event` 接口；模型元数据（context window、max output）。
  - `openai_chat` adapter：请求构造、工具 schema（暂不执行）、响应解析、usage 归一化、错误分类。
  - `fake` provider 用于测试；`httptest` 契约测试。
  - provider registry/router 最小实现（单 provider + 别名）。
  - 配置文件读取 `base_url/api_key_env/model`。
- 产出：`internal/provider` + `openai_chat` + fake + 测试。
- 验收：httptest 覆盖成功/429/5xx/401/超时/畸形 JSON；无密钥泄漏。
- 完成备注：`internal/provider` 提供 `Provider`/`Request`/`Event`/`Collect`、内置模型目录（context/max output/能力标记与保守兜底）、router（provider 前缀、裸模型默认 provider、别名链/环检测、配置中未实现类型的 unavailable 占位）。`openai_chat` 非流式 adapter 实现请求构造（system block 合并、文本/图片内容、工具 schema、assistant tool calls、tool results）、响应解析（文本/推理/工具参数严格 JSON 校验与规范化）、usage 归一化、401/403/404/408/429/5xx/超时/畸形 JSON 分类、`X-Client-Request-Id` 与响应大小上限；fake provider 与 config factory 完成。httptest 覆盖成功、各类 HTTP 错误、超时、畸形 JSON、超大响应、非法工具参数；错误消息显式移除 API key 并经脱敏 handler，测试断言无密钥泄漏。`make check`、`go test -race` 与 linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译通过。openai_responses/anthropic adapter 与流式留后续任务。
- 预估：1.5d

#### M0-08 最小 Prompt 组装

- [x] 状态：done（2026-11-28）
- 依赖：M0-03、M0-05、M0-07
- 设计依据：design.md §7
- 内容：
  - 固定 system prompt（身份 + 基本规则），先不接 SOUL/记忆/技能。
  - 预留分层 block 与 `cacheable` 标记；`PromptSnapshot` 结构。
  - token 估算启发式（ASCII/CJK），从模型元数据取 context window。
  - golden test：同一输入生成完全一致的 prompt。
- 产出：`internal/prompt` 最小实现 + golden 文件。
- 验收：无时间戳/随机值；连续调用字节一致。
- 完成备注：`internal/prompt` 提供固定身份/操作规则 block、预留 §7.1 全部层级常量与 `cacheable` 标记、可选工具指导 block、确定性渲染；`Snapshot` 记录 block 列表、内容哈希、工具 schema 哈希（参数规范化）、模型标识/上下文窗口/最大输出、prompt+工具 schema 估算 token 与创建时间；`Snapshot.Validate` 校验哈希与不变量。token 启发式按 design §2.4 归属放入新增的 `internal/ctxmgr`（ASCII 4 字符/token、非 ASCII 1 rune/token），prompt 用其做预检；输入预算按 context window − max output 计算。golden `testdata/system_prompt.golden` 加连续调用字节一致、时钟无关、工具哈希规范化与预算错误测试。M1-09 将在 `ctxmgr` 扩展预算阈值、usage 校准与压缩。`make check`、`go test -race` 与 4 平台交叉编译通过。依赖补充 M0-07（复用 `provider.ModelInfo`/`ToolDefinition`）。
- 预估：1d

#### M0-09 最小 Agent 循环

- [x] 状态：done（2026-11-28）
- 依赖：M0-06、M0-07、M0-08
- 设计依据：design.md §5.1、§5.5
- 内容：
  - `AgentRunner.RunTurn`：追加 user 消息 → 构建请求 → 调 provider → 落盘 assistant。
  - 迭代上限（默认 200，先不执行工具）；上下文溢出错误分类。
  - `context.Context` 取消；turn 状态机；panic 边界。
  - usage 写回 session。
  - 暂不实现流式/工具/压缩。
- 产出：`internal/agent` 最小 runner + fake provider 集成测试。
- 验收：多轮对话历史正确；取消后状态可恢复；达到上限返回总结而非挂死。
- 完成备注：`internal/agent.Runner`（别名 `AgentRunner`）通过消费者侧 `Store` 接口实现最小 turn：per-session active-turn 守卫（冲突返回 `conflict`）、加载历史并在边界 `Repair`、上次 turn 中断留下的尾随 user/tool 结果会追加固定 assistant 中断提示、构建 prompt snapshot、经 `provider.Stream`/`Collect` 调用、最终 assistant 落盘、usage 累加并写回 session、panic 边界返回 `internal`。M0 不执行工具；非合规 provider 返回 tool calls 时，以一次事务原子落盘 assistant 调用与结构化 `tool_unavailable` 结果，避免历史悬空；达到迭代上限落盘固定总结并返回 `budget_exceeded`，不挂死。Store 新增 `AppendMessages` 批量原子追加与 `AddSessionUsage`；新增 `model.CodeContextOverflow`，openai_chat 将 HTTP 400 的 context-length 错误（code/message 多种变体）分类为 `context_overflow`。测试覆盖多轮历史、取消恢复、并发 turn 冲突、panic 恢复、迭代上限总结、溢出传播与输入校验；`make check`、`go test -race` 与 linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译通过。流式、工具执行、重试/fallback、压缩与 prompt snapshot 持久化留后续任务。
- 预估：1.5d

#### M0-10 CLI `chat`（standalone）

- [x] 状态：done（2026-11-28）
- 依赖：M0-03、M0-09
- 设计依据：design.md §2.2、§21
- 内容：
  - `shelton chat`：读取 stdin，逐轮调用 Agent；`-q` 单次模式。
  - `--standalone` 当前即默认；`--resume <session>`。
  - 初始化 home/DB/config；优雅退出（Ctrl-C）。
  - 显示 session id、usage、错误。
  - 斜杠命令先只做 `/exit`、`/new`、`/help`。
- 产出：可用 CLI + 端到端测试（fake provider）。
- 验收：真实 OpenAI-compatible 端点可连续对话；重启 `--resume` 历史存在。
- 完成备注：新增 `internal/app.Chat` 作为 composition root：加载/校验 config、`EnsureDirs`、获取 profile 运行时锁（Unix `flock`；Windows 无共享独占句柄；`run/runtime.lock` 记录 PID/启动时间/版本）、打开 SQLite/迁移、用 `provider/factory` 构建 router 与 `agent.Runner`、创建或 `--resume` 会话。`cmd/shelton` 新增 `chat`：交互 stdin、`-q` 单次、`--standalone`（默认且当前唯一模式）、`--resume`、`--home/--profile/--config`；Ctrl-C 经 `signal.NotifyContext` 取消 turn 并以 130 退出；展示 session id、每轮 usage 与错误；斜杠命令 `/help`、`/new`、`/exit`（未知命令不调用模型）。测试用 httptest OpenAI-compatible fake 覆盖单次落盘/usage、`--resume` 历史、交互多会话与斜杠命令、profile 锁冲突、provider 错误、取消后 user 消息保留、缺模型/空输入/不存在会话；另有锁与 CLI 参数测试。`make check`、未缓存 `go test ./...`、`go test -race ./...`、4 平台交叉编译（含 Windows/macOS 测试包编译）通过；本地 fake OpenAI 端点手动 smoke 验证连续对话与 `--resume`。顺带修复 `provider.Collect` 在 ctx 取消与事件 channel 关闭竞争时误报 provider 错误的问题，改为优先返回 `canceled` 并加回归测试。限制：退出/`/new` 未写 session ended 标记；真实外部端点待有密钥时手动验证；流式、工具、`serve`/`attach` 属后续里程碑。
- 预估：1d

#### M0-11 M0 集成、文档与门禁

- [x] 状态：done（2026-11-28）
- 依赖：M0-01..M0-10
- 设计依据：design.md §24 Phase 0
- 内容：
  - 临时 `SHELTON_HOME` 端到端测试：对话 → 退出 → resume。
  - README：安装、配置、首次对话、开发命令。
  - `make check` 全绿；`go test -race ./...`。
  - 记录 M0 demo 步骤与已知限制。
- 产出：M0 demo + 文档。
- 验收：
  - 新目录下配置一个 OpenAI-compatible 端点，5 分钟内完成首次对话。
  - 重启后能恢复上下文。
  - 无密钥进入日志/DB 明文（除消息内容本身）。
- 完成备注：新增 `cmd/shelton/chat_integration_test.go`：在 `t.TempDir()` 创建全新 `SHELTON_HOME`/`config.yaml`/`.env`，构建真实 CLI 二进制并连接本地 OpenAI-compatible fake endpoint，完成「交互对话 → `/exit` → 新进程 `--resume -q`」；断言第二次请求包含前文、SQLite 中 4 条消息、fake 收到 `.env` 中的 key，且 key 不出现在 stdout/stderr、日志、`state.db`/WAL（`.env` 本身除外）；验证 `.env` 权限 0600。README 重写为 M0 快速开始（构建、配置、首次对话、`-q`、`--resume`）、可重复 demo（自动化测试 + 真实端点步骤）、已知限制、开发命令、实际项目结构和数据/安全说明；`config.example.yaml` 标注 M0 仅实现 `openai_chat`；CLAUDE.md 更新 M0 状态与可用命令。验证：`make check`、未缓存 `go test -count=1 ./...`、`go test -count=1 -race ./...`、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译全部通过。限制：真实外部端点保留到有密钥时手动验收（自动化使用 fake）；流式、工具、常驻 runtime 属 M1+。
- 预估：1d

**M0 门禁**：已通过（2026-11-28），可以进入 M1。

---

### M1：可用 Agent（Phase 1）

**目标**：Agent 能自主完成多步文件/命令任务；危险命令被审批/拦截；长对话可压缩；记忆与技能跨会话生效。

#### M1-01 事件总线与流式输出

- [x] 状态：done（2026-11-28）
- 依赖：M0-09
- 设计依据：design.md §5.4、§6.4
- 内容：
  - typed `Event` + 进程内 fan-out；订阅者有界缓冲；慢消费者丢非关键事件。
  - CLI 渲染 delta/tool progress/errors；非流式降级。
  - provider SSE 解析器（OpenAI Chat）；`[DONE]`、多行 data、UTF-8 分片。
  - turn usage 事件。
- 产出：`internal/agent/event` + SSE 解析 + CLI 流式显示。
- 验收：流式断线可降级；事件顺序稳定；无 goroutine 泄漏。
- 完成备注：新增 `internal/agent/event`（无 goroutine 的非阻塞 fan-out；每订阅者有界缓冲，满时丢弃 reasoning/tool.progress，关键事件驱逐最旧事件）；Runner 按 session 顺序发 `turn.started`/`model.started`/delta/reasoning/usage/`turn.finished`，provider 新增 `CollectWithHandler`。`openai_chat` 增加 SSE 解析（`[DONE]`、注释、多行 data、CRLF、未知字段/event、UTF-8 分片、单行与总响应上限）、tool-call 分片聚合与 usage 事件；非 SSE 响应走 JSON；可见输出前流失败自动重试一次非流式。CLI 每 turn 订阅事件流，delta 写 stdout、tool/error 写 stderr，最终消息不重复输出；E2E 改为真实 SSE。验证：`make check`、未缓存 `-race`、4 平台交叉编译通过；取消后事件通道关闭测试覆盖无 goroutine 泄漏。限制：流空闲超时仍由单一 120s 请求超时覆盖，design §6.4 的分层超时留待网络加固。
- 预估：2d

#### M1-02 Tool 接口、Registry 与 Toolset

- [x] 状态：done（2026-11-28）
- 依赖：M0-05
- 设计依据：design.md §12.1–§12.2
- 内容：
  - `Tool` 接口、`ToolDefinition`、JSON Schema 校验。
  - Registry：显式注册、toolset 解析、可用性过滤、schema 冻结。
  - Tool 错误结构化；参数大小限制；未知工具/无效参数回传模型。
  - 先注册一个 `echo`/`todo` 假工具用于集成测试。
- 产出：`internal/tool` 核心 + 测试。
- 验收：schema 校验失败不 panic；toolset 过滤正确；注册顺序不影响结果。
- 完成备注：新增 `internal/tool`：`Tool`/`ApprovalPolicy` 接口、`ToolDefinition`、结构化 `Error`（UNKNOWN_TOOL/INVALID_ARGUMENTS/ARGUMENTS_TOO_LARGE/TOOL_ERROR/TOOL_PANIC）、参数/输出上限、脱敏与头尾截断。Registry 在注册时校验名称/toolset/描述并冻结 schema（严格子集：对象各层 `additionalProperties=false`、数组必须 `items`、拒绝 `$ref`、校验 required/pattern/长度/数量/枚举/组合）；`Freeze` 解析 toolset/预设，每个快照只调用一次可用性检查，panic 视为不可用，按名称排序并深拷贝定义，注册顺序不影响结果；`Set.Execute` 拒绝快照外工具，工具 panic 转为结构化错误且不泄漏 panic 值。`tooltest.Echo` 覆盖注册→冻结→执行→tool history 合法性。验证：`make check`、未缓存 `go test ./...`、未缓存 `-race`、4 平台交叉编译通过。限制：大输出 artifact 化、按轮可用性缓存、memory 写过滤与 MCP 动态工具留待后续任务；`readonly` 预设暂按测试约定仅排除 terminal/process/write_file/patch/skill_manage。
- 预估：1.5d

#### M1-03 本地执行环境、terminal 与后台进程

- [x] 状态：done（2026-11-28）
- 依赖：M1-02
- 设计依据：design.md §12.4–§12.5
- 内容：
  - `Environment` 接口 + local 实现：进程组、超时、cwd、env 白名单、输出上限。
  - `terminal` 工具：命令字符串、timeout、background、cwd；结果截断/artifact 占位。
  - `process` 工具：list/poll/wait/log/kill（先内存 Registry，重启持久化后续）。
  - 取消时 kill 进程组。
- 产出：`internal/env/local`、`terminal`、`process` + 测试。
- 验收：超时/中断能杀死子进程组；后台进程可轮询；输出不会无限占内存。
- 完成备注：新增 `internal/env` 契约（`Exec`/`Start`/`Close`、`ExecSpec`、`ProcessHandle`）与 `internal/env/local`：Unix 使用 `Setpgid` + 负 PID `SIGKILL` 杀整个进程组，超时和 ctx 取消共用该路径；`WaitDelay` 防止孙进程占住管道；cwd 相对 workspace 解析并校验；env 默认白名单（空列表只传 `PWD`）；stdout/stderr 各自 16 KiB 头尾有界捕获，中间以 `truncated` 标记。新增 `terminal` 工具（command/timeout/background/cwd；默认 120s、上限 600s；后台与 timeout 互斥；超时结果标记 `IsError` 但保留 exit code/输出）与 `process` 工具（list/poll/wait/log/kill；默认等待 30s、上限 300s）。`process.Manager` 为并发安全的内存 Registry：最多 64 条、优先淘汰最早完成项、关闭后拒绝新进程且会回收启动竞态中的进程；后台输出同样有界。验证：新增包单测覆盖超时/取消/`Kill` 杀死孙进程、输出上限、env 隔离、cwd、等待超时、容量淘汰、关闭竞态与 Registry 端到端；`make check`、未缓存 test/race、4 平台交叉编译通过。限制：大输出仅 `truncated` 标记、artifact 落盘留给后续；进程结果重启恢复与 `write`/PTY 留给后续；Windows 暂不杀进程树（job object 后续）；工具尚未接入 Agent 循环；进程所有权/会话隔离与工具审批分别在 session 集成和 M1-05 接入。
- 预估：2.5d

#### M1-04 文件工具与路径安全

- [x] 状态：done（2026-11-28）
- 依赖：M1-03
- 设计依据：design.md §12、§17.5
- 内容：
  - `read_file`（行号/offset/limit/大小限制）、`write_file`（原子写）、`patch`（精确替换）、`search_files`（ripgrep 可选，Go 回退）。
  - 路径解析：clean + EvalSymlinks + workspace 根校验；拒绝敏感路径。
  - 二进制检测；大文件截断；修改前备份可选。
- 产出：`internal/tool/builtin/file` + 安全测试语料。
- 验收：`../`、符号链接逃逸、敏感文件读取均被拒绝；写入原子性测试通过。
- 完成备注：新增 `internal/security.PathGuard`：canonical root（`EvalSymlinks`）、相对/绝对路径解析、`ReadPath`/`WritePath`/`DirPath`/`StatPath` 模式、containment + 受保护路径检查；缺失路径先解析最近存在的祖先再校验，确保 `../`、绝对越界、经符号链接目录的缺失路径都返回安全错误而不是 `FILE_NOT_FOUND`；拒绝悬空/循环符号链接、非普通文件（目录/FIFO/设备）和受保护目标；默认保护 `~/.shelton`、`~/.ssh`、`$SHELTON_HOME`、`/etc`，支持 `~`、相对 workspace 与尚不存在的受保护路径。扩展 `env.Environment` 文件契约并在 local 后端实现：有界读取（默认 8 MiB）、同目录临时文件 + chmod + sync + rename 原子写（rename 前检查 ctx、失败清理临时文件）、Stat、Glob、Grep（Go 回退、跳过符号链接/受保护路径/排除目录/二进制或非 UTF-8 文件、单文件 1 MiB、结果与行文本有界）。新增 `internal/tool/builtin/file`：`read_file`（1-based 行号、offset/limit、2 MiB 上限、行长与 40k 字符输出预算、`has_more`/`next_offset`）、`write_file`（保留原权限，缺失默认 0644）、`patch`（唯一匹配或 `replace_all`，冲突 `PATCH_CONFLICT`）、`search_files`（Go regexp + glob、结果上限、路径安全）；结构化错误新增 `INVALID_PATH`/`FILE_NOT_FOUND`/`FILE_TOO_LARGE`/`BINARY_FILE`/`PATCH_CONFLICT`。配置默认受保护路径补充 `config.yaml`、`memories/` 及命名 profile 的 base `.env`/`config.yaml`。测试覆盖 `../`、绝对越界、经符号链接目录的新增/缺失路径、悬空/循环链接、受保护文件/目录/缺失子路径、FIFO、权限保留、并发读者原子性、二进制/非 UTF-8、输出预算与搜索 glob/排序/上限。验证：`make check`、未缓存 `go test ./...` 与 `-race`、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译全部通过。限制：`search_files` 仅使用 Go 回退（未接 ripgrep，避免绕过 Environment/路径安全抽象）；超过 2 MiB 的文件直接返回 `FILE_TOO_LARGE`，尚不支持只读大文件片段；修改前备份未实现（PLAN 可选）；工具结果尚未写入 artifacts；工具仍未接入 Agent 循环，且只有 local 后端（docker/ssh 为 P1）。
- 预估：2d

#### M1-05 审批引擎（manual + 硬黑名单）

- [x] 状态：done（2026-11-28）
- 依赖：M1-03
- 设计依据：design.md §17.3
- 内容：
  - 硬黑名单：不可覆盖；命中直接拒绝并返回说明。
  - 危险模式：递归删除、chmod/chown、dd/mkfs、SQL DROP、写敏感路径、curl|sh 等。
  - 审批 Broker：request/response、超时默认拒绝、CLI once/session/always/deny。
  - 审批记录与审计；`always` 写入 allowlist 需确认。
  - 与 terminal 工具集成；容器后端预留跳过逻辑。
- 产出：`internal/approval` + terminal 集成 + 安全测试。
- 验收：硬黑名单在 YOLO/off 下仍拒绝；超时拒绝；session 允许只在当前会话生效。
- 完成备注：新增 `internal/approval`：轻量 shell 分词（引号、控制符、重定向、wrapper、嵌套解释器）与保守分类器；硬黑名单覆盖 `rm -rf /` 及变体、`--no-preserve-root`、fork 炸弹、mkfs/dd/重定向写块设备，并递归检查 `sudo`/`env`/`timeout`/`busybox`/`bash -c`/`sh -c`/`su -c`/`eval` 等包装；危险模式覆盖递归删除、chmod/chown、mkfs/dd、SQL DROP/无 WHERE DELETE/TRUNCATE、`/etc`/`~/.ssh`/`.env`/`~/.shelton` 等敏感路径、服务与电源控制、`kill`/`pkill`、`curl|sh`、进程替换、`xargs rm`/`find -exec rm`/`find -delete`、`sed -i`、解释器、自身进程与后台 gateway、提权。Broker 提供 request/response、off 模式（硬黑名单仍优先）、smart 暂回退 manual、审批超时与 ctx 取消默认拒绝、once/session/always/deny、session grant 仅当前会话并按命令+cwd 区分、`ClearSession`、`always` 两步确认及可选 `AllowlistStore`、Pending/事件/审计边界；审计只记录脱敏截断摘要，事件使用 `approval.requested`/`approval.resolved`。`terminal` 新增 `Approvals`/`ContainerBackend`：任何前台/后台执行前统一授权；无 broker 时危险命令 fail closed；容器跳过宿主危险模式但仍拒绝硬黑名单；新增 `COMMAND_BLOCKED`/`APPROVAL_REQUIRED`/`APPROVAL_DENIED`/`APPROVAL_TIMEOUT`。测试覆盖分类器安全语料、off 下硬黑名单、超时、session 隔离、always 确认与持久化失败、事件/审计脱敏、终端的拒绝/取消/后台不启动/容器及 session context 接线。验证：`make check`、未缓存 test+race、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译通过。限制：smart 尚未接入辅助模型；静态分类可被编码/脚本绕过，不是安全边界；交互式 CLI/gateway 前端留给 M1-11/M2-01，approvals/JSONL 持久化留给 M2-09；`always` 的 config.yaml 持久化仅预留 `AllowlistStore` 接口（未注入时仅进程内 allowlist），cron/subagent 无头默认拒绝策略随对应任务接入。
- 预估：2d

#### M1-06 完整 PromptBuilder

- [x] 状态：done
- 依赖：M0-08、M1-02
- 设计依据：design.md §7
- 内容：
  - 分层：identity/SOUL、operating rules、memory snapshot（占位）、skills index（占位）、project context、tool guidance、model guidance、transient。
  - 上下文文件发现：`.shelton.md` > `.hermes.md` > `AGENTS.md` > `CLAUDE.md` > `.cursorrules`；向上遍历。
  - 文件扫描、截断、符号链接限制。
  - `PromptSnapshot` 持久化；缓存边界标记；golden test。
- 产出：`internal/prompt` 完整实现 + 测试。
- 验收：无显式操作时 prompt 字节稳定；上下文文件优先级正确；恶意内容被拦截。
- 完成备注：`internal/prompt` 按固定顺序组装 8 层，空层省略、非空层严格排序（Snapshot 校验拒绝乱序/重复）；SOUL.md 仅从 profile home 加载并并入 identity block。项目上下文从 workspace 向上定位最近 `.git` 根，只加载根级最高优先级文件（`.shelton.md` > `.hermes.md` > `AGENTS.md` > `CLAUDE.md` > `.cursorrules` > 排序后的 `.cursor/rules/*.mdc`）；子目录文件按 design §7.4 留给后续工具结果提示。所有文件经 `security.PathGuard` 解析符号链接并限制在根目录内、拒绝敏感路径与非普通文件；2 MiB 读取上限、UTF-8/BOM/CRLF 规范化、20k rune 截断（头 14k + 尾 4k，中间标记省略数）。新增 `internal/security` 注入扫描（指令覆盖、系统 prompt 泄漏、隐藏/隐瞒、凭据访问/外传、隐藏 HTML、不可见/双向 Unicode），SOUL/项目文件/memory/skills 命中即拒绝且错误不泄漏原文；仓库自身 CLAUDE.md 通过扫描。Snapshot 新增 `Encode`/`DecodeSnapshot`/`CacheBoundary`，通过现有 `sessions.prompt_snapshot` 列持久化（无迁移）；Runner 每会话冻结 prompt，resume 时模型元数据兼容则复用，不兼容/损坏则重建并覆盖，新增可选 `PromptSnapshotStore` 接口保持测试 store 兼容。golden 覆盖基础与完整分层 prompt，另测优先级、截断、符号链接逃逸、恶意内容、快照编解码与 runner 冻结/恢复。限制：memory/skills 仍是调用方占位输入（M1-07/M1-08 接入真实快照）；Anthropic 显式 cache_control 断点未接；子目录 `AGENTS.md` 工具结果提示（`SubdirectoryHintTracker`）待工具循环接入。验证：`make check`、未缓存 test+race、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 交叉编译通过。
- 预估：2d

#### M1-07 记忆系统与 `memory` 工具

- [x] 状态：done（2026-11-28）
- 依赖：M0-03、M1-06
- 设计依据：design.md §10
- 内容：
  - `MEMORY.md`/`USER.md` 读写、`§` 分隔、字符上限（按 rune）。
  - add/replace/remove；唯一子串匹配；重复拒绝；超限返回当前条目。
  - 原子写、文件锁、0600；冻结快照注入 prompt；工具响应显示实时用量。
  - 注入/凭据/不可见字符扫描。
- 产出：`internal/memory` + memory 工具 + 测试。
- 验收：超限/重复/多匹配行为正确；写入不丢条目；恶意内容被拒绝；重启后记忆可见。
- 完成备注：`internal/memory` 实现 `memories/MEMORY.md`（默认 2,200）与 `USER.md`（默认 1,375）的 rune 计数、独立行 `§` 分隔、多行条目、BOM/CRLF 规范化与 1 MiB 读取上限；`State`/`Add`/`Replace`/`Remove` 全部按目录共享的进程内锁串行化，唯一子串匹配区分 not found/ambiguous，重复条目与超限返回携带当前 entries/usage 的类型化错误，写入路径为同目录临时文件 + `Chmod(0600)` + `Sync` + `Rename`。新增 `security.ScanMemory`：在通用注入扫描上叠加私钥、常见 API key、中英文凭据赋值、`authorized_keys`/cron/systemd 持久化模式；加载与写入均 fail closed，错误不返回原文。`MemorySnapshot` 生成设计规定的 46 个 `═` 字符分隔线标题块（含百分比与千分位），空 target 省略；Runner 新增 `MemorySnapshotProvider`，仅在新 prompt 快照构建时读取，同会话/兼容 resume 复用持久化快照，实现“会话开始时冻结”。`app.Chat` 按配置接入 `memories/` 并注入 Runner。`memory` 工具（toolset `memory`）支持 add/replace/remove、无 read，成功与可恢复错误均返回 `usage` 与 `entries`，预设从 cron/subagent/readonly 中排除。测试覆盖 rune/重复/多匹配/超限/恶意内容/原子覆盖/权限恢复/BOM/CRLF/重启可见/并发与跨 Manager、快照格式、工具响应与 agent/app 注入。限制：Agent 工具循环尚未接入，`shelton chat` 不能调用 `memory` 工具；`security.scan_memory` 保留为配置/告警项、扫描始终开启；无 curator/自动合并；进程内锁依赖单运行时约定；快照冻结导致同会话修改需新会话才进入 prompt。验证：`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。
- 预估：2d

#### M1-08 Skills 系统（索引、查看、命令、自建）

- [x] 状态：done（2026-11-28）
- 依赖：M1-06
- 设计依据：design.md §11
- 内容：
  - `SKILL.md` frontmatter 解析（YAML），目录扫描（本地 + external_dirs）。
  - 索引 name/description/category；平台/工具条件过滤；token 预算截断。
  - `skills_list`、`skill_view(name[,path])`。
  - `/<skill>` 斜杠命令注入 user 消息。
  - `skill_manage`：create/patch/edit/delete/write_file/remove_file；路径校验。
  - 写入/导入扫描（先做基础模式）。
- 产出：`internal/skill` + 工具 + 命令 + 测试。
- 验收：渐进披露生效；路径逃逸被拒绝；新建技能下一会话出现在索引；斜杠命令不破坏 prompt 缓存。
- 完成备注：`internal/skill` 解析 YAML frontmatter（name/description/version/platforms/metadata.shelton tags/category/requires_tools/requires_toolsets/fallback_for_tools/fallback_for_toolsets/config），拒绝非法名称/类别/条件、缺失描述/正文、非 UTF-8/NUL、指令覆盖与凭据内容；BOM/CRLF 规范化，单文件上限 1 MiB。发现阶段递归本地与只读 external_dirs（深度 4，跳过隐藏目录与符号链接目录，本地同名优先，最多 1000 个），按平台（`darwin` 归一为 `macos`）与 Manager 固定的工具/toolset 可用性过滤；L0 索引按类别+名称稳定排序，默认 3000 token 预算，采用贪心包含并在超限时输出 `skills_list` 提示。`View`/支持文件读取使用每技能 `PathGuard` 与 `references`/`templates`/`scripts`/`examples`/`assets` 允许列表，拒绝 `../`、绝对路径、符号链接逃逸、非普通文件、二进制与非 UTF-8，并执行 `ScanSkill`。`skill.Manager.Manage` 实现 create/patch/edit/delete/write_file/remove_file：仅可写主目录；create 校验 frontmatter 名称/类别与 agent 创建开关；patch 要求 `old_string` 唯一匹配并重新解析全文；delete 拒绝根目录与越界；支持文件允许受控嵌套目录；目录创建逐级拒绝符号链接，文件写入统一临时文件 + `0600` + fsync + rename。新增 `security.ScanSkill`：复用私钥/API key/凭据赋值模式与通用注入扫描，但允许系统管理类技能讨论 cron/systemd。工具包 `internal/tool/builtin/skills` 提供 `skills_list`、`skill_view`、`skill_manage`（toolset `skills`），参数严格校验、结构化错误码（NOT_FOUND/INVALID_PATH/READ_ONLY/ALREADY_EXISTS/AMBIGUOUS_MATCH/REJECTED/DISABLED/LIMIT/IO）。Runner 新增 `SkillsIndexProvider`，仅在新 prompt 快照构建时读取技能索引，同会话与兼容 resume 复用冻结快照；`app.Chat` 按配置构造 Manager，交互与 `-q` 模式支持 `/<skill> [args]` 展开为带 `<skill>` 块的 user 消息，未知斜杠命令保持原行为，system prompt 不变。subagent 预设排除 `skill_manage`，readonly 预设保持排除。测试覆盖 frontmatter 表驱动、条件过滤、预算/省略提示、外部只读与优先级、路径穿越/符号链接逃逸/恶意文件、全部 manage 动作与原子权限、跨 Manager 并发写、工具响应/错误码、Runner 冻结与 resume、app E2E（索引注入、斜杠命令、system prompt 字节不变、新技能下一会话可见）。限制：Agent 工具循环未接入，chat 不能调用 skills 工具；Hub 导入/quarantine/lock、bundles、`/skills reload`、curator 与类别优先级权重留待后续；chat 尚无注册工具，`requires_*` 技能当前按不可用隐藏；`security.scan_skills` 仍为配置/告警项，扫描始终开启；external_dirs 不展开 `~`/`${VAR}`。验证：`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。
- 预估：2.5d

#### M1-09 上下文压缩、微压缩与会话血缘

- [x] 状态：done（2026-11-28）
- 依赖：M0-06、M1-06
- 设计依据：design.md §8
- 内容：
  - token 估算 + 实际 usage 校准；preflight 50% 触发。
  - 保护最后 N 条（默认 20），不拆 tool 对；中间轮次摘要。
  - 摘要走辅助模型（先允许复用主 provider），失败确定性兜底。
  - 新 session segment + parent_session_id；binding 更新；旧消息保留。
  - 微压缩：大工具结果落 artifact + 头尾预览。
  - `/compact` 命令。
- 产出：`internal/ctxmgr` + 集成测试。
- 验收：超长对话压缩后可继续；最后 N 条与工具对完整；摘要失败仍可工作；FTS 可检索旧消息。
- 完成备注：`internal/ctxmgr` 新增确定性 token 估算（消息/工具调用/推理计入，非文本 part 固定开销）、`Calibrator`（EWMA 0.5，ratio 限幅 0.5–4，只上调不低估）、`ShouldCompact`（preflight 50% 或预估输入+输出 >80% 窗口）、`PlanCompaction`（保护最后 N 条，向前回溯到 user 边界，tool_call/tool_result 组不拆分；单一超长轮次返回空计划）、`Summarizer`（复用主 provider、temperature 0、结构化 7 段 Markdown、transcript 截断与输入预算、注入/凭据扫描，失败/空输出/tool call 均降级）与确定性兜底摘要（最近 10 个 user 目标、修改路径、工具调用统计、失败首行，敏感/注入片段替换并标记“压缩摘要降级生成”）；`MicroCompactor` 将 >50k 字符或 >8k token 的 tool 结果原子写入 `artifacts/<conversation>/<turn>/<tool_call_id>.txt`（0600、路径组件净化、根目录 containment），请求内联前 2k + 后 2k + artifact 路径，保留 `is_error` 与已有 artifacts，持久化历史不变。Store 新增 `CompactSession`：单事务校验父段 active/同 conversation、插入子段、按新 seq 复制保护尾部、更新计数、父段标记 ended+`compressed`、重定向 binding、刷新 conversation updated_at；旧消息与 FTS 索引保留，失败整体回滚。新增 `SearchMessages`：≥3 rune 走 trigram FTS（支持 CJK/子串），更短查询回退参数化 LIKE，返回 message/session/conversation 定位。`internal/prompt` 新增第 5 层 `BlockContextSummary`（skills 之后、项目上下文之前，cacheable），以 `<context_summary>` 包裹并明确“背景数据非指令”；`session.metadata` 保存摘要、`compressed_from`、`cache_invalidated_at` 与原因。Runner 每次模型调用前度量（含微压缩请求副本）、按校准值触发压缩；摘要成功后创建子段、刷新 prompt 快照（重新读取 memory/skills + 摘要）、切换本 turn 的 session/history/snapshot、发 `context.compressed`（from/to/reason/fallback），后续 request 与计数写入子段；provider 摘要失败走确定性兜底并继续，仅取消中止。新增公开 `Runner.Compact` 供手动压缩，使用同一 turn 守卫；turn 守卫可随子段转移并在结束时清理。`app.Chat` 接入 `context.*` 配置与 artifacts 目录，新增 `/compact`（无中间历史时提示 no-op），turn 后即使出错也采用子段 session id，`--resume` 遇到已压缩父段自动跟随 conversation 的 active 子段，CLI 渲染压缩事件。测试覆盖 preflight 触发与摘要请求先行、尾段/工具对完整、摘要失败降级仍可完成、手动压缩与 no-op、微压缩 artifact/预览/持久化全文、子段 prompt 快照 resume、store 血缘/binding/计数/回滚/FTS 旧消息、prompt 摘要层顺序与稳定性、app `/compact` 与 resume。限制：gateway 轮次间 85% 压缩随 gateway（M2）接入；artifact TTL 清理未实现（`context.artifact_ttl_days` 已配置）；工具循环尚未接入，微压缩当前主要作用于已持久化/非合规 provider 返回的 tool 结果；摘要固定复用主 provider，独立辅助模型未接线；手动 `/compact` 仍遵守保护最后 N 条，短会话不产生新段。验证：`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。
- 预估：2.5d

#### M1-10 中断、排队、并行工具与结果处理

- [x] 状态：done（2026-11-28）
- 依赖：M0-09、M1-02
- 设计依据：design.md §4.2、§5.3
- 内容：
  - SessionActor 状态机；中断取消模型/工具；排队模式。
  - 多 tool_calls 并行（上限 8），interactive 工具串行；结果按原始顺序落盘。
  - 结果截断/artifact/脱敏统一封装。
  - `/stop`、`/queue` 命令。
- 产出：`internal/session` Actor + runner 集成 + 测试。
- 验收：中断后无部分 assistant 落盘；并行结果顺序正确；无数据竞争。
- 完成备注：新增 `internal/session`：`Actor` 状态机（idle/running/compressing/closing）、有界 mailbox（默认 16）、单 turn 串行、`Submit` 在非 queue 模式取消当前 turn 后排队、`SubmitQueued` 显式排队、`Interrupt`/`Compact`（仅 idle 且无排队）/`Close`（取消并丢弃排队）、turn panic 边界，以及经内部 pending 切片转发、不阻塞 turn 循环的 outcome 通道。Runner 接入冻结工具快照：工具定义同时传入 prompt 构建（tool guidance 层与 schema 哈希）并每轮发送给 provider，执行 assistant `tool_calls` 后继续模型循环；同一 assistant 消息的多个调用并行执行（`ToolParallelism` 默认且最大 8），批内含 `Interactive` 工具时整批串行；结果按原始调用顺序分配并落盘；assistant tool-call 消息先持久化，取消时已完成结果及未完成调用的结构化 `CANCELED` 结果用 `context.WithoutCancel`+10s 落盘，不产生部分 assistant。`internal/tool` 统一结果封装：脱敏、超过结果上限（`MaxResultRunes`，默认 50k rune）的输出按 turn scope 原子写 artifact（0600、路径组件净化、根目录 containment）、内联头尾预览、artifact 写失败时确定性截断、空错误结构化为 `is_error`。`app` 新增 `internal/app/tools.go`：组合本地环境/进程管理器/artifacts 目录，注册 `terminal`/`process`/文件/`memory` 工具后 probe-freeze 得到技能可用性，再注册 skills 工具并冻结 `"cli"` 快照；非 local 后端明确拒绝；尚无交互审批前端，危险命令 fail-closed 返回 `APPROVAL_REQUIRED`。交互式 TTY CLI 改为基于 Actor 的异步 REPL（输入、事件、outcome 在同一 goroutine 协调），新增 `/stop`、`/queue` 开关、`/queue <msg>`（`SubmitQueued`）、`/new`（取消并重建）、`/compact`（仅 idle），帮助文本同步；管道/脚本输入保持顺序 REPL 以保证确定性。测试覆盖 Actor 运行/中断/排队/mailbox/compact/关闭/并发竞态、并行上限与逆序完成后的落盘顺序、interactive 串行、取消后无部分 assistant 且工具结果完整、artifact 内容/0600/路径逃逸、脱敏/截断/空错误，以及 CLI `/stop`、`/queue` 和 chat 工具调用 E2E。限制：交互式 `/approve`/`/deny` 前端与集中命令注册表留 M1-11；docker/ssh 后端留 P1；gateway 会话 Actor 与 85% 压缩留 M2；排队消息仅在内存、重启不恢复；进程注册表仍为全局。验证：`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。
- 预估：1.5d

#### M1-11 CLI 命令系统与斜杠命令

- [x] 状态：done
- 依赖：M1-05、M1-08、M1-09、M1-10
- 设计依据：design.md §13.5
- 内容：
  - 集中命令注册表：`/new`、`/reset`、`/stop`、`/status`、`/model`、`/queue`、`/approve`、`/deny`、`/skills`、`/memory`、`/compact`、`/resume`、`/help`。
  - 运行中守卫；未知命令提示。
  - 命令解析与 CLI/gateway 复用。
- 产出：`internal/command` + CLI 集成。
- 验收：运行中命令行为符合 design；审批响应不阻塞 actor。
- 完成备注：新增 `internal/command`（无 I/O、无执行，后续 gateway 可直接复用）：规范名/别名、大小写不敏感精确匹配、唯一前缀匹配、歧义/未知命令类型化错误、`RawArgs` 保留原始空格，以及 `bypass`/`interrupt`/`idle-only` 运行策略；默认注册 `/new`（别名 `/reset`、interrupt）、`/stop`、`/status`、`/model`（idle-only）、`/queue`、`/approve`、`/deny`、`/skills`、`/memory`、`/compact`（idle-only）、`/resume`（idle-only）、`/help`、`/exit`（别名 `/quit`）。`app` 接入统一 `handleSlashCommand`：未知斜杠先尝试 `/<skill>` 展开，再提示 `unknown command ...; use /help`，不进入模型；运行中 `idle-only` 命令返回提示且不打断 turn；`/new`/`/reset` 关闭并重建 Actor（取消运行中 turn），`/resume` 校验并切换 session、清空两端审批 session grant，`/model` 重建 Runner 并重启 idle Actor（失败回滚），`/skills reload` 通过新增 `Runner.ReloadPrompt` 重建并持久化 prompt 快照，`/compact` 经 Actor（空闲）或 Runner 压缩并跟随子段。交互式非 one-shot CLI 注入审批 Broker（`off` 仍可配置；管道/one-shot manual 保持 fail-closed），terminal 审批请求以 `approval.requested` 事件渲染到 stderr，`/approve`/`/deny` 由 REPL 直接调用 Broker（不经 Actor）；`/status` 可同时展示运行状态、队列、当前模型、session 用量、待审批及运行中工具。测试覆盖命令解析/别名/前缀/歧义/错误、审批阻塞期间 `/status` 与 idle-only 拒绝、`/approve` 后命令执行、`/deny` 不执行、异步 `/new` 取消运行中 turn 并切换 session、`/model` 切换后的 provider 请求模型、`/skills reload` 前后 system prompt 变化、`/resume` 历史继续、顺序 REPL 的 status/memory/skills 输出，以及 race。限制：`/cron` 随 cron 里程碑接入（M3）；gateway 命令适配器在 M2 接入，当前仅共享解析层；`/reload`（SOUL/项目上下文）未提供，技能通过 `/skills reload` 刷新；审批审计持久化仍留 M2-09。验证：`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。
- 预估：1d

#### M1-12 M1 集成、安全回归与门禁

- [x] 状态：done
- 依赖：M1-01..M1-11
- 设计依据：design.md §24 Phase 1
- 内容：
  - 端到端 demo：读取项目 → 运行测试 → 修复 → 写记忆 → 建技能 → 重启后复用。
  - 安全语料：危险命令、路径穿越、注入文本、超限记忆。
  - prompt golden、压缩、工具顺序、审批超时测试。
  - 文档更新：工具/记忆/技能/审批用法。
- 产出：M1 demo + 测试报告。
- 验收：
  - demo 可重复执行。
  - 危险命令无法绕过硬黑名单。
  - 压缩后可继续长对话。
  - 记忆/技能跨会话生效。
- 完成备注：新增 `internal/app/m1_demo_test.go`。`TestM1DemoProjectWorkflowAndRestartReuse` 用脚本化 fake OpenAI endpoint 驱动真实 `app.Chat`：临时 workspace 中 `read_file answer.txt(41)` → `terminal ./check.sh` 失败 → `patch` 改为 42 → 重新检查通过 → `memory add` → `skill_manage create fix-answer`；随后在同一临时 home 启动新会话，断言 system prompt 同时含新记忆与技能索引、session id 已切换。安全回归覆盖：`rm --no-preserve-root` 在 manual 与 `approvals.mode=off` 下均 `COMMAND_BLOCKED`（探针无删除目标，分类器回归也不会造成破坏）；`chmod 600 keep/keep.txt` 在无审批前端时 `APPROVAL_REQUIRED` 且权限保持 `0644`；`../outside.txt` 返回 `INVALID_PATH`；恶意 `MEMORY.md` 在 provider 调用前被拒绝且不回显原文、请求数为 0；超限 `memory add` 返回 `MEMORY_LIMIT_EXCEEDED` 且不落盘；1 秒审批超时返回 `APPROVAL_TIMEOUT`、渲染 `timeout`，`chmod` 未执行且文件权限不变。prompt golden、压缩后继续、工具顺序/interactive 串行、硬黑名单与审批超时由既有包内测试复核。新增 `docs/m1-demo.md`（demo 步骤断言、安全语料、测试报告、门禁表、工具/记忆/技能/审批用法），README 状态与演示命令同步。验证：`make check` exit 0、未缓存 `-race` M1 场景、门禁证据测试、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。M1 门禁通过，下一步 M2-01。
- 预估：1d

**M1 门禁**：已通过（2026-11-28），可以进入 M2。

---

### M2：常驻与自动化（Phase 2）

**目标**：`shelton serve` 7×24 常驻；Telegram/Webhook 可用；cron 稳定；子 Agent 并行；MCP 工具接入。此阶段结束为 MVP。

#### M2-01 常驻运行时、本地 API 与 attach 客户端

- [x] 状态：done（2026-11-28）
- 依赖：M1-10、M1-11
- 设计依据：design.md §2.2、§13
- 内容：
  - `shelton serve`：Runtime 装配、Unix Socket HTTP/JSON + SSE。
  - `shelton attach`：TUI/REPL 客户端；事件订阅、消息发送、审批响应。
  - `shelton chat --standalone` 保留。
  - 本地 API 认证：socket 权限；TCP 模式 token。
  - Windows 命名管道/回环地址的构建标签（可先 Linux/macOS）。
- 产出：`internal/app` 完整装配 + `internal/localapi` + attach 客户端。
- 验收：serve + attach 可对话；CLI 不直接写 DB；断开重连不丢会话。
- 完成备注：新增 `internal/localapi`：`GET /local/health`、`GET /local/events?session=`（SSE，含 heartbeat）、`POST/GET /local/sessions/{key}/messages`、`GET /local/sessions/{key}`、`POST /local/sessions/{key}/stop|new`、`POST /local/approvals/{id}`；请求体/响应有界、严格 JSON、按 `model.ErrorCode` 映射 HTTP 状态；TCP bearer token 使用常量时间比较，Unix Socket 依赖 `0600` 权限。`internal/app.Runtime` 是唯一拥有 SQLite/runner/actor/审批的常驻装配：profile 锁、provider router、审批 Broker + 按 session/approval 路由事件、memory/skills 冻结工具快照；每个 key 一个 `runtimeSession`（Actor + 事件总线 + binding），启动/重启时从 `session_bindings` 恢复 active 段并跟随压缩子段，turn 结束刷新 binding；`Submit` 在服务端展开 `/<skill>`，`Subscribe/ResolveApproval/SessionStatus/Interrupt/NewSession/Messages` 实现 local API 契约。`shelton serve` 支持 `--socket`/`--listen unix:/path|tcp://loopback:port`/`--token-file`，Unix socket 目录 `0700`、文件 `0600`、仅清理死 socket；TCP 仅 loopback + 随机 32 字节 token 写入 `0600` 文件（不打印 token）；`BaseContext` 使 SSE 在 SIGINT/SIGTERM 优雅退出。`shelton attach` 只经过 local API：`/help`、`/exit`、`/stop`、`/status`、`/approve`、`/deny`、`/queue [msg]`、`/new`，未知斜杠转交运行时做技能展开；事件流按 turn 渲染，turn 结束用 Messages 补最终 assistant（避免非流式丢失/重复），断线指数退避重连并保持 session key。新增 `session.BuildKey/ValidateKey/LocalCLIKey` 统一 `cli:local:<user>` 等 key 格式。`shelton chat --standalone` 保持原样。测试覆盖 localapi 路由/认证/错误映射/SSE/Unix 客户端、Runtime 对话与重启恢复、session key 隔离、审批 approve 端到端、第二进程锁冲突、TCP token 文件 `0600`；`TestServeAttachConversationOverUnixSocket` 用真实 `Serve` + `Attach` 完成对话、`/status`、`/new`；`TestAttachReconnectsAfterRuntimeRestart` 停掉 serve 后重启，attach 自动重连并验证同一 session id 与历史；`make check`、未缓存 test+race、linux/amd64+arm64、darwin/amd64+arm64、windows/amd64 交叉编译通过。限制/后续：Windows 未实现命名管道，Unix socket 构建返回明确错误并引导 `--listen tcp://127.0.0.1:PORT`（TCP 代码跨平台可用）；`server.auto_start` 仍未实现；attach 暂不提供 `/compact`、`/model`、`/resume`、`/skills`、`/memory`（继续用 standalone chat），gateway 命令适配器随后续 gateway 任务接入；审批 `always` 持久化与 approvals 表仍属 M2-09；TCP 仅由 endpoint/token 单测覆盖，主 E2E 使用 Unix socket。

#### M2-02 运行时锁、恢复与优雅退出

- [x] 状态：done（2026-11-28）
- 依赖：M2-01
- 设计依据：design.md §4.3、§18.5
- 内容：
  - `flock` profile 锁；第二个运行时明确报错。
  - 启动恢复：running session 标记 interrupted；cron 状态恢复；WAL 检查。
  - 优雅退出：停止入口 → 取消 turn → flush → checkpoint → 释放锁。
  - 崩溃恢复测试：kill -9 后重启。
- 产出：锁/恢复/退出实现 + 测试。
- 验收：并发启动被拒绝；崩溃重启后历史可读；无 WAL 泄露/锁残留。
- 完成备注：profile 锁复用 M2-01 的 Unix `flock` / Windows 独占句柄，冲突消息统一提示 PID 与 `shelton attach`。SQLite schema 只有 `active|ended|interrupted`、没有 design §4.3 字面提到的 `running`，因此不新增表/列：每个 turn 在 `state_meta` 写入 `runtime.running_turn.<turnID>`（值=起始 session）作为运行标记，`turn.started` 同步写入、`turn.finished`（含取消/失败）清除；`Store.Recover` 启动时先 `PRAGMA wal_checkpoint(TRUNCATE)`、`PRAGMA quick_check(1)`，再把标记所属 conversation 的当前 active 段设为 `interrupted`（`ended_at`/`end_reason=interrupted`）并清空标记，因此 turn 中发生压缩时也能命中 active 子段；`Runtime` 与 standalone `Chat` 启动均执行恢复，访问 binding 或 `--resume` 到 interrupted 段时原子 `ReactivateSession` 回原 session（保留 id/history），干净退出的正常 turn 不留下标记。优雅退出沿用 Serve `Shutdown` → Actor 取消/落盘 → tools close → `Store.Close`（内部 TRUNCATE checkpoint）→ 释放锁的顺序。测试新增 `internal/store/sqlite/recovery_test.go`（标记生命周期、恢复/幂等、压缩子段、缺失 session、reactivate、WAL 零残留）、`internal/app/recovery_test.go`（Chat 启动恢复 + interrupted resume，Runtime 启动先在 DB 标记再由状态访问重开）、`turnstate_test.go`，以及 `cmd/shelton/crash_recovery_test.go` 真实二进制 kill -9：并发启动被拒、崩溃后 WAL 非空、死 socket 被替换、重启后同 session id/历史可读、SIGTERM 优雅退出后 WAL 为 0 且 socket 移除。cron 状态恢复推迟到 M2-05（当前无 `internal/cron`/cron 状态可恢复）；未改 schema、未新增依赖；`make check`、未缓存 test+race、五平台交叉编译通过。

#### M2-03 Telegram Adapter

- [x] 状态：done（2026-11-28）
- 依赖：M2-01
- 设计依据：design.md §13
- 内容：
  - 长轮询、消息规范化、私聊/群组/topic。
  - 授权：allowlist、默认拒绝、DM 配对码（生成/批准/过期/限流）。
  - 命令路由、运行中守卫、排队/中断。
  - 投递：分片、Markdown 降级、媒体路径识别、重试。
  - token 来自 `.env`，不写日志。
- 产出：`internal/gateway/platform/telegram` + auth/pairing + 测试。
- 验收：未授权用户被拒绝；配对后可用；消息分片/媒体正常；运行中命令符合 design。
- 预估：3d
- 完成备注：新增 `internal/gateway`：`PlatformAdapter`（Name/Start/Stop/Send/Capabilities）、规范化 `MessageEvent`、平台无关 `Router`（授权 → 命令 → 运行中守卫 → Submit/事件订阅 → turn 完成投递）、`Authorizer`（平台全放行 → DM 配对 → 平台 allowlist → 全局 allowlist → 全局全放行 → 默认拒绝；群组不配对、未知群组静默）、`Delivery`（rune 分片、围栏代码块保护、Markdown→纯文本降级、指数退避与 `Retry-After`、reply/topic、媒体逐个发送、凭据型文件名阻断）、媒体路径解析（workspace/artifacts PathGuard 内、符号链接解析后普通文件、`[[as_document]]`）与 TTL 去重。新增 `internal/gateway/pairing`：8 位无歧义码、TTL 1h、每用户 10min 限流、每平台 3 pending、5 次错误锁定 1h、`0600` JSON 状态与跨进程文件锁；`shelton pairing list|approve|revoke`（不显示码）。新增 `internal/gateway/platform/telegram`：`getMe` + long polling offset/backoff、私聊/群组/超级群组/forum topic 与文本/caption/photo/document/audio/video 规范化、群组 mention 与 `@otherbot` 过滤、multipart 发送与图片降级文档、`FetchAttachment` 大小限制、`sendChatAction`、token 校验与错误/日志脱敏。`app.startGateway` 只在 `gateway.enabled && gateway.telegram.enabled` 时启动，缺 token 快速失败（仅报环境变量名）；入站附件写入 workspace 内 `.shelton/gateway-inbox`（`0700`/`0600`，拒绝解析到 workspace 外的符号链接）；`Runtime.MessagesForSession` 让 gateway 按 session 取最终 assistant 文本（跳过 tool-call 与取消 turn）。命令支持 `/new`、`/stop`、`/status`、`/queue [msg]`、`/approve [id] [once|session|always|confirm]`、`/deny [id]`、`/help`、`/<skill>`；运行中普通消息默认中断、queue 模式排队，审批/停止/状态旁路，`/model`、`/compact` 等 idle-only 命令运行中拒绝。`gateway.default_deny: false` 作为文档化 opt-out 映射到全局全放行，默认仍拒绝。测试覆盖 httptest 长轮询/发送/下载、授权顺序、配对限流/锁定/权限、命令与审批、分片/降级/重试、媒体与敏感文件、app 装配与 inbox 逃逸、pairing CLI；`make check`、未缓存 test+race、五平台交叉编译通过。限制：Webhook 留 M2-04；`/skills`、`/memory`、`/compact`、`/resume` 仍用 standalone chat；语音发送、消息编辑、轮次间后台压缩未实现。

#### M2-04 通用 Webhook Adapter

- [x] 状态：done（2026-11-28）
- 依赖：M2-01
- 设计依据：design.md §13.7
- 内容：
  - 入站 HMAC 签名校验、大小限制、幂等；出站 webhook。
  - 配置化 route → session key；可用于自动化/自建前端。
  - 测试用 httptest。
- 产出：`internal/gateway/platform/webhook` + 测试。
- 验收：错误签名被拒绝；重放/超大请求被限制；出站重试有界。
- 预估：1d
- 完成备注：新增 `internal/gateway/platform/webhook`：`POST application/json` 路由，共享密钥对 `timestamp\nrequest-uri\nbody` 做 HMAC-SHA256（`X-Shelton-Timestamp` ±5 分钟、`X-Shelton-Signature: sha256=<hex>`，常量时间比较）；默认 64 KiB 请求体上限（`Content-Length` + 流式双重限制）、严格 JSON（未知字段/尾部内容拒绝）、按 route+`message_id` 10 分钟幂等；route 固定映射 `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`（`chat_type` 默认 private，路径/标识/回调 URL 启动时校验，路径与 chat+thread 唯一）；出站签名 POST 到 `callback_url`（query 参与签名、不跟随重定向、拒绝附件），2xx 可回传 `message_id`，429/408/5xx/网络错误映射为 `gateway.RetryableError` 并由 `gateway.Delivery` 有界重试（默认 3 次，尊重 `Retry-After`），4xx 不重试；错误信息不含回调 URL。`app.startGateway` 拆为 `startTelegramGateway`/`startWebhookGateway`，`gatewayRunner.routers` 统一启停并在部分启动失败时清理；webhook Authorizer 用 `AllowAllUsers`（HMAC 即凭证，绕过用户 allowlist/配对），不配置 inbox/media roots。共享密钥只从 profile `.env` 读取（≥16 字节，缺失/过短只报环境变量名，不写日志）；`config.validate` 校验 route 路径/`chat_id`/`thread_id`/`chat_type`/`callback_url` 与重复项，并输出受信任集成警告。测试覆盖固定签名向量、错误/篡改/缺失/畸形签名、过去与未来时间戳、两种超限路径、重放与跨 route 隔离、严格 JSON/字段/超长 id、404/405/415、sink panic、Start/Stop/重启、回调签名与 query 绑定/不回执/重定向/错误分类/三次重试上界；config 解析/校验与 app 缺密钥/router 启停。`make check`、未缓存 test+race 与五平台交叉编译通过。

#### M2-05 Cron

- [x] 状态：done
- 依赖：M2-01、M1-08
- 设计依据：design.md §14
- 内容：
  - `cron_jobs`/`cron_runs` 表；schedule parser（cron/every/at）。
  - Scheduler tick、到期抢占、重叠跳过、全局并发、超时、补跑 grace。
  - 运行：独立会话、skills 注入、workdir、禁用 cron 工具、投递。
  - 脚本模式（无 LLM）。
  - `cronjob` 工具 + CLI `shelton cron ...`。
  - 启动恢复：复用 M2-02 的 `Store.Recover` 入口，恢复被打断的 run 状态并重算 next_run。
- 产出：`internal/cron` + 工具 + 测试。
- 验收：定时任务按预期触发；重启后 next_run 正确；重叠不堆积；脚本模式 stdout 投递。
- 预估：3d
- 完成备注：新增 `internal/cron`：五段 cron（`*`/列表/范围/步长/月份与星期名称、周 7→0、Vixie DOM/DOW OR）+ `every <n>s|m|h|d`（1m–365d）+ `every <n>d at HH:MM` + RFC3339 `at`，IANA 时区，`Next` 严格大于当前时间；`cron_jobs`/`cron_runs` 迁移（删除 job 时 run 保留历史）、Store CRUD/JSON 列损坏检测、due 过滤排序、`ClaimCronRun` 条件更新（`paused=0 AND next_run_at=?`、一次性置空）、`FinishCronRun` 仅 running→终态、`SetCronJobResult`、恢复遗留 running 为 `interrupted`；Engine 1s tick、同 job 重叠 `skipped_overlap`、全局 `max_parallel_jobs`、单次超时、grace（至少 2 tick）内补跑一次、超 grace `missed`、无效 schedule 清 next、Start/Stop 取消与有界等待、输出/错误截断；Service 校验名称唯一性、prompt 与 script 互斥、skills 存在、workdir 绝对且存在、delivery platform/chat、暂停一次性时间规则，提供 list/show/pause/resume/run-now/delete/runs；`app` executor 创建独立 `conversation(kind=cron)` + `session(source=cron)`、按序注入技能正文（`<skill>` + `Task:`）、固定 workdir、仅 local 后端、cron 工具预设排除 `cronjob`/`memory`、脚本模式绕过模型、stdout 作为输出、gateway 投递；无头审批 `approvals.cron_mode=deny|allow_safe`（硬黑名单优先）；`cronjob` 工具（create/list/show/pause/resume/run/delete/runs、隐藏脚本正文）与 `shelton cron ...` 离线 CLI；启动复用 `Store.Recover`；`docs/m2-cron.md`；`config.example.yaml` 增 `cron.*` 与 `approvals.cron_mode`。测试覆盖 parser/engine/service/store/恢复/headless 审批/工具/executor/投递/CLI；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：默认回原会话投递（缺 origin）、失败重试、跨 profile/事件触发未实现；CLI 需停止 serve；`run` 会取消暂停；一次性任务完成后保持 active 且无 next。下一步 M2-06。

#### M2-06 子 Agent（Delegation）

- [x] 状态：done
- 依赖：M1-10、M2-01
- 设计依据：design.md §15
- 内容：
  - `delegate_task` 单任务/批量；worker pool；并发上限 3；深度 1。
  - 子会话隔离；工具继承与禁用清单；迭代上限 50；模型可配置。
  - 后台完成事件持久化 + 投递父会话；取消传播；进程所有权清理。
- 产出：`internal/subagent` + delegate 工具 + 测试。
- 验收：子 Agent 只回 summary；父上下文不被工具输出污染；并发限制生效；取消后无孤儿进程。
- 预估：2.5d
- 完成备注：新增 `internal/subagent.Manager`：有界任务队列 + 固定 worker pool（默认 3）、单批最多 10 个任务、`goal` 4000 rune / `context` 20000 rune 上限；`subagent_jobs` 增 `batch_id`/`task_index` 列（迁移 0003）与索引，`CreateSubagentJobs` 原子建批、`StartSubagentJob`/`FinishSubagentJob` 条件更新、`CancelQueuedSubagentJobs`、`PendingSubagentBatch`（整批终态且未投递的最老批次）、`DeliverSubagentBatch`（追加通知+合成 assistant 确认并写 `delivered_at`，同事务校验归属/状态）、启动恢复遗留 queued/running 为 unknown。`delegate_task` 支持 `goal/context` 或 `tasks` 二选一，返回 batch/job handle 与固定提示，错误映射 `DELEGATION_INVALID_REQUEST`/`DELEGATION_BUSY`/`DELEGATION_UNAVAILABLE`。app executor 为每个子 Agent 新建 `conversation(kind=subagent)` + `session(source=subagent,parent_session_id)`，无父历史；继承父当轮冻结工具并扣除 `delegate_task`/`clarify`/`send_message`/`cronjob`/`code_execution`/`memory`/`skill_manage`，只重建本地 terminal/process/文件/技能工具；独立 local environment 与 process manager，结束时关闭；项目上下文注入、SOUL 不加载、记忆快照只读；迭代预算 `delegation.max_iterations`（默认 50），模型优先级 `delegation.model` → 请求模型 → 父 session → 默认；无交互前端，审批统一使用 cron 的无头策略（默认 deny、`allow_safe` 放行 allowlist、硬黑名单优先）。Runner 新增 `NoticeProvider`，每个父 turn 在构建 prompt 前投递最多一个已完成批次并重载历史；`/stop`、`/new`、`/resume`、Runtime `Interrupt`/`NewSession`/`Close` 均取消对应父 conversation 的子批次。新增 `docs/m2-subagent.md`、README/config 样例与 PLAN/CLAUDE 状态。测试覆盖 manager 并发峰值/批量顺序/通知排序截断/取消/关闭，store 生命周期/恢复/原子投递，delegate 工具 schema 与错误映射，app 真实 Chat 的隔离/摘要投递/禁用工具/子会话，以及 `/stop` 后 job 在退出前 cancelled 且真实 `sleep` 进程消失；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：固定深度 1（`max_spawn_depth` 预留 P2）；MCP 工具继承随 M2-07；通知仅在父会话下一轮开始时投递；无子 Agent 列表 UI/CLI；子会话保持 active 供审计。下一步 M2-07。

#### M2-07 MCP Client（stdio）

- [x] 状态：done
- 依赖：M1-02
- 设计依据：design.md §16
- 内容：
  - stdio JSON-RPC：initialize、tools/list、tools/call。
  - 工具命名空间 `mcp__<server>__<tool>`；toolset；allow/deny；env 白名单。
  - 超时、重连、结果截断/不可信包装；与审批集成。
  - Fake MCP server 测试。
- 产出：`internal/mcp` + 动态工具注册 + 测试。
- 验收：服务器崩溃可恢复；工具列表过滤正确；env 不泄漏；调用超时有错误。
- 预估：2d
- 完成备注：新增 `internal/mcp`（stdio JSON-RPC 2.0，协议 `2024-11-05`；懒启动、initialize/initialized、分页 tools/list、tools/call、JSON-RPC id 多路复用、进程组清理）；工具命名 `mcp__<server>__<tool>`、toolset `mcp:<server>`、include/exclude 精确过滤、非法名称/超长/schema 不符/注入描述跳过；schema 递归关闭 `additionalProperties`；env 仅安全基线 + 显式条目 + `PWD`，不继承父环境；每次调用独立超时（`MCP_TIMEOUT`），崩溃/启动失败后指数退避（250ms→30s 上限）按需重启（`MCP_UNAVAILABLE`），并发启动串行；结果包装为 `untrusted:true` JSON envelope，文本 100k/结构化 32k rune 上限，二进制只留 MIME/长度摘要；新增 `approval.ToolRequest`/`Broker.RequestTool` 非 shell 审批路径（manual/smart 每次审批、`off` 放行、无前端 `APPROVAL_REQUIRED`、headless deny 全拒、allow_safe 仅放行 readOnly 注解工具、`always` 只存内存不写 shell allowlist）；`app.setupMCP` 装配配置并注册到父 Agent/子 Agent/cron 注册表，Runtime/chat 关闭时统一清理；新增 `docs/m2-mcp.md`、`config.example.yaml` 示例。测试覆盖真实子进程崩溃恢复、超时、env 隔离、分页/过滤、非法工具、审批路径、结果截断与并发；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：仅 stdio（HTTP/SSE 为 P1）、仅 tools 能力、工具列表不热刷新、协议版本不匹配仅记日志、Windows 不杀子进程树。下一步 M2-08。

#### M2-08 `session_search` 与 FTS 查询

- [x] 状态：done
- 依赖：M0-06
- 设计依据：design.md §9.4、§10.5
- 内容：
  - 查询转义；英文 FTS + CJK trigram；时间/来源/会话过滤。
  - 前后文窗口、分页/scroll；原始消息返回。
  - `session_search` 工具 + CLI `shelton session search`。
- 产出：搜索实现 + 工具 + 测试。
- 验收：CJK 查询可命中；特殊字符不导致 SQL 错误；结果不含其他 profile 数据。
- 预估：1d
- 完成备注：`internal/model` 新增 `SessionSearchQuery/Hit/Result`；`Store.SearchSessionMessages` 参数化检索，纯 ASCII 走 `messages_fts`（unicode61），含非 ASCII 且每词 ≥3 rune 走 `messages_fts_trigram`，短 CJK 词回退多词 `LIKE ... ESCAPE '\'`（转义 `\`/`%`/`_`）；查询解析为短语/词/前缀（`"..."`、`""`、`\"`、尾 `*`）后逐词加引号，FTS 运算符按字面量处理；支持 `after`（含）/`before`（不含）/`source`/`session_id` 过滤、同 session 前后文窗口、固定最新优先、`limit+1` 探测 hasMore，以及 base64url 不透明双向 scroll 游标（消息 id keyset + 查询/过滤指纹，指纹不含 limit）；`session_search` 工具（toolset `memory`，封闭 schema，`context` 用 `*int` 区分省略与显式 0，错误码 `INVALID_QUERY`/`INVALID_FILTER`/`INVALID_SCROLL`/`SEARCH_FAILED`）接入父 Agent、子 Agent（只读继承）与 cron（按工具名排除 memory，检索仍可用）；`app.SessionSearchCLI` 与 `shelton session search`（`--limit`/`--context`/`--before`/`--after`/`--source`/`--session`/`--scroll`/`--json`，持有 profile 锁需先停止 serve）；新增 `docs/m2-session-search.md`。测试覆盖 FTS/trigram/LIKE 路由、CJK 与特殊字符不产生 SQL 错误、时间/来源/会话过滤、前后文、双向游标与指纹校验、参数校验、工具 schema/错误映射、CLI 参数与 profile 隔离，以及 cron/子 Agent 工具集可见性；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：CLI 需停 serve；每页最多 50 条；短 CJK 词走 LIKE 扫描；FTS `content` 列为消息 JSON，按 `<`/`>`/`&` 等被 JSON 转义的标点检索可能不匹配；无 `session list/show/delete` 与正则/布尔查询。下一步 M2-09。

#### M2-09 用量、成本、审计与 doctor

- [x] 状态：done
- 依赖：M0-04、M0-06
- 设计依据：design.md §19
- 内容：
  - usage/cost 聚合；`shelton usage`。
  - 审计日志（JSONL）+ `tool_audit`/`approvals` 写入。
  - `shelton doctor`：config、权限、DB、迁移、锁、磁盘、provider 可选连通性。
  - 健康检查接口（`/healthz`）。
- 产出：可观测性闭环 + 命令 + 测试。
- 验收：每个工具调用可追溯；doctor 能发现错误权限/损坏 DB；成本统计与 provider usage 一致。
- 预估：1.5d
- 完成备注：迁移 0004 新增 `usage_events`、`approvals`、`tool_audit`，`approvals` 含 `turn_id`/`tool_call_id`，`tool_audit` 含 `turn_id`；`internal/model` 新增 `UsageRecord/UsageFilter/UsageSummary/UsageGroup`、`ToolAuditRecord`、`ApprovalRecord`；`internal/provider` 新增按百万 token 的 `Pricing`/`Estimate`/`Validate` 与 `ModelInfo.EstimateCost`，`model.pricing` 经 factory 解析注册到 router，可计费 input = input − cache read − cache write（下限 0），成本按 micro-dollar 取舍；`Store.RecordUsage` 在同一事务更新 `sessions` 聚合并插入 `usage_events`（压缩摘要调用同样记录），`QueryUsage` 支持 since/until/session/model 过滤和按 model/session/UTC 日聚合；`RecordToolAudit`/`RecordApproval` 保存脱敏截断摘要，审批先插入 pending 行再 upsert 决定；新增只读 `OpenReadOnly`（`mode=ro` + `query_only` + WAL reader）、`Inspect`（`quick_check`、schema 版本/大小/WAL）、`Ping`、`SchemaVersion`、`LatestSchemaVersion`；Runner 通过可选 `UsageRecorder` 记录每次模型调用（含压缩）并在每个工具调用后写 `ToolAuditSink`（turn/tool call、参数/结果摘要、状态、耗时、审批 id），无记录器时回退 `AddSessionUsage`；`app.auditSink` 同时实现 `approval.AuditSink`、`agent.ToolAuditSink`、`gateway.AuditSink`，按 `logging.audit_file` 的目录/前缀输出每日 `audit-YYYY-MM-DD.jsonl`（默认 `logs/`，`0700`/`0600`、Detail 再脱敏并截至 2000 rune），事件含 `session.start`/`turn.start`/`turn.end`/`tool.call`/`approval.request`/`approval.decision`/`context.compressed`/`session.error`/`cron.run.*`/`subagent.completed`/`gateway.denied`，写入 best-effort（2s 超时、失败仅 warn）；`shelton usage`（`--today`/`--session`/`--model`/`--since`/`--until`/`--json`，退出码 0/1/2）只读聚合，可在 serve 运行时执行；`shelton doctor` 检查 profile 目录、config、`.env` 权限、DB 完整性/schema/大小、迁移、profile 锁（被占用报信息性 ok + PID/版本）、磁盘（Unix statfs；Windows skip）、可选 `--connectivity` 极小请求，退出码 0/1/2，`--json` 输出 `DoctorReport`；localapi 新增认证之外的 `GET /healthz`（`{status,version,checks[]}`，检查 DB/迁移、profile 锁、gateway、cron；仅总体 `error` 返回 503，`degraded` 仍 200）；新增 `docs/m2-observability.md`、`config.example.yaml` 定价示例。测试覆盖 usage 聚合/过滤/只读 WAL 可见性、审计 JSONL/脱敏/审批 upsert、Runner 逐调用用量与工具审计、pricing 估算/校验、doctor 权限/损坏 DB/锁/配置错误、healthz 认证旁路与状态码、CLI JSON/文本/退出码；`make check`、未缓存 test+race 与五平台交叉编译通过。限制：`/metrics`（P1）与预算预警/停止未实现；JSONL 不自动轮转；doctor 的 Windows 磁盘检查为 skip、未单独校验 gateway token；成本依赖 `model.pricing`，未配置时为 0；审计 best-effort，磁盘满时可能丢失。下一步 M2-10。

#### M2-10 M2 集成、Soak 与 MVP 门禁

- [x] 状态：done
- 依赖：M2-01..M2-09
- 设计依据：design.md §24 Phase 2
- 内容：
  - 72 小时 soak：serve + Telegram + cron + 定期对话；监控内存/goroutine/DB 大小。
  - 故障注入：断网、provider 429、Telegram 重试、kill -9、磁盘满。
  - MVP demo 脚本与文档。
- 产出：MVP demo + soak 报告 + 已知问题清单。
- 验收：
  - 7×24 常驻无崩溃/泄漏。
  - Telegram 端到端可用。
  - cron 连续运行稳定。
  - 子 Agent 并行不污染父上下文。
  - `make check` 全绿。
- 预估：1.5d
- 完成备注：`cmd/shelton/m2_demo_test.go` 新增 `TestM2MVPDemo`：真实二进制 + 脚本化 OpenAI-compatible provider + 回环 webhook，覆盖 serve/local API/`write_file`/一次性 `cronjob`/HMAC 入站与签名回调/`/healthz`/SIGINT，退出后离线校验 `usage --json`、`cron runs`、`doctor --json` 与每日审计 JSONL；`cmd/shelton/m2_soak_test.go` 新增 opt-in `TestM2ServeSoak`：真实 serve + 可配 workers/interval + `every 1m` cron，采样 `/proc` RSS/线程/FD、SQLite/WAL 与 `/healthz` runtime goroutine gauge，断言健康、预热后资源趋势、每 turn DB 增长、SIGTERM 0、WAL checkpoint、usage≥turn 与 cron 无失败，可写 JSON 报告；新增 `make soak`/`scripts/soak.sh`、`make mvp-demo`/`scripts/mvp-demo.sh`；`internal/app/m2_gate_test.go` 覆盖 provider 429、连接中断后恢复、并行子 Agent 隔离与审计写失败 best-effort；`/healthz` 新增 runtime goroutine gauge（`localapi.Client.HealthReport`）；doctor 磁盘检查支持注入 free-space probe；修复 `openai_chat` 在 cancel request context 后分类传输错误导致断网误报 `canceled` 的 bug；新增 `docs/m2-mvp-demo.md`、`docs/m2-soak-report.md`。已执行 10 分钟缩放 soak（3 workers/1s、1783 turns、0 失败、1793 usage calls、10 cron runs、退出后 WAL 0、RSS 27.1 MiB/goroutines 23/FD 17）；`make check`、未缓存 test+race、五平台交叉编译与 `make mvp-demo` 通过。偏差：未执行字面 72h soak（环境限制；harness 与 72h 命令已就绪），真实 Telegram 端到端仍为发布前手工门禁；soak 不驱动 gateway。下一步 M3-01。

**M2 门禁 = MVP 达成**（自动化验收与 10 分钟缩放 soak 通过；72h soak 与真实 Telegram 端到端为发布前门禁，完成前不得宣布 MVP 发布）。之后进入 M3 强化。

---

### M3：强化与扩展（Phase 3）

**目标**：不可信任务可隔离；成本/缓存可观测；技能可安全导入；提供 Web Dashboard 与 Curator。

#### M3-01 Docker 执行后端

- [x] 状态：done（2026-12-01）
- 依赖：M1-03
- 设计依据：design.md §12.4、§17.4
- 内容：
  - 单容器持久生命周期；`docker exec` 路由 terminal/file/process。
  - 加固：read-only root、cap-drop ALL、no-new-privileges、pids limit、workspace 卷、默认无网络。
  - 容器内跳过宿主审批（容器是边界）；硬黑名单仍保留。
  - 启动/清理/超时；资源限制。
- 产出：`internal/env/docker` + 集成测试（CI 无 Docker 时 skip）。
- 验收：容器内命令/文件工具正常；越权路径不可写；退出清理容器。
- 预估：2d
- 完成备注：新增 `internal/env/docker`：每个环境一个长生命周期加固容器（`--read-only`、`--cap-drop=ALL`、`--security-opt=no-new-privileges`、`--pids-limit=256`、`--init`、默认 `--network=none`、受限 tmpfs `/tmp`、workspace 以宿主绝对路径 bind mount、默认宿主 UID:GID）；terminal/process 经 `docker exec --workdir ... /bin/sh -c ...`，文件工具在 bind mount 宿主侧复用 `local.Local`（同一 `PathGuard`、原子写与错误分类）；`Start`/`Kill`、命令超时与取消、启动超时、`docker rm -f` 清理与幂等 `Close` 均已实现；容器后端跳过宿主审批但先执行硬黑名单。新增 `app.newExecutionEnvironment` 统一选择 local/docker，ssh 明确报 `INVALID_INPUT`；standalone chat/Runtime 共享一个环境，cron 每个 run、subagent 每个 child 各自创建并在结束时清理。配置校验 `terminal.docker.image`/`network` 并拒绝 0 字节/非法值；workspace 拒绝 `/`、`/proc`、`/sys`、`/dev`、`/etc`、`/run`、`/boot`、`/usr`、`/bin`、`/sbin`、`/lib`、`/lib64`、`/var/lib/docker`、`/var/lib/containerd` 等系统目录，同时对配置路径与符号链接解析结果检查（覆盖 macOS `/etc`→`/private/etc`、`/var`→`/private/var` 别名），白名单 env 以不带值的 `--env NAME` 传递以避免密钥进入 argv；fake Docker CLI 测试覆盖加固参数、exec cwd/env、退出码/超时/取消/daemon 错误、后台 kill、文件边界、启动失败清理与立即退出，app 测试覆盖 Runtime 启动/关闭与 cron 脚本清理；真实 Docker 集成测试覆盖 pwd、双向文件可见、绝对路径、越权拒绝、只读 root、`/tmp` 可写、`NoNewPrivs`、无网络、后台 kill 与容器删除，CLI/daemon/镜像缺失时 skip；新增 `docs/m3-docker-backend.md`。`make check`、未缓存 race 与五平台交叉编译通过；本机无 Docker，真实集成测试未执行。偏差：文件操作按 design 的 Environment 契约走 workspace bind mount 宿主侧，而非逐文件 `docker exec`（为复用 PathGuard/原子写/错误分类）；容器按 Runtime/cron run/subagent 分别创建，而非整个 profile 共享一个；Windows 宿主明确拒绝 Docker 后端。下一步 M3-02。

#### M3-02 SSH 执行后端

- [x] 状态：done（2026-12-02）
- 依赖：M1-03
- 设计依据：design.md §12.4
- 内容：
  - SSH 连接/复用；Exec/ReadFile/WriteFile；known_hosts；密钥路径。
  - 超时/取消；输出限制；错误分类。
- 产出：`internal/env/ssh` + 测试（可用本地 sshd 或 mock）。
- 验收：远端命令/文件工具工作；连接失败有清晰错误；不记录私钥内容。
- 预估：1.5d
- 完成备注：新增 `internal/env/ssh`：使用系统 OpenSSH，单 multiplex master（`-M -N -S` 私有 control socket，`ssh -O check/exit` 启动与清理），后续 Exec/Start/文件操作复用连接；固定 `BatchMode=yes`、`StrictHostKeyChecking=yes`、`ConnectTimeout=15`、`ServerAliveInterval=30`、`IdentitiesOnly=yes`，支持 `known_hosts` 与私钥路径但从不读取/记录私钥内容；连接失败、认证/主机密钥/control socket 错误（exit 255）映射 `UNAVAILABLE`。远端 workspace 必须为绝对已存在目录，握手用 `realpath -e` 解析并拒绝 `/`、系统目录（含 `/proc`、`/sys`、`/etc`、`/usr`、`/var/lib/docker` 等）及 `$HOME/.ssh`、`$HOME/.shelton`、`/etc` 内的路径。文件工具通过远程 POSIX 辅助脚本执行：`realpath` resolve + workspace containment + 保护路径检查（125/126）、有界读取（默认 8 MiB，offset/limit）、`mktemp`+`chmod`+`mv` 原子写、GNU/BSD `stat`、`find -print0` + 本地 `path.Match` 的 Glob（1000 条）与逐文件取回 + 本地 Go regexp 的 Grep（候选 5000/单文件 1 MiB/结果上限）；固定退出码映射 `FILE_NOT_FOUND`/`FILE_TOO_LARGE`/`SECURITY`/`TOOL_ERROR`/`UNAVAILABLE`。命令超时与 ctx 取消杀死本地 ssh 客户端进程组，输出按字节有界；`Start` 后台句柄同样回收。SSH 后端保留宿主审批与硬黑名单（`containerBackend=false`），忽略并警告 `terminal.env_passthrough`；`app.newExecutionEnvironment` 接入 ssh，cron/subagent 各自创建并清理。配置新增 `terminal.ssh.port/known_hosts/workspace` 校验与 `config check` warning。fake ssh CLI 测试覆盖生命周期/参数/cwd/退出码/超时/取消/后台 kill/连接失败/非法选项/系统目录/文件读写/大小限制/offset/逃逸/保护路径/含空格与引号路径/Glob/Grep/文件操作取消；真实 SSH 集成测试通过 `SHELTON_SSH_TEST_*` opt-in，缺省 skip；新增 `docs/m3-ssh-backend.md`。`make check`、未缓存 race 与五平台交叉编译通过；本机无可用 sshd，真实集成测试未执行。偏差/限制：文件操作不是 SFTP 而是远程 shell 辅助脚本，要求远端有 POSIX shell 与 `realpath`/`find`/`head`/`tail`/`stat`/`mktemp` 等工具；Glob/Grep 候选按 `find` 前 5000 个文件截断；Grep 为逐文件 SSH 往返；不转发环境变量；远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离；cron workdir 仍按本地解析；杀死本地 ssh 客户端不保证同步终止远端进程。下一步 M3-03。

#### M3-03 Anthropic Messages Adapter

- [x] 状态：done（2026-12-02）
- 依赖：M0-07
- 设计依据：design.md §6.1、§7.3
- 内容：
  - Messages API：system blocks、tool_use/tool_result、thinking 块与签名保留。
  - `cache_control` 断点；usage 缓存字段。
  - 流式 SSE；错误分类；契约测试 fixture。
- 产出：`internal/provider/anthropic` + 测试。
- 验收：多轮工具调用与 thinking 可重放；缓存断点不超限；流式解析正确。
- 预估：2d
- 完成备注：新增 `internal/provider/anthropic`：raw HTTP Messages adapter（`x-api-key`、`anthropic-version: 2023-06-01`、`X-Client-Request-Id`，base URL 支持裸域名、`/v1` 与完整 `/v1/messages`）；system 转为 text blocks，在最后一个 cacheable system block、最后一个 tool definition 与历史尾部各打一个 `cache_control`（每请求 3 个，API 上限 4，`cache_ttl` 配置 5m/1h，1h 直接写 `ttl`）；thinking/redacted_thinking 块按原始顺序持久化到 `Message.Extras["anthropic_thinking"]`，后续轮次优先重放，缺签名的 thinking 不重放；text/image/tool_use 按序转换，连续 tool 消息合并为一个 user 消息的多个 `tool_result` 并保留 `is_error`/artifact 文本；tool input 规范化要求 JSON object。响应与 SSE 共用 `assembleMessage`；SSE 处理 `message_start`/`content_block_start`/`thinking_delta`/`signature_delta`/`text_delta`/`input_json_delta`/`content_block_stop`/`message_delta`/`message_stop`/`ping`/`error`，文本与推理增量实时发出，工具调用在完整组装后按块顺序发出，usage 合并 `message_delta.output_tokens` 与 `message_start` 的 input/cache 字段；Anthropic usage 归一化为 InputTokens=非缓存+cache write+cache read、CacheRead/CacheWrite 为子集（匹配 `Pricing.Estimate`），支持嵌套 `cache_creation`/`cache_read` 明细。HTTP 状态与 SSE `error` 事件映射 `model.Error`（401/403/404/408/409/413/429/5xx、上下文超限标记、认证/权限/限流/超时/overloaded/invalid_request），错误与 SSE 文本显式移除 API key 后脱敏并截断到 400 rune。流在无可见文本/推理时失败则单次非流式回退；已有可见输出、调用方取消或超时则不回退。`openai_chat` 的 SSE scanner 复制为本地实现（16 MiB 事件上限），响应体总量受 `MaxResponseBytes`（默认 16 MiB）限制。factory 注册 `anthropic_messages`（仅 `openai_responses` 保持 unavailable），config 新增 `providers.<name>.cache_ttl` 并校验仅 anthropic_messages 且值为 5m/1h；`config.example.yaml` 与 README 更新。测试新增 golden 多轮请求（thinking+redacted 顺序、tool_result 合并、3 个断点及 1h TTL）、非流式响应 fixture（thinking/redacted/tool_use/cache usage）、SSE 契约 fixture（thinking/signature/text/tool input 增量与 usage 合并）、多工具调用、事件名回退、未知/错位/重复事件与截断流契约错误、error 事件可重试分类、HTTP 状态/上下文超限/密钥回显、端点解析/请求头/默认 max_tokens、非流式降级、可见输出后不降级、取消、图片 data URI/URL/本地路径拒绝、factory 注册与 cache_ttl 配置加载/校验。新增 `docs/m3-anthropic-adapter.md`。`make check`、未缓存 `go test -race -count=1` 与五平台交叉编译通过。偏差/限制：仅实现 Messages 文本/图片/tool_use 客户端路径，不支持 server tools、citations、files API、batches 与 prompt-cache 预热；内置模型目录未收录 Claude 模型，未收录模型使用 32k/8k 保守元数据；非流式回退只覆盖尚无可见输出的失败；1h TTL 是否被代理端点接受取决于上游。

#### M3-04 OpenAI Responses Adapter、Fallback 与 Credential Pool

- [x] 状态：done（2026-12-02）
- 依赖：M0-07
- 设计依据：design.md §6.2–§6.3
- 内容：
  - Responses API：input items、function_call、item id 保留。
  - fallback 链：429/5xx/auth/超时；熔断；记录实际 provider。
  - credential pool：多 key 轮换/冷却；不日志泄漏。
  - 辅助模型路由。
- 产出：`internal/provider/openai_responses` + router 强化 + 测试。
- 验收：主 provider 故障自动 fallback；key 轮换生效；usage/账单字段正确。
- 预估：2d
- 完成备注：新增 `internal/provider/openai_responses`：Responses API `/v1/responses`（base URL 支持裸域名、`/v1`、完整端点，复用 `net/http`，`store:false`、`X-Client-Request-Id`），system blocks 合并为 `instructions`，user/assistant/tool 映射为 input items（`input_text`/`input_image`、`output_text`、`function_call`、`function_call_output`），扁平的 function tools，`Request.CacheKey` → `prompt_cache_key`；assistant 输出 item id 写入 `Message.Extras["openai_responses_items"]`（`message_ids`、`function_call_ids`）并在后续轮次回放，损坏 extras 按无 id 重放；响应与 SSE 共用 `convertResponse`，支持 `response.output_text.delta`/`refusal.delta`/reasoning summary/text delta 与 `response.completed`/`incomplete`/`failed`/`error`；usage 归一化为 InputTokens（含 cached）、CacheRead 子集、Output、Reasoning；流在无可见输出前失败时单次非流式回退，已有输出/取消/超时不再回退；HTTP/SSE 错误分类并移除 API key 后脱敏。新增 `internal/provider/fallback.go`：按配置顺序构造 fallback 链，429/5xx retryable/auth/timeout/unavailable 可回退，非 retryable provider/context overflow/invalid/canceled 不回退；连续 3 次可回退失败熔断 60 秒（成功清零），全部熔断返回 `UNAVAILABLE`；切换后改写请求 model 并按目标 MaxOutputTokens 收敛上限，成功事件标注实际 provider/model/Info，可见输出后不再切换。新增 `internal/provider/pool.go`：多 key least-recently-failed + round-robin，401/403/429 轮换并冷却 60 秒，5xx/超时不换 key，全冷却返回 `UNAVAILABLE`；`String`/`GoString`/stats 不含 key。Router 新增 `SetFallbacks`/`ResolveChain` 与共享 `BreakerRegistry`；factory 注册 `openai_responses`，`api_key_env`（标量或列表）与 `keys` 多 key 自动包装为 pool，`model.fallbacks` 接线，`auxiliary.<task>` 通过 `ResolveChain` 独立解析；config 新增 `StringList`、`ProviderConfig.keys`、`AuxModelConfig.fallbacks` 及保留字段校验、字面量密钥 warning；Runner 新增 `SummaryTarget`，压缩摘要、成本与 `usage_events` 使用辅助目标（子会话继续主模型），Runtime/chat/cron/subagent 装配辅助目标。测试覆盖请求 item/id 回放、图片/data URI/本地路径、SSE 契约与终态、非流式降级、fallback 错误表/可见输出/熔断/上限收敛、key 轮换/冷却/恢复/round-robin/密钥隐藏、router 链、factory 注册与装配、配置校验，以及压缩使用辅助目标（主 provider 0 调用、usage/成本归属正确）。新增 `docs/m3-responses-fallback.md`；`config.example.yaml`、README 与 CLAUDE.md 更新。`make check`、未缓存 `go test -race -count=1` 与五平台交叉编译通过。偏差/限制：fallback 不改变会话默认模型；熔断与 key 冷却仅进程内；无指数退避重试；辅助路由目前仅接入压缩；Responses 不实现 server tools/remote MCP/files/background/stored responses，`prompt_cache_key` 由调用方提供。下一步 M3-05。

#### M3-05 Web Dashboard

- [x] 状态：done（2026-12-02）
- 依赖：M2-01、M2-09
- 设计依据：design.md §2.2、§19
- 内容：
  - 静态资源 embed；仅本地监听/Unix socket + token。
  - 页面：会话列表/详情、记忆、技能、cron、配置（只读/安全字段）、日志、用量、健康。
  - SSE 实时事件；操作需确认；CSRF/同源保护。
- 产出：`web/` + `internal/dashboard` + e2e 测试。
- 验收：本地可打开；无 token 拒绝；不显示密钥；操作有审计。
- 预估：3d
- 完成备注：新增 `web/`（`embed.go` + `static/index.html`、`app.js`、`style.css`）与 `internal/dashboard`：单个 `go:embed` 二进制内的静态外壳，挂载于 local API 监听器的 `/dashboard/`；`/local/dashboard/` 数据 API 继续走 localapi bearer 认证（无 token/错误 token 返回 401），提供 sessions（含绑定 key）、有界 transcript（最新 500 条，`RecentMessages` SQL 限界）、memory、skills、cron/runs、secret-free config、审计日志与 usage（since/until/session/model）；`/dashboard/` 外壳刻意公开且不含数据，便于浏览器先加载再提交 token。Dashboard 不直接打开 SQLite：`dashboard.Data` 由 `app.Runtime` 实现，复用 Store/memory/skill/cron service。前端使用 `sessionStorage` 保存 token、`fetch` 手动解析 `/local/events?session=` SSE（`EventSource` 不能带 Authorization），DOM 全部通过 `textContent`/节点构建，配置不含 `api_key`/`keys` 值，transcript/技能/cron 输出先脱敏截断。cron pause/resume/run 必须同时通过 `X-Shelton-Dashboard: 1`、同源 `Sec-Fetch-Site`/`Origin` 与 `{"confirm":true}`，成功后写 `dashboard.action` JSONL 审计，失败也记录脱敏原因。新增静态资源/CSP、API 限界与错误映射、CSRF 组合、无 token/错误 token、密钥不外泄、cron 确认与审计、usage 解析、store `ListSessions`/`RecentMessages`/`ActiveSessionKey` 测试；新增 `docs/m3-dashboard.md`，README、`config.example.yaml`、CLAUDE.md 同步。`make check`、未缓存 `go test -race -count=1`、五平台交叉编译通过。偏差/限制：只有 cron 三种操作可写；记忆/技能/配置/会话只读；日志页只读最新每日审计文件；浏览器访问需回环 TCP（Unix socket 仅 CLI/curl）；无多用户/RBAC、分页或全文搜索 UI；下一步 M3-06。

#### M3-06 Skills Hub 导入与 Bundles

- [x] 状态：done
- 依赖：M1-08
- 设计依据：design.md §11.7、§11.4
- 内容：
  - 导入：URL/GitHub/官方；quarantine、扫描、哈希、lock.json、审计。
  - 只复制被引用支持文件；路径校验。
  - Bundles YAML：多技能加载、缺失跳过、命令冲突规则。
  - CLI `shelton skills ...`。
- 产出：`internal/skill/hub` + 测试。
- 验收：恶意技能被拦截；lock 可复现；bundle 调用不破坏缓存。
- 预估：2d
- 完成备注：新增 `internal/skill/hub`（`hub.go`、`install.go`、`fetch.go`、`lock.go`、`audit.go` 与三平台文件锁）：支持 `https://…/SKILL.md`、`github:owner/repo/path[@ref]`、`owner/repo/path[@ref]`、GitHub `tree`/`blob` URL 与 `official/<name>`；每次导入先写 `install.started` 审计并在 `skills/.hub/quarantine/<UTC>-<hex>` 暂存，失败保留 quarantine 并写 `install.rejected`，成功才原子 `rename` 到 `skills/<category>/<name>` 并写 `install.completed`。GitHub 从 codeload 下载 tar.gz（压缩 32 MiB/条目 5000/解包 16 MiB/200 文件上限，拒绝绝对路径、`..`、符号链接与非普通文件），URL 仅接受 `.md`（1 MiB、拒绝 HTML）；官方目录从二进制 `go:embed` 的 `skills/official` 解析。只复制正文显式引用的 `references/`、`templates/`、`scripts/`、`examples/`、`assets/` 文件/目录，忽略 URL/绝对路径/穿越引用，缺失引用列入 `missing_references`；每个待安装文件都做 UTF-8、单文件 1 MiB/总计 16 MiB 与 `security.ScanSkill`（注入/凭据/隐藏字符）扫描。安装前做本地/外部同名冲突检查，`--force` 仅在本地替换时可用（外部目录只读），旧目录先移动到 `.hub/replaced-*` 再恢复/清理。`lock.json`（`0600`、flock/独占句柄串行化、临时文件 + fsync + rename）记录来源、每文件 SHA256 与排序 `(path, sha256)` 的确定性 tree hash、扫描器版本与安装时间；`verify` 重新计算并报告 missing/extra/modified，漂移退出码 1。默认 HTTP client 在拨号时拒绝 loopback/私网/link-local/multicast/unspecified 地址（覆盖重定向与 DNS rebinding，仅测试可 `AllowPrivateHosts` 关闭），重定向最多 5 次且仅 http/https；lock/审计中的来源去除 userinfo/query/fragment 并脱敏。新增 `internal/skill/bundle.go`：`skill-bundles/*.yaml` 严格解析（64 KiB、128 bundles、32 skills、8000 rune instruction 上限，拒绝未知字段/控制字符/路径分隔符），bundle 是别名不复制技能；`skill.Manager` 新增 `BundleDir`、bundle 优先于同名技能的 `Command` 解析与 `ListAll`，缺失技能跳过并在展开消息中列出；展开只改 user 消息，system prompt 字节不变。新增 `shelton skills list|install|lock|verify|bundle list|show|create|delete`（`--json`、`--ref`、`--category`、`--force`，verify 漂移退出 1），`internal/app/skills.go` 为 CLI 组装配置/目录/Hub/Manager，不获取 profile 锁；新增 `skills/official/skill-authoring` starter skill 与 `skills/embed.go`。测试覆盖来源解析、恶意技能拦截、穿越/逃逸忽略、SSRF 默认拒绝与测试旁路、GitHub 只复制引用文件、确定性 hash、force/外部冲突、官方目录安装、lock 漂移检测、URL query 净化、超限响应、取消，以及 CLI 安装/lock/verify/bundle 全流程、bundle 缺失技能与同名优先级、system prompt 字节稳定；新增 `docs/m3-skills-hub.md`。`make check`、未缓存 `go test -race -count=1`、五平台交叉编译通过。偏差/限制：URL 只支持单个 `SKILL.md`；GitHub 仅 codeload tar.gz，不支持私有仓库/LFS/submodule；只复制正文显式出现的支持文件；官方目录仅内嵌一个 starter skill；无自动更新/签名元数据校验；bundle 只影响 user 消息，不进入 L0 索引/工具集。下一步 M3-07。

#### M3-07 Memory/Skill Curator

- [x] 状态：done（2026-12-02）
- 依赖：M1-07、M1-08
- 设计依据：design.md §10.7、§11.8
- 内容：
  - 使用统计（技能调用、成功率、token）；staleness 标记。
  - 空闲/会话结束触发辅助模型审查；生成建议；默认不自动应用。
  - 审计与回滚；`shelton curator` 命令。
- 产出：`internal/curator` + 测试。
- 验收：建议不覆盖用户内容；自动应用需显式开启；审计可追溯。
- 预估：1.5d
- 完成备注：新增 `internal/curator`，状态放在 `<home>/curator/`（`usage.json`、`suggestions.json`、`audit.jsonl`、`state.lock`；目录 `0700`/文件 `0600`，原子写，Unix flock/Windows 独占句柄/其它 O_EXCL 跨进程锁），不新增 SQLite 表，`serve` 运行时 CLI 亦可安全读写。`skill.Manager` 新增可选 `UsageSink`，在锁外记录 `View`、`Command` 与 bundle 的加载成功/失败及 `ctxmgr` 估算 token（bundle 均分、缺失技能不记录）；`curator.Recorder` 内存累加，审查前、`serve` 关闭与 `chat` 退出时 flush。确定性审查：`MEMORY.md`/`USER.md` 使用率 ≥85% 生成 `memory_usage`；本地非只读技能 30 天未使用或 `Loads >= 4 && Failures*2 >= Loads` 生成 `skill_stale`；相同 fingerprint 的 pending 去重，每 key 最多 3 条、总量 200（pending 不裁剪）。可选模型审查经 `auxiliary.curator`：读取最近 40 条 user/assistant 消息（单条 2000 rune、总计 30k），严格 JSON、最多 8 条、仅 `memory_add/replace/remove`；候选逐条经 `security.ScanMemory`，`remove`/`replace` 必须精确匹配现有条目，重复/非法/超长候选丢弃，模型失败只记 `ModelError` 与审计。建议生命周期 `pending → applied/dismissed`、`applied → rolled_back`；apply 前保存完整 entries 快照，状态写入失败会恢复记忆；rollback 用 `memory.Manager.Restore` 原样恢复（包括应用前为空的文件）。`memory.auto_curate` 仅自动应用 ≤500 rune 的 `memory_add`，从不 replace/remove，仍写快照与 `auto=true` 审计。`audit.jsonl` 记录 `suggestion.created/applied/apply_failed/dismissed/rolled_back`、`review.completed/model_failed`，detail 单行化截断，best-effort。`shelton curator status|suggestions|review|apply|dismiss|rollback|audit`（`--json`/`--all`/`--session`/`--limit`，退出码 0/1/2，CLI 不取 profile 锁，transcript 只读 WAL 懒打开）；`shelton serve` 在成功 turn 后 2 分钟防抖空闲审查（最后活跃 session、2 分钟超时、关闭可取消），`chat` 只记录用量。新增 `docs/m3-curator.md` 与 config 示例注释；测试覆盖 store 锁/原子写/损坏状态/去重/裁剪、确定性分析、apply/rollback 精确恢复（含空快照回归）、模型候选过滤、auto_curate 边界、审计顺序、CLI 全流程与错误退出、技能 sink 不持锁与用量记录；`make check`、未缓存 race、五平台交叉编译通过。偏差/限制：模型审查仅最近 40 条消息、需 `--session` 或最近成功 turn；子 Agent/cron 的技能管理器不写父用量；技能建议只提示不修改 `SKILL.md`；审计不轮转、只读尾部 8 MiB。下一步 M3-08。

#### M3-08 Checkpoint / Rollback

- [x] 状态：done（2026-12-02）
- 依赖：M1-04
- 设计依据：design.md §17.5
- 内容：
  - shadow git 仓库记录写文件/终端修改前快照；排除敏感/大文件。
  - 回滚命令与审计；会话级/文件级。
  - 与审批结合：高风险写入前自动 checkpoint。
- 产出：`internal/checkpoint` + 测试。
- 验收：回滚可恢复文件；不记录 `.env`；大仓库有配额。
- 预估：1.5d
- 完成备注：新增 `internal/checkpoint`，每个规范化 workspace 使用 `<home>/checkpoints/<sha256-8>/` 独立状态目录（`repo.git`、`state.json`、`audit.jsonl`、`state.lock`；`0700`/`0600`，不新增 SQLite 表）。bare shadow 仓库使用 root commit + `refs/checkpoints/<commit>`，显式 `--git-dir/--work-tree`，隔离全局/系统 git 配置、hooks 与 attributes，git 子进程只继承白名单环境（不透传进程密钥）；扫描普通文件与符号链接（深度/文件数 50k/候选总字节受控），`hash-object -w --no-filters`（换行路径逐文件、符号链接用 `--stdin`）→ 临时 index `update-index -z --index-info` → `write-tree` → `commit-tree`。`Begin` 在受保护操作前快照，`Finish` 对文件工具记录调用方路径、对 terminal 重扫后 `diff-tree -r --name-only -z --no-renames` 发现任意 shell 改动，`Abort` 记录空路径；内置排除 `.env*`、密钥/证书/凭据、`.ssh/.gnupg`、`.git/.hg/.svn/.shelton`、依赖/构建/缓存目录与 `.shelton-*` 临时文件，超过 `max_file_bytes` 的文件跳过且不会进入 `Paths`。`checkpoint.enabled` 默认 false，校验单文件/仓库/数量边界、排除 glob、重复项与 `terminal.backend=ssh` 互斥；配额按数量删除最旧已关闭记录、按 `git count-objects -v` 大小批量删除并 `gc --prune=now`，先写 state 再删 ref，开放式记录不自动删除，被裁剪记录所属 session 会被标记且之后 `rollback-session` 返回 `CONFLICT`（fail-closed）；`state.lock` 串行跨进程 Begin/Finish/prune/gc/审计，读不加锁依赖保留 ref。回滚按路径恢复或删除新建文件，逐级符号链接 containment、拒绝目录替换、拒绝绝对/逃逸符号链接（含 Windows rooted/反斜杠/盘符相对目标）、原子临时文件+rename、保留权限位、单 blob 64 MiB、单次 5000 路径；开放式记录必须显式 `--path`，会话级取最早 checkpoint 并汇总该 session 已完成记录的路径（存在开放式记录时标记 `Incomplete`）。`write_file`/`patch`/前台 `terminal` 在审批后、执行前创建 checkpoint，快照失败 fail-closed；后台 terminal 明确不覆盖。`shelton checkpoint list|rollback|rollback-session|audit` 支持 `--json`/`--path`/`--session`/`--limit`/`--workspace`，退出码 0/1/2，不取 profile 锁；`app` 在 chat/serve、cron workdir 与 subagent workspace 组装 manager。新增 `docs/m3-checkpoint.md`、config 示例注释与 CLI 帮助；测试覆盖恢复/新建文件删除/符号链接/敏感与大文件排除/5 MiB 文件回滚（修复 `cat-file` 输出上限）/配额裁剪/会话回滚/路径逃逸与目录替换/开放式记录/审计尾部/并发串行/workspace key、文件与 terminal 工具集成、配置校验、CLI 全流程；`make check`、未缓存 race、五平台交叉编译通过。限制：后台 terminal、MCP/脚本/手工修改不覆盖；崩溃遗留开放式记录只能显式路径回滚；空目录、权限位（除可执行位）、mtime、xattr 不记录；配额可能删除旧 session 最早记录；压缩产生的新 session 段需分别回滚；SSH 后端不可用；依赖系统 `git`。

#### M3-09 M3 集成与门禁

- [x] 状态：done
- 依赖：M3-01..M3-08
- 设计依据：design.md §24 Phase 3
- 内容：
  - 容器内不可信任务 demo；provider fallback 演示；Dashboard 演示；技能导入安全演示。
  - 性能/成本对比（缓存命中、压缩前后 token）。
- 产出：M3 demo + 报告。
- 验收：不可信任务在容器中运行；缓存/成本可观测；导入技能可审计。
- 预估：1d
- 完成备注：新增 `cmd/shelton/m3_demo_test.go`，`TestM3GateDemo` 构建真实二进制并以回环 TCP `serve` 驱动完整门禁：fake `docker` CLI 复现加固容器启动（`--read-only`/`cap-drop=ALL`/`no-new-privileges`/`pids-limit`/`--network none`/bind mount/宿主 UID）与 `docker exec`，模型脚本在容器内写入 `untrusted.txt`；主 provider 每次 429、备份 provider 服务全部 3 次调用且 usage `by_model` 只有实际模型；每次调用报告 1000 输入（含 800 缓存读）/100 输出，usage 记录 cache read 2400、成本 `$0.007020`（无缓存同 token `$0.013500`，低 48%）；`/dashboard/` 无 token 200，`/local/dashboard/` 无 token 401、有 bearer 200，config 响应不含 key；`skills install official/meta/skill-authoring` 成功并校验 lock SHA256/scan/`skills verify`，回环 HTTP 导入在 dial 前拒绝（0 请求）、退出码 1、审计 `install.rejected`；全局审计含 session/turn/tool.call terminal 且无 key；checkpoint 找到含 `untrusted.txt` 的 terminal 快照，`rollback --json` 删除该文件；SIGINT 退出码 0。`TestM3CompactionTokenEstimate` 记录 20040→7887 token（-60.6%，40 中间/20 保护尾部/摘要 1207）。新增 `scripts/m3-gate.sh`、`make m3-gate` 与 `docs/m3-gate-report.md`；测试覆盖验收三项与 fallback/dashboard/checkpoint 补充项，`go test -race -run '^TestM3' ./cmd/shelton` 通过。偏差/发布门禁：本机无 Docker CLI/daemon，fake CLI 只验证参数与调用路径，`TestDockerEnvironmentIntegration` 仍 skip，真实容器隔离须在带 Docker 的主机复跑 `make m3-gate`；缓存/fallback 与压缩为脚本化 provider/确定性估算，未消耗真实 API；`make check`、未缓存 race 与五平台交叉编译通过。

---

### M4：打磨与发布（Phase 4）

**目标**：干净机器 5 分钟安装并首次对话；升级/备份/恢复流程可用；发布 v1.0。

#### M4-01 跨平台构建与打包

- [x] 状态：done（2026-12-02）
- 依赖：M3-09
- 设计依据：design.md §24 Phase 4
- 内容：
  - Linux amd64/arm64、macOS amd64/arm64、Windows（尽力）；CGO off。
  - 版本注入（git commit/version/date）；`shelton version`。
  - 构建产物 + SHA256；可选签名；Docker 镜像。
  - Windows 限制文档（进程组/PTY/WSL）。
- 产出：release pipeline + 产物。
- 验收：每个平台二进制可启动并完成最小对话（Windows 至少 WSL 验证）。
- 预估：1.5d
- 完成备注：新增 `scripts/release.sh`：以 `CGO_ENABLED=0` 交叉编译 linux/darwin amd64+arm64 与 windows/amd64，`-trimpath -buildvcs=false` 与 `-s -w -X main.version/commit/date` 注入版本；Unix 生成确定性 `tar.gz`（`--sort=name`/固定 mtime/`gzip -n`），Windows 生成 zip（`zip` 或 python3 回退），输出 `SHA256SUMS` 并自检；`--sign` 用 GPG 生成 `SHA256SUMS.asc`（`GPG_KEY` 可指定 key），`--docker` 构建镜像。重复运行同一 commit/日期得到完全相同的五个校验和。新增 `TestReleaseSmoke`：按发布参数构建当前平台二进制，断言 `shelton version` 的 version/commit/date/OS/arch，并驱动回环 fake OpenAI provider 完成一次 `chat -q` 最小对话与 `state.db` 落盘；Linux 本机通过（`state.db` 221184 bytes）。`cmd/shelton/main.go` 嵌入 `time/tzdata`，保证 Windows/distroless 的 IANA cron 时区可用；Makefile 新增 `release`/`release-sign`/`release-smoke`/`docker`，`build` 加 `-buildvcs=false`。新增 `Dockerfile`（golang:1.25-bookworm → distroless/static-debian12:nonroot，`/data` 卷）与 `.dockerignore`。CI 新增 `package`（五归档 + checksum 断言）和 `smoke`（Ubuntu/macOS 必过、Windows best-effort）job；新增 `.github/workflows/release.yml`（`v*` tag → `make check` → GitHub Release 上传 → GHCR 镜像）。新增 `docs/release.md` 与 `docs/windows.md`（原生进程组/PTY/Unix socket/路径/权限/Docker/SSH/时区限制与 WSL2 安装验收步骤），README 增加发布构建章节。验证：macOS/Windows 测试二进制交叉编译通过；五平台二进制格式确认（ELF/Mach-O/PE32+）；GPG 临时密钥端到端签名验证通过。偏差/发布门禁：本机无 Wine/qemu/macOS/Windows/WSL 与 Docker daemon，非 Linux 平台只完成交叉编译与 CI 配置，运行时验收依赖 GitHub macOS/Windows runner（Windows best-effort）或人工 WSL；Docker 镜像未在本机构建/运行。`make check`、未缓存 race 与五平台交叉编译通过。下一步 M4-02。

#### M4-02 安装与常驻部署

- [x] 状态：done（2026-12-02）
- 依赖：M4-01
- 设计依据：design.md §2.2
- 内容：
  - 安装脚本（curl/下载/校验）；`shelton doctor` 首次检查。
  - systemd unit、launchd plist、Docker Compose 示例。
  - 升级/备份/恢复文档与命令。
- 产出：`scripts/`、`deploy/`、文档。
- 备注（2026-11-29）：根目录 `install.sh` 已提前提供从源码 checkout 安装 CLI：默认 `make build`，也支持 `--binary`/`--no-build`；创建 `0700` profile 与 `0600` config/.env，不覆盖已有文件，不安装或启动服务。curl 下载/校验安装、systemd/launchd/Compose 示例与升级/备份/恢复文档仍待本任务完成。
- 完成备注：`install.sh` 新增 release 下载安装（`--version`/`latest`/`--base-url`/`--archive`），只接受 HTTPS 或 `file://`，用 `SHA256SUMS` 或 `--sha256` 校验，归档成员白名单仅允许 `shelton`/`config.example.yaml`/`.env.example` 且拒绝符号链接与路径穿越；创建 `0700` profile 子目录与 `0600` 配置，保留已有 `config.yaml`/`.env`，安装后运行 `version`、`config check` 与首次 `doctor`。`scripts/release.sh` 把两个模板加入 Unix/Windows 归档，release workflow 上传 `install.sh`。新增 `internal/store/sqlite/backup.go`、`internal/app/backup.go` 与 `shelton backup|restore`：`VACUUM INTO` 一致性快照 + `manifest.json`，归档仅含 `state.db`、`config.yaml`、`SOUL.md`、`memories/`、`skills/`、`skill-bundles/`，显式排除 `.env`、checkpoint、artifacts、logs、gateway、run、curator 与 SQLite sidecar；恢复在写入 profile 前校验成员路径、manifest/schema 版本与 SQLite 完整性，现有托管数据移到 `<home>/backups/pre-restore-<UTC>/`，要求 `--yes`，备份/恢复均持有 profile 锁（离线）。新增 `deploy/systemd/shelton.service`（用户服务、`Restart=on-failure`、`TimeoutStopSec=45`、`UMask=0077`）、`deploy/launchd/com.shelton.agent.plist`（`SuccessfulExit=false`）、`deploy/docker-compose.yml`（只读根、cap-drop、no-new-privileges、tmpfs、无端口、`/data` 卷）与 `docs/deploy.md`（安装、首次检查、服务管理、升级、备份/恢复、故障排查、发布门禁）。新增 `scripts/deploy-smoke.sh`/`make deploy-smoke`：校验部署资产、安装脚本拒绝篡改归档、`file://` release 下载安装、profile 权限 0700/0600、`doctor`、`systemd-run --user` 启动 `serve` 后 SIGKILL 主进程并确认 systemd 以新 PID 重启、备份与恢复；本机 Linux/amd64 结果为 `deploy-smoke: PASS`，SIGKILL 后成功重启（如 pid 616120→616170）。验证：`make check`、未缓存 race、五平台交叉编译与五归档 `sha256sum -c` 通过；发布归档解包运行、GPG 临时密钥签名保持通过。偏差/发布门禁：本机无 Docker daemon、macOS、Windows 与干净 VM，真实 systemd unit reboot、launchd bootstrap、Compose 运行、干净 VM curl 安装与 Windows 原生服务安装需发布前人工执行（Windows 原生服务仍未实现，推荐 WSL2）；下一步 M4-03。
- 验收：干净容器/VM 按文档安装成功；systemd 重启自动恢复。
- 预估：1.5d

#### M4-03 用户与开发者文档

- [x] done (2026-12-02)
- 依赖：M3-09
- 设计依据：design.md §24 Phase 4
- 内容：
  - 快速开始、配置参考、provider 配置、工具、记忆、技能、gateway、cron、安全、FAQ。
  - 从 Hermes/Claude Code 迁移说明（上下文文件、skills、memory）。
  - 故障排查：锁、DB、provider 429、Telegram、权限。
- 产出：`docs/` + README 完整版。
- 验收：新用户按 README 可完成首次对话；常见错误有排查条目。
- 预估：2d
- 完成备注（2026-12-02）：新增 `docs/getting-started.md`、`configuration.md`、
  `providers.md`、`tools.md`、`memory.md`、`skills.md`、`automation.md`、
  `gateways.md`、`security.md`、`troubleshooting.md`、`faq.md`、`migration.md`、
  `development.md`、`testing.md`、`limitations.md` 与 `docs/README.md` 索引；
  重写 `README.md`（简洁状态、5 分钟快速开始、命令表、文档导航、安全默认值、
  开发/测试入口）和 `ARCH.md`（更新到 M4-02 的当前架构速览）。内容以实际
  config/CLI/包行为为准，明确标注未强制 loopback、预算不硬停止、Dashboard 写
  边界、checkpoint/SSH 限制与发布前门禁；文档链接/代码围栏检查通过。验证：
  `make check`、Markdown 相对链接与代码围栏检查；偏差：文档为中文，代码标识符/
  日志/工具错误保持英文；下一步 M4-04。

#### M4-04 性能、稳定性与崩溃恢复演练

- [x] 状态：done（2026-12-02）
- 依赖：M4-01
- 设计依据：design.md §23、§4.3
- 内容：
  - 基准：启动、空闲内存、100 会话、压缩、搜索、工具并发。
  - 故障：kill -9、磁盘满、DB 损坏、provider 全挂、gateway 断网。
  - 修复达到目标的性能问题；记录已知限制。
- 产出：benchmark + 故障演练报告。
- 验收：空闲内存 < 80MB；无严重泄漏；恢复流程有效。
- 预估：2d
- 完成备注（2026-12-02）：新增 `internal/store/sqlite/m4_bench_test.go`
  （100 会话搜索 benchmark、200 次 append 延迟、`SQLITE_FULL` 恢复、损坏 DB
  fail-closed）、`internal/ctxmgr/m4_bench_test.go`（估算/压缩规划）与
  `cmd/shelton/m4_gate_test.go`（真实二进制冷启动/RSS/100 会话/8 并行工具、
  provider 全挂、webhook 回调断网、DB 损坏 + 备份恢复）；新增
  `scripts/m4-gate.sh` 与 `make m4-gate`（含既有 kill -9 测试和 60s soak）。
  实测：冷启动 42ms（目标 <300ms）、空闲 RSS 21.4 MiB（目标 <80MB）、100
  空闲会话 30.4 MiB/317 goroutines、8 个并行 `sleep 1` 工具 1.02s、SQLite
  append P50 0.41ms/P95 0.86ms（目标 <5ms）、搜索 ASCII/trigram/LIKE
  5.23/5.71/0.29ms、60s soak 120 turns/0 失败、WAL 0；所有故障演练通过，
  未发现需要修复的生产代码性能问题。已知限制：运行时 session actor 无
  LRU/空闲淘汰（设计 LRU 128/45 分钟未实现），内存随不同 key 数增长
  （100 key 约 +9 MiB）；磁盘满用 SQLite 页数限制模拟；Telegram 断网与 72h
  soak 仍为发布门禁。验证：`make m4-gate` PASS、`make check`、Markdown
  链接/围栏检查；报告见 `docs/m4-perf-report.md`；下一步 M4-05。

#### M4-05 v1.0 发布清单

- [x] 状态：done（2026-12-02）
- 依赖：M4-01..M4-04
- 设计依据：design.md §24 Phase 4
- 内容：
  - 版本号、CHANGELOG、LICENSE（用户确认）、SECURITY.md。
  - 检查所有 P0 缺陷关闭；P1 有记录。
  - 干净环境安装测试；升级测试；备份/恢复测试。
  - 发布公告与已知限制。
- 产出：v1.0 release。
- 验收：发布清单全部勾选；无已知 P0；安装/升级/恢复验证通过。
- 预估：1d
- 完成备注（2026-12-02）：新增 `CHANGELOG.md`（1.0.0 条目）、`SECURITY.md`
  （支持版本、GitHub 私密报告、范围与安全默认值）、
  `docs/release-notes-v1.0.0.md`、`docs/v1-release-checklist.md`
  （版本/材料、P0/P1、本机验证、发布日步骤、回滚）；同步 README/ARCH/
  docs 索引、release/testing/deploy/limitations/development 与 CLAUDE。
  LICENSE：用户 2026-12-02 明确确认不添加（保留所有权利），发布归档也不含
  LICENSE。新增 `scripts/upgrade-smoke.sh` 与 `make upgrade-smoke`：安装合成
  上一版本后通过 `install.sh` 升级到 v1.0.0，逐字节校验 `config.yaml`/
  `.env`/`memories/MEMORY.md` 保留、权限仍为 0600、`doctor` 通过，并执行
  升级后的备份/恢复。验证：`make check`；`make release VERSION=v1.0.0`
  五平台归档 + `sha256sum -c`；`make release-smoke`；
  `DEPLOY_SMOKE_VERSION=v1.0.0 make deploy-smoke` PASS（干净 profile 安装、
  错误 checksum 拒绝、systemd SIGKILL 重启、备份恢复）；
  `UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke` PASS；Markdown
  链接/围栏检查 0 错误。P0：0 个已知未关闭问题；P1 记录在
  `docs/limitations.md`；Go 代码无 TODO/FIXME。偏差：tag/push、GitHub
  Release/GHCR、macOS/Windows/WSL、真实 Docker/SSH/Telegram、干净 VM、
  真实 systemd reboot、72h soak 与离机加密备份仍需维护者在发布日按
  `docs/v1-release-checklist.md` 第 4 节执行；本机已完成全部可自动化的
  安装/升级/恢复门禁。

---

### M5：Gateway Foundation（v1.1，v1.0 之后）

**版本定位**：v1.0 仍由 M3/M4 定义；M5 是 v1.0 发布之后的 v1.1“Gateway Foundation”。目标是把 Gateway 从“消息平台适配层”提升为统一控制面，让 CLI、attach、Local API、Telegram、Webhook、cron 与 subagent 共享同一条准入、路由、执行和投递路径。ACP 与 Web Dashboard 的 Gateway 化属于 v1.2，不在本阶段。

**目标**：

- 所有入口产生统一 `Envelope`，携带经过验证的 `Principal`、`Binding` 与幂等键。
- 所有出站先写持久 `Outbox`，由 Channel 发送；没有绕过 outbox 的平台发送路径。
- 所有命令经过统一 Command Service，CLI 与 Telegram 的 `/new`、`/stop`、`/queue`、`/approve` 语义一致。
- cron/subagent 改为 internal origin，结果经 Gateway/outbox 投递，不再直接调用平台。
- v1.0 的 CLI、attach、Telegram、Webhook、cron 与 subagent 行为不回归；升级后可回滚。
- kill -9、超时与重复入站后，入站不丢、非幂等副作用不重复、最终回复可恢复。

**范围**：

- Gateway Core 契约：Envelope、Principal、Binding、Channel、Internal Origin、Admission、Router、Delivery。
- 现有 Telegram/Webhook 包装为 Channel；Local API/CLI/attach 接入 Local Channel。
- 统一 Command Service 与审批 Presenter 抽象。
- 持久 Inbox/Outbox、租约、幂等、重试、`unknown` 和解、事件游标。
- cron/subagent internal origin 接入。
- 迁移、回滚开关、可观测性、限流与安全语料。
- 文档、集成 demo、崩溃/soak 验证与 v1.1 门禁。

**非目标**：

- ACP 与 Web Dashboard 的 Gateway 化（v1.2；M3-05 Dashboard 只要求走 Local API）。
- 新消息平台、语音、浏览器、OS 服务、多级 Agent、向量库、事件溯源、微服务、多租户/RBAC。
- 修改既有 canonical message schema、prompt 分层、工具语义或审批底线。
- 重写 Telegram/Webhook 协议实现；本阶段只做包装、契约与路由。

**迁移原则**：Strangler（先包装后替换）、No dual write（同一时刻只有一条路径写 canonical messages）、Additive schema（只增表/字段，迁移前备份）、Contract tests first、Behavior parity（G1–G3 不改变用户可见行为）、Feature flag 可回滚。详细顺序见 `design.md` §26.11。

> M5 任务批次覆盖 §26.11 的 G0–G4 与 G6 的限流/观测部分；为减少二次接线，Inbox/Outbox 的持久化骨架与 Local/Internal Origin 同期落地，但 G1–G3 的用户可见行为保持不变，完整恢复/unknown 语义在 M5-10 收口。G5（ACP/Web）不在 v1.1。

#### M5-00 设计冻结与任务切分

- [x] 状态：done（2026-12-02）
- 依赖：M4-05（代码启动）；设计冻结可在 M3-09 后预研
- 设计依据：design.md §26.1–§26.17
- 内容：
  - 冻结 §26.16 的待确认项：binding 默认模式、命令/审批优先级、outbox 租约与重试参数、`gateway_events` 保留期、表名/迁移编号、ACP 无内核行为、Dashboard 写权限。
  - 确认 v1.1 功能开关（例如 `gateway.control_plane`）与回滚边界；定义 Envelope/Principal/Binding/Channel 的 JSON 形状、大小上限和结构化错误码。
  - 建立 Channel/Inbox/Outbox 契约测试 fixture 与 v1.1 验收清单；明确哪些旧路径暂时保留。
  - 只写设计与测试骨架，不改变运行时行为。
- 产出：定稿决策记录、契约 fixture、任务依赖确认。
- 验收：§26.16 所有阻塞项有结论或明确延后；设计变更经用户确认；`make check` 不回归；无行为变化。
- 完成备注：用户确认全量 M5-00..M5-12、迁移 0005 五表、开发期 `gateway.control_plane.enabled=false` / v1.1.0 发布默认 `true`。决策与契约写入 `design.md` §26.18：Envelope 字段/ID/上限/枚举、Principal/Binding 默认、Channel 能力与错误分类、Inbox/Outbox 租约/重试/保留期、14 个结构化错误码、5 表结构、§26.16 七项决策与旧路径回滚边界。新增 `internal/gateway/testdata/m5/contract.json`（3 条合法 + 2 条非法 Envelope、inbox/outbox 全部状态转移、错误码清单）与 `internal/gateway/m5_contract_test.go` 通用校验器；`make check`（fmt/vet/test/test-race/build）通过；顺带修复 `internal/app/serve_attach_test.go` 的时序 flake（流式回复先于 turn 完成，`/status` 可能读到 running；改为先用 Local API 等待 idle 再断言）；未改变运行时行为。下一步 M5-01。
- 预估：0.5d

#### M5-01 Gateway Core 契约与骨架

- [x] 状态：done（2026-12-02）
- 依赖：M5-00
- 设计依据：design.md §26.2–§26.7、§26.10
- 内容：
  - 在 `internal/gateway` 内定义稳定的 Envelope、Principal、Binding、Channel、InternalOrigin、Capabilities、Admission、Router、Delivery 接口与小接口组合。
  - Envelope 校验：必填字段、方向/类型枚举、幂等键、文本/附件上限、敏感字段拒绝；Principal 只能由已验证的鉴权材料构造。
  - 定义 Channel 错误分类（可重试/不可重试/限流/能力不支持）与 `Health` 状态；提供 fake channel 与契约测试。
  - 增加 `gateway.control_plane.enabled` 开关（开发期默认 `false`，M5-12 发布前改为 `true`）；现有 Telegram/Webhook/Local API 路径保持原行为。
  - 按 §26.18.5 定义结构化错误码；按 §26.18.2 实现 Envelope 大小/枚举/编码校验。
- 产出：Gateway Core 接口、校验器、fake channel、契约测试。
- 验收：fake channel 可完成一条 Envelope 的入站→准入→路由→出站闭环；adapter 不能通过接口直接写 Store 或调用 Runtime；现有 gateway 测试全过；`-race` 通过。
- 完成备注：新增 `internal/gateway/errors.go`（§26.18.5 的 14 个结构化错误码、HTTP 状态映射、`CodeOf`/`IsCode`，原因不进入 `Error()` 以免泄漏凭据）、`validation.go`（Envelope/Inbound 上限、UTC、ID 前缀、metadata 敏感键与深度/节点上限、raw_ref 逃逸拒绝）、`envelope.go`（Direction/Kind/Origin/Content/Target/Trace 与严格 `DisallowUnknownFields` 解码；`Inbound.Validate` 独立于 Principal；`NewInboundEnvelope` 只接受已验证且 active 的 Principal/Binding，校验 principal↔origin 的通道/类型一致性，isolated binding 校验归属，unified 允许 resolver 审计后的复用，thread 空值表示父会话回退；`DeriveIdempotencyKey` 模糊/超长时 SHA-256）、`controlplane.go`（Principal/Claims/AuthKind 矩阵、Binding/Admission/Route/EnvelopeRouter/OutboundDelivery 接口）、`channel.go`（Inbound 证据与 PrincipalClaims 分离、`InboundEventSink`、`EventSource`/`InternalOrigin`/`Channel`、`Health`、5 类 `ChannelError` 与网关错误码映射）。`gateway.control_plane.enabled` 已加入配置（开发期默认 `false`）、样例与配置文档；`m5_contract_test.go` 改为使用真实 Envelope 解码/校验；新增 `controlplane_test.go` 覆盖 fake channel 的入站→准入→路由→出站→`Send` 闭环、未知字段拒绝、敏感 metadata、绑定/声明不一致、错误分类与健康状态。`make check`（fmt/vet/test/test-race/build）通过；未将开关接入 `app`，Telegram/Webhook/Local API 旧路径与运行时行为不变。下一步 M5-02。
- 预估：2d

#### M5-02 Telegram 与 Webhook 包装为 Channel

- [x] 状态：done（2026-12-02）
- 依赖：M5-01
- 设计依据：design.md §26.7、§13
- 内容：
  - 将现有 Telegram/Webhook adapter 包装为 external Channel：入站规范化字段映射到 Envelope，保留 message id、附件引用、topic/thread 与鉴权材料。
  - 能力声明映射（文本上限、Markdown、媒体、线程、审批、流式/typing）；出站通过 Channel `Send`，保留签名回调和限流重试。
  - 保持 pairing、Authorizer、webhook HMAC、附件下载与敏感文件阻断不变；不在 adapter 中解析业务命令。
  - 行为对照测试：同一消息在旧路径与新路径产生相同 user/assistant 结果和审计事件。
- 产出：Telegram/Webhook Channel 适配层 + 契约/回归测试。
- 验收：现有 gateway 测试全过；adapter 不直接调用 Runtime；入站幂等键稳定；无能力时按契约降级或结构化失败；功能开关可回退。
- 完成备注：新增 `internal/gateway/channel_adapter.go`：`NewInboundFromEvent` 将 `MessageEvent` 映射为已验证 `Inbound`（channel/account/peer/thread/platform message id、附件 `Ref`、reply、claims 与 `AuthKind` 保留；chat_type 以 `content.metadata` 携带，弥补冻结 Origin 无该字段），幂等键固定为 `DeriveIdempotencyKey(origin)`，能力默认化与文本/附件上限校验；`PlatformChannel` 实现 `Channel`（Start/Stop 状态机、Health、Send、能力降级与结构化 `ChannelErrorUnsupported`、超文本上限拒绝、错误归类 Retryable/RateLimited/Permanent/Unsupported/Unknown）。`gateway.InboundResultSink` 可选扩展使 webhook 可在 sink 失败时返回 500 并释放 dedupe 供发送方重试；Telegram 因 offset 即 ack 只记录失败与降级健康（注释说明）。Telegram/Webhook `Capabilities()` 补齐 `Approval`/`Commands`，其余能力不变。新增 `channel_adapter_test.go`（映射/非法证据/生命周期/健康/出站映射/结构化失败/错误归类/与旧 Router 的 user+assistant+审计行为对照）与两个平台 `channel_test.go`（真实签名 webhook 入站与失败重试、Telegram fake server 入站/出站、媒体拒绝）。`make check` 与 `go test -race ./internal/gateway/...` 通过；未接入 `app`，旧 Telegram/Webhook 路径不变，`gateway.control_plane.enabled=false` 可回退。
- 预估：2d

#### M5-03 Principal 与 Binding 持久化

- [x] 状态：done（2026-12-02）
- 依赖：M5-01
- 设计依据：design.md §26.5–§26.6、§9
- 内容：
  - 按 M5-00 定稿实现 additive 迁移 `0005_gateway_control_plane.sql`：新增 `gateway_principals`、`gateway_bindings`、`gateway_inbox`、`gateway_outbox`、`gateway_events`；保留 `session_bindings` 为 `session_key → active_session_id` 的 canonical 映射，pairing JSON 仍是配对鉴权事实源，不建立平行的 canonical 事实源。
  - Principal 解析：本地 socket/回环 token → `local_owner`；Telegram 配对/allowlist → `external_user`；Webhook HMAC → `service`；cron/subagent → `system`；禁止使用 payload 自报身份。
  - Binding 解析顺序：精确 `(channel, account, peer, thread)` → 受控 thread 回退 → 显式 unified → 按策略新建或拒绝；默认 `isolated`，跨 principal 复用必须显式授权并审计。
  - 保留 session key 构造规则与 `session_bindings` 兼容；`/new`、`/resume`、压缩子段不改变路由语义。
- 产出：迁移、Principal/Binding repository、解析器与测试。
- 验收：迁移幂等且可备份/恢复；既有会话 key 与历史可读；伪造身份、重放、跨 principal 复用测试通过；binding 变更写入审计。
- 备注：迁移 0005 仅增五表/索引，升级测试验证 v4 备份、canonical `session_bindings`/消息可读与重复打开不重建；`internal/model/gateway.go` 保存持久化记录，`internal/store/sqlite/gateway.go` 提供 principal/binding upsert、查询、状态变更与 `gateway_events` 投影（创建/更新/重分配/状态变更同事务审计）；`internal/gateway/resolver.go` 提供 `StorePrincipalResolver`（按 AuthKind 映射，local/HMAC 忽略自报身份，revoked/pending/kind 冲突拒绝）与 `StoreBindingResolver`（精确 → 可选父 thread 回退 → 显式 unified/已有 unified → 新建或拒绝，跨 principal 需 `AllowCrossPrincipal`），`RouteSessionKey` 复用 `session.BuildKey`；未接入 `app`，开关仍默认 `false`。
- 预估：1.5d

#### M5-04 持久 Inbox

- [x] 状态：done（2026-12-02）
- 依赖：M5-01、M5-03
- 设计依据：design.md §26.8、§26.12
- 内容：
  - 新增 `gateway_inbox`（迁移 0005 已定稿）：envelope 引用、幂等键、principal、binding、状态、租约、尝试次数、错误摘要与时间戳；默认租约 60s/续租 20s、排队超时 24h、容量 10,000 行。
  - 状态机：`received → admitted → queued → dispatched → running → completed`，终态 `rejected`/`expired`/`failed`/`cancelled`，异常 `unknown`；所有转移校验前置状态。
  - 幂等唯一约束、租约领取/续租/过期、队列上限与背压、排队超时；Actor mailbox 只作为 inbox 的投影，不引入第二套队列事实。
  - 启动恢复与 kill -9 测试：已接收但未执行、已分发未完成、执行中崩溃的事件分别进入可恢复状态。
- 产出：inbox repository、状态机、消费者/租约 worker、测试。
- 验收：重复入站只执行一次；容量/超时拒绝有结构化原因；kill -9 后不丢已持久化入站；非法状态转移被拒绝；`-race` 通过。
- 备注：`internal/model/gateway.go` 定义 inbox 枚举/状态机/记录校验；`internal/store/sqlite/gateway_inbox.go` 提供幂等创建（dedupe 优先于容量）、非终态容量 10,000、按 `priority DESC, received_at ASC, id ASC` 原子 claim 与 attempts、owner 校验续租、启动恢复（dispatched/running→unknown，admitted/queued 超 24h→expired，received 保留）与过期租约回收，同事务写 `gateway_events` 并填充 envelope `event_id`；`internal/gateway/inbox.go` 提供 `InboxStore` 消费者接口、`InboxManager`、优先级映射与单飞 `InboxWorker`（默认续租 20s、失败/停止/租约丢失语义）。新增 store 侧 `queue_full`/`invalid_transition`/`lease_lost` 错误码并映射为 gateway 结构化错误。kill -9 测试以重新执行测试二进制验证已持久化 received/admitted/dispatched/running 行不丢且恢复到可处理状态。未接入 `app`，开关仍默认 `false`；终态保留期 GC（7d/unknown 30d）留待后续维护任务；下一步 M5-05。
- 预估：2d

#### M5-05 统一 Command Service

- [x] 状态：done（2026-12-02）
- 依赖：M5-01、M5-03、M1-11
- 设计依据：design.md §26.2、§26.10、§13.4
- 内容：
  - 以 Envelope 为输入，复用 `internal/command` 注册表，统一执行 `/new`、`/stop`、`/status`、`/queue`、`/approve`、`/deny`、`/help`、`/compact`、`/<skill>` 等命令。
  - 统一优先级与运行中策略：审批/停止旁路、只读状态次之、普通消息再次、idle-only 命令在运行中拒绝；未知斜杠先尝试技能展开，不进入模型。
  - 抽象审批 Presenter：命令只产生审批请求/决定，Broker 仍是唯一决策点；审批绑定 `approval_id`、`session_key` 与 principal。
  - CLI、Telegram、Local API 共用同一套命令语义与错误码。
- 产出：Command Service、Presenter 接口、跨入口对照测试。
- 验收：同一命令在 CLI 与 Telegram 的行为/错误一致；不能跨 session 批准；命令不重复执行；现有命令测试全过。
- 备注：新增 `internal/gateway/command_service.go`：`CommandService.Execute` 接收已校验 `Envelope` + verified `Principal` + `Binding`，交叉校验 envelope 的 principal/binding/session/channel/direction、isolated binding 归属与 principal-kind/origin 匹配，拒绝 outbound、暂停 binding、伪造身份与跨 session 目标；复用 `command.Default()` 解析，结果是一次且仅一次动作（`message`/`skill`/`handled`/`rejected`），命令行不会同时落入模型。未知斜杠经 `SkillExpander` 展开，找不到则 `unknown_command` + `GATEWAY_NOT_FOUND`，绝不进入模型；歧义、非法参数、非法 envelope、运行中、不可用、越权、未找到分别映射稳定 rejection 与 gateway 错误码。优先级：`/approve`/`/deny`/`/stop` 100，`/status`/`/help` 90（新增 `InboxPriorityStatus`），其余命令 80，消息/技能 50；`PolicyIdleOnly` 经 `CommandStateReader` 检查 running/queued，reader 缺失时 fail-closed；`/help` 由注册表生成，跨通道文本一致。审批：`ApprovalGate` 的 `PendingApprovals` 按 session 查询、`ResolveApproval(sessionKey, principalID, approvalID, decision)` 同时携带已校验绑定，服务只接受 `approval_id` 同时匹配当前 session 与 principal 的 pending；外部 id 返回 `unauthorized` 且不调用 Broker，`approval.Broker` 仍是唯一决策点；`/approve`/`/deny` 参数文法与旧 Router 一致。`ApprovalPresenter` + `DefaultApprovalPresenter` 只负责请求/结果格式化（`PresentApprovalRequest`），不参与决策；自定义 Presenter 不改变 decision。测试新增 `internal/gateway/command_service_test.go`：local 与 Telegram 同命令逐字段对照（`/status`、`/queue`、`/compact`、`/approve`、`/deny`、`/help`、未知、歧义、普通消息）、技能展开、idle-only busy/fail-closed、跨 session/跨 principal 审批拒绝且 Broker 零调用、审批参数、Presenter、身份/binding 不一致表、command kind 必须斜杠、单动作不重复执行、internal origin、handler 错误保留、优先级/帮助文本。`make check`（含 test-race）通过。偏差：服务尚未接入 `app`/CLI/Telegram（M5-06 Local Channel 接线）；命令的实际副作用仍由 handler 执行，服务统一策略/优先级/审批门禁，`/new` 的中断语义通过结果 `Policy` 交给调用方；下一步 M5-06。
- 预估：1.5d

#### M5-06 Local Channel 与 CLI/attach 接入

- [x] 状态：done (2026-12-02)
- 依赖：M5-03、M5-04、M5-05
- 设计依据：design.md §26.7.1、§26.11 G2
- 内容：
  - Local API/Unix socket 与回环 TCP 包装为 local Channel；连接鉴权材料解析为 `local_owner`，禁止仅凭 payload 声明本地身份。
  - `attach` 与交互式 `chat` 通过 Local Channel/Command Service 工作；`chat --standalone` 使用嵌入式 Gateway；attach 仍不直接打开 DB。
  - 保留现有 Local API 协议与 SSE 事件；断线重连、session key、审批路由和 `/new`/`/stop`/`/queue` 行为不变。
  - 本地命令与 gateway 命令共享实现，避免两套语义。
- 产出：Local Channel、CLI/attach 接线、兼容性测试。
- 验收：现有 CLI/attach/serve 测试全过；CLI 与 Telegram 的 `/new`/`/stop`/`/queue`/`/approve` 行为一致；attach 不能批准其他 session；无 DB 直连旁路。
- 备注：新增 `internal/gateway/local_channel.go`（`LocalChannel` 只记录 `AuthLocalToken`，入站 route peer 为请求的 session key，`Inbound`/`Send`/Health/能力）与 `local_channel_test.go`。新增 `internal/app/local_control_plane.go`：`newLocalCommandPlane` 组装 LocalChannel + `StorePrincipalResolver`（local token → canonical `local_owner`/`trusted_local`，忽略 payload 身份）+ `StoreBindingResolver`（binding policy 用 `origin.Peer` 作为 session key，解析后再次校验 key 未被改写）+ `gateway.CommandService`；handlers 实现 `/new`（`Runtime.NewSession`）、`/stop`（`Interrupt`）、`/status`（与 attach 相同的文本行）、`/queue` 切换与排队提交，`SkillExpander` 复用 `runtime.skills.Command`，`CommandStateReader` 以 live actor 的 running/queued 判断 idle-only；`runtimeApprovalGate` 以 `(sessionKey, principalID, approvalID)` 先在 `runtime.approvals.Pending()` 中按该 session 的已知段过滤，再交 Broker 决策，跨 session/principal 的 id 返回稳定 rejection 且 Broker 零调用；`gatewayToModelError` 映射到 localapi 已知 model 错误码。新增 `internal/localapi` 控制面协议：`FeatureControlPlane`、`CommandRuntime`、`CommandResponse`（message/skill/handled/rejected、session_id/queued/queue_mode/error_code）、`POST /local/sessions/{key}/commands`、`/local/health` 仅在 Commands 非空时广告 feature，`Client.Command`；`attach` 在 health 带 feature 时除 `/exit` 外全部经 runtime 的 CommandService，客户端只更新 session id/queue mode 并渲染 text，`/new` 后重订阅同一 key，旧服务端无 feature 时保持旧路径。新增 `internal/app/chat_control_plane.go`：独立 `chat` 构建嵌入式 LocalChannel/CommandService（固定内存 principal/binding，session key `cli:local:standalone`），`/help`、`/new`、`/stop`、`/status`、`/queue`、`/model`、`/skills`、`/memory`、`/compact`、`/resume` 委托给既有命令实现，每个调用用 context 携带当前 actor/renderer/switchSession，避免持有过期 actor；`/queue <msg>` 在 sequential 模式回退为普通 turn。`serve.go` 仅在 `gateway.control_plane.enabled=true` 时构造并经 `localapi.Options.Commands` 挂载；`chat.go`/`chat_command.go` 在开关打开时改走嵌入式命令面；`Runtime.lookupSession` 提供不改状态的查询。开关默认 `false` 时旧 CLI/attach/chat 语义与 Local API/SSE 协议完全不变；attach 仍只经 Local API，不打开 DB。新增 `internal/app/local_control_plane_test.go` 覆盖：canonical local_owner 跨请求/跨 key 稳定；`/status`/`/help`/`/new`/`/queue`/未知命令/不支持命令/无 pending 审批与消息提交；跨 session `/approve`/`/deny` 被拒且 Broker 保持 pending、owner 可解析；attach over TCP 的 feature 广告、共享 `/help` 文本、他 session 审批拒绝与 owner 审批；standalone chat 经嵌入式 gateway 执行 `/help`/`/status`/`/model`/`/new`/`/queue`/未知命令；`go test ./internal/app/`、`make check`（fmt/vet/test/test-race/build）通过。限制：本地入站当前同步执行，尚未经 `gateway_inbox` 持久化/租约（M5-10）；嵌入式 chat 面不持久化 principal/binding；无审批前端的管道 chat 对 `/approve` 显示统一的 “not available on this channel”；下一步 M5-07。
- 预估：2d

#### M5-07 持久 Outbox

- [x] 状态：done (2026-12-02)
- 依赖：M5-01、M5-02、M5-04
- 设计依据：design.md §26.9、§26.12
- 内容：
  - 新增 `gateway_outbox`（迁移 0005 已定稿）：目标 channel/peer/thread、envelope 引用、幂等键、状态、租约、重试时间、尝试次数、平台 receipt、错误摘要；默认最大 8 次、退避 1s×2 上限 5 分钟、单次发送超时 30s。
  - 状态机：`pending → sending → sent`，异常 `retry_wait`/`failed`/`dead`/`cancelled`/`unknown`；至少一次投递 + 幂等键，不承诺 exactly-once。
  - 所有平台发送改为 outbox worker 调用 Channel `Send`；支持能力降级、限流、指数退避、`Retry-After`、有界重试和死信；outbox 不存密钥/完整凭据。
  - 启动恢复、租约过期、发送结果不确定时的 `unknown` 处理；重复发送由幂等键与平台 message id 抑制。
- 产出：outbox repository、worker、Channel 发送接线、测试。
- 验收：没有绕过 outbox 的发送路径；kill -9 后 pending/unknown 可恢复；重复投递不产生重复用户可见消息；队列上限与 dead 可观测；`-race` 通过。
- 备注：`internal/model/gateway.go` 新增 outbox 状态常量、与 §26.9 逐边一致的转移表（`GatewayOutboxTransitionAllowed`）、终态判定（`sent`/`failed`/`dead`/`cancelled`）、`GatewayOutbox` 记录校验（`gwo_`/`gwe_`/`gwb_` 前缀、小于 256 KiB 的稳定 JSON payload、小于 64 KiB 的 receipt、attempts 1–1000、UTC 时间）与 `GatewayOutboxTransition`/`GatewayOutboxRecovery`。`internal/store/sqlite/gateway_outbox.go` 新增 repository：按幂等键唯一（重复返回 canonical 行）、非终态容量 10,000（超出 `GATEWAY_QUEUE_FULL`）、`priority DESC, created_at ASC, id ASC` 原子 claim（先把到期 `retry_wait` 提升为 `pending`，attempts+1、60s 租约、清空 next_attempt_at）、owner 校验续租（其余返回 `GATEWAY_LEASE_LOST`）、仅允许表内转移且重复转移幂等、完整替换错误码/摘要并在 `sent` 写 receipt/`sent_at`，同事务写 `gateway_events`；`RecoverGatewayOutbox` 把遗留 `sending` 置 `unknown`（`recovery_unknown`），`ExpireGatewayOutboxLeases` 回收过期租约，`GatewayOutboxDepth`/`GatewayOutboxCounts` 暴露积压与各状态计数（含 dead/unknown）。`internal/gateway/outbox.go` 新增 `OutboxManager`（实现 `OutboundDelivery`）：`Enqueue` 只接受 outbound Envelope、`MarshalStable` 后入队、按 kind 映射优先级、默认最大 8 次；另提供 Get/Claim/Renew/Transition/Recover/ExpireLeases/Depth/Counts 与 `ResolveUnknown`（只允许 sent/failed/dead，sent 存 receipt，其余记 `reconciled`），`RetryDelay` 优先 `Retry-After` 并封顶 15 分钟，否则 1s×2^(n-1) 封顶 5 分钟，`nextOutboxAttempt` 向上取整到秒避免缩短退避；`OutboxWorker` 循环 claim，发送前探测可选 `Health()`（unavailable 直接退避）、30s 发送超时、20s 续租且租约丢失即取消发送；成功写 receipt→`sent`，worker 停止→`unknown`(`worker_stopped`)，超时→`unknown`(`send_timeout`)，限流→`retry_wait` 且尊重 `Retry-After`，可重试→指数退避，永久/不支持→`failed`，未分类/未知→`unknown`，尝试耗尽→死信。测试覆盖转移表全部 64 条边、幂等 enqueue、容量与重试调度、优先级、恢复/对账、17 类非法记录拒绝、重进程 + SIGKILL 崩溃持久性（store）；幂等、退避边界、成功 receipt、重试到 dead、`Retry-After`、永久失败、渠道不可用降级、worker 停止置 unknown、重复 enqueue 只发送一次、损坏 payload（gateway）。`go test -race ./internal/gateway/ ./internal/store/sqlite/ ./internal/model/` 与 `make check`（fmt/vet/test/test-race/build）通过。偏差：设计表未给出 `sending → dead`，为遵守冻结转移表，尝试耗尽时先记 `sending → unknown` 再 `unknown → dead`（崩溃在两步之间只会留下 unknown，不会自动重发）；worker 尚未接入 `app`/Runtime 与实际平台发送路径（切换在 M5-08/M5-10/M5-12），开关仍默认 `false`，`Enqueue`/worker 已通过 fake channel 闭环验证；outbox 只存已校验的 outbound Envelope JSON，不含平台凭据；下一步 M5-08。
- 预估：2d

#### M5-08 Cron Internal Origin

- [x] 状态：done
- 依赖：M5-03、M5-07
- 设计依据：design.md §26.7.2、§14
- 内容：
  - cron 调度、解析、运行记录与工具预设保持不变；将 job 完成事件作为 internal origin 事件交给 Gateway。
  - 使用 `system` principal 与受限 scope；结果按 job 的 delivery target 解析 binding → outbox；无投递目标时保留在原会话/记录，不直接调用平台。
  - 无头审批继续遵循 `approvals.cron_mode`；system principal 不能自行批准高风险动作。
  - 启动恢复：已运行但未投递的结果可重新进入 outbox；被抢占的 run 不重跑。
- 产出：cron origin 适配、投递接线、恢复测试。
- 验收：cron 结果只经 outbox 发送；重启后待投递结果可恢复；现有 cron/engine/executor 测试全过；不改变调度语义。
- 备注：`internal/gateway/internal_origin.go` 新增 `InternalOriginRouter`：校验 job/run/delivery 边界；以 `Origin{Channel:"cron", ChannelKind:internal, Peer:jobID, PlatformMessageID:runID}` 调 `StorePrincipalResolver`（`AuthInternal` → system/service、空 scope），并二次强制 `PrincipalSystem`+`TrustService`；binding policy 用 `session.BuildKey("cron", jobID)`，拒绝非 active、非本 principal、非 cron 的 binding；构造 outbound `job_event` Envelope（`gwb_` binding、job delivery target、64 KiB 清洗与 rune 边界截断）后 `Outbox.Enqueue`，默认幂等键 `cron:<jobID>:<runID>:delivery`，重复入队返回 canonical 行且不产生第二次发送。`internal/cron/delivery.go` 新增可选 `RunDeliverer` 与共享 `DeliveryText`；`Engine.deliver` 优先 `DeliverRun`、保留旧 `Deliverer` 回退，调度/状态/文本格式不变。`internal/app/outbox.go` 新增 `startOutbox`（Recover + ExpireLeases + worker，唯一 owner）、`stopOutbox`（有界且幂等）与 `deliveryOutboxSender`（包装 `gateway.Delivery.SendText`，保留分片与 Markdown 降级；渠道不匹配/空文本→permanent，附件→unsupported，可重试/限流/不可用/永久/未知分类）；`gatewayRunner` 新增 `SenderForChannel` 并注册各平台 sender。`internal/app/cron_control_plane.go` 新增 `cronInternalDeliverer`（旧 `Deliver` 明确报错要求 run identity）与 `recoverCronDeliveries`（最近 24h、最多 500 条；job 已删除或无 delivery 跳过）。`serve.go` 仅在 `gateway.control_plane.enabled` 且 cron 启用时启动 outbox、执行恢复并把 internal deliverer 交给 cron；关闭时旧 gateway deliverer/协议完全不变；关闭顺序 cron → outbox → gateway。`internal/store/sqlite/cron.go` 新增 `RecoverableCronRuns`（仅 success/error/timeout、`ended_at >= since`、倒序、上限 1000）。测试覆盖 internal origin 身份/绑定/幂等/文本清洗与截断/非法输入、engine `RunDeliverer` 与旧回退、恢复查询过滤/窗口/排序、app 入队去重/恢复幂等/无 delivery 跳过，以及 outbox worker 经 fake sender 实发并落 `sent`。`make check` 通过。偏差/限制：恢复窗口 24h、单次最多 500 条；控制面关闭期间已完成投递的 run 在首次启用后的 24h 窗口内可能再投递一次（当时无 outbox 行可去重），M5-12 正式切换前需注意；sender 复用 legacy Delivery，adapter 生命周期仍由 legacy router 管理；未配置任何 gateway adapter 时 outbox 会把 job 结果重试后置 dead。下一步 M5-09。
- 预估：1.5d

#### M5-09 Subagent Internal Origin

- [x] 状态：done
- 依赖：M5-03、M5-07
- 设计依据：design.md §26.7.2、§15
- 内容：
  - subagent worker pool、隔离工具集、结果摘要与父会话通知语义保持不变；批次完成事件改为 internal origin 事件。
  - 父会话通知经 Gateway/Inbox 投递，按 `task_index` 排序，只含 summary；可选外部投递解析 binding 后走 outbox。
  - 使用 `system` principal 与受限 scope；不能批准高风险动作；子会话审计与取消语义不变。
- 产出：subagent origin 适配、通知/投递接线、测试。
- 验收：父会话收到顺序正确的摘要；重启后待通知/待投递可恢复；现有 subagent 测试全过；无直接平台调用。
- 备注：`internal/gateway/subagent_origin.go` 新增 `SubagentOriginRouter`。`DeliverNotice` 校验 batch id/父 session/父 session key，以 `Origin{Channel:"subagent", ChannelKind:internal, Peer:<parent_key>, PlatformMessageID:<batch_id>}` 调 `StorePrincipalResolver`（`AuthInternal` → system/service、空 scope）并二次强制 `PrincipalSystem`+`TrustService`；binding policy 直接用父会话 key，拒绝非 active、非本 principal、非本 channel 或 session key 不匹配的 binding。通知构造 internal `subagent_event` Envelope（`Target.Delivery` 指向父会话、文本 64 KiB 清洗/rune 截断、`Capabilities.MaxTextLength`），默认幂等键 `subagent:<batchID>:notice`，按 `InboxPriorityForKind` 取 bulk 优先级入 inbox；随后按冻结转移表推进 `received→admitted→queued→dispatched→running`，调用 `SubagentNoticeSink`，成功后 `running→completed`。重放返回 canonical 行：`completed` 为幂等 no-op，终态返回 `GATEWAY_INVALID_TRANSITION`，`unknown` 跳过推进直接投递（sink 幂等）并关闭为 `completed`；sink 失败时用脱离取消的 10s context 记 `running→unknown`（`sink_error`）并返回错误。`EnqueueResult` 为可选外部投递：解析 binding 后构造 outbound `subagent_event`，默认幂等键 `subagent:<batchID>:delivery`，写 outbox 并返回 Envelope/outbox id。`internal/subagent/notice.go` 新增 `BatchNotice`/`NoticeDeliverer`/`NoticeStore`/`StoreNoticeDeliverer`/`NoticeMessages`（`subagent_batch.batch_id` extras + 合成 assistant 确认）；`Manager.Options.Notices` 为 nil 时默认 `StoreNoticeDeliverer`，worker pool、隔离工具集、摘要构建（按 `task_index` 排序、只含 summary）与取消语义不变，仅把最终写入委托给 deliverer。`internal/app/subagent_control_plane.go` 在 `gateway.control_plane.enabled=true` 时装配 resolver/inbox/outbox/router 并在消费前执行 `InboxManager.Recover`；`DeliverNotice` 用 `ActiveSessionKey` 判断父 session 是否有 gateway binding：有则走 gateway inbox，无（standalone chat）回退 `StoreNoticeDeliverer` 直接写入；sink 即 `DeliverSubagentBatch` 原子追加消息并标记 `delivered_at`。测试覆盖：gateway 层身份/绑定校验/幂等重放/终态拒绝/sink 失败转 unknown 后重试成功/崩溃遗留 unknown 行继续投递/文本清洗与截断/外部 outbox 入队去重/选项校验；subagent 层注入 deliverer 时按 task_index 排序且不触达直接写路径、直接 deliverer 幂等、`NoticeMessages` 形状；app 层真实 SQLite 断言有 binding 时父会话收到有序 summary 且 inbox 行 `completed`、重放与重启不重复、无 binding 时走直接路径且不产生 inbox 行。`make check` 通过。偏差/限制：控制面开启时通知文本按 Envelope 上限截断到 64 KiB（旧路径 20000 rune）；崩溃遗留的 `unknown` inbox 行由 M5-10 统一和解；子 Agent 外部投递目标尚无配置入口，app 只接线父会话通知；`subagent` system principal 不进入审批路径。下一步 M5-10。
- 预估：1.5d

#### M5-10 恢复、幂等与事件游标

- [x] 状态：done（2026-12-02）
- 依赖：M5-04、M5-07、M5-08、M5-09
- 设计依据：design.md §26.8–§26.10、§26.12
- 内容：
  - 统一启动恢复顺序：Channel 停止接收 → inbox/outbox worker 恢复 → Runtime/Actor 重建 → 租约回收 → unknown 和解。
  - 租约过期、worker 崩溃、发送结果不确定、重复入站/出站的统一对账；明确哪些副作用可重试、哪些必须人工/策略处理。
  - 增加有界事件游标/序号，支持 SSE 断线重放和 `gateway_events` 观测投影；游标不是 canonical message 存储。
  - 故障注入：kill -9、超时、重复投递、租约抢占、数据库重启。
- 产出：恢复协调器、和解逻辑、事件游标、故障测试。
- 验收：所有状态机可从持久状态恢复；重复入站不重复执行；outbox 不丢最终回复；游标可续传；`-race` 与崩溃测试通过。
- 预估：2d
- 备注：`internal/gateway/recovery.go` 新增 `RecoveryCoordinator`（`Startup`/`Reap`/`Prune`）与 `RetentionPolicy`（inbox 终态 7d、unknown 30d；outbox sent 7d、失败/死信/unknown 30d；`gateway_events` 7d 且上限 100,000，启动与每 6h 分批裁剪）：`Startup` 依次执行 inbox/outbox 崩溃重分类（`dispatched`/`running`/`sending` → `unknown`，`admitted`/`queued` 超 24h → `expired`）、过期租约回收、unknown 和解与保留期裁剪；重分类/租约失败中止启动，裁剪失败仅计入 `Errors` 不阻塞。和解策略：inbox unknown 默认只由 `InboxReconciler` 在能证明副作用已完成时关闭（app 侧唯一实现 `subagentNoticeReconciler` 在 `subagent_jobs.delivered_at` 全部置位时以 `reconciled_delivered` 关闭，绝不重跑 sink）；outbox unknown 仅对 `KindMessage` 且非 replay 行自动重放一次，通过新确定性幂等键 `replay_<outboxID>` 入队同内容新行（`replay_duplicate_risk`），重放行再次 unknown 时转人工；非消息/损坏/replay 行保持 unknown 交由 `ResolveUnknown`。`internal/gateway/event_cursor.go` 新增有界事件游标：`evt_<seq>` 不透明续传 token、limit 夹取 [1,1000]、fresh reader 从最老保留事件开始、历史被裁剪/游标超前/投影为空时返回 `Reset` 与新的可续传游标，仅读 `gateway_events` 观测投影，不是 canonical message 存储。`internal/app/gateway_recovery.go` 在 `serve` 仅当 `gateway.control_plane.enabled=true` 且任何 Channel/worker 启动前执行 30s 有界启动恢复，随后每分钟 `Reap`、每 6h `Prune`（关闭时取消进行中的 pass）；`stopGatewayRecovery` 幂等且排在 cron/outbox/gateway 之后、Runtime 关闭之前。故障测试：store 层真实 SQLite 覆盖事件边界/过滤/裁剪与 inbox/outbox unknown 列举/裁剪；gateway 层协调器启动顺序/中止/裁剪失败/和解矩阵/重放去重；app 层覆盖已投递 subagent unknown 关闭且不重复追加消息、未投递保持 unknown、outbox unknown 只重放一次且重启不重复、非消息保持人工、游标跨数据库重启续传、recovery 生命周期。偏差：Runtime 在 `OpenRuntime` 先打开以获得 Store，恢复在 Channel 与 worker 启动前完成且此时无 turn 在运行，满足“恢复期间无在途工作”的不变量；事件游标暂未挂到 Local API SSE（现有 SSE 是 Runtime 事件流，新增协议面留 M5-11）；`startOutbox` 与 `newSubagentNoticeDeliverer` 内部的 `Recover`/`ExpireLeases` 保留为幂等安全网（standalone chat 不运行协调器）。`make check`（fmt/vet/test/test-race/build）与 `go test -race ./internal/gateway/ ./internal/app/ ./internal/store/sqlite/ ./internal/model/` 通过；下一步 M5-11。

#### M5-11 可观测性、安全与限流

- [x] 状态：done
- 依赖：M5-04、M5-07、M5-10
- 设计依据：design.md §26.13–§26.14、§17、§19
- 内容：
  - 结构化事件：`gateway.inbound/admitted/rejected/dispatched/delivery.*/approval.*/error`；inbox/outbox 深度、最老等待、重试率、dead、unknown。
  - `/healthz` 增加 channel 健康、inbox/outbox worker 与积压阈值；轻量指标先经 healthz/status 暴露，Prometheus `/metrics` 仍按后续任务评估。
  - 限流与上限：每 principal/channel 入站速率、队列容量、body/附件大小、重放窗口；附件只用引用并受 PathGuard 约束。
  - 安全语料：伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、outbox 泄漏、恶意 Channel 返回值。
- 产出：指标/事件、健康检查、限流器、安全测试与审计接线。
- 验收：指标与健康状态可读；超限返回结构化拒绝；审计/日志无密钥；安全语料全过；现有安全策略不放宽。
- 预估：2d
- 备注：`internal/gateway/ratelimit.go` 新增进程内 `InboundRateLimiter`（默认 principal 60/min、channel 120/min，突发为 1/4 且至少 1；key 上限 10,000、空闲 10m 清理；`Stats` 只含计数）。`CommandService` 新增 `Limiter`/`Audit`：仅普通消息与技能展开消耗入站配额，命令与审批旁路；超限返回 `CommandRejectionRateLimited` + `ErrorCodeRateLimited` + `RetryAfter`（文案含等待时长）。未授权/限流拒绝经 `CommandAuditSink` 写 `gateway.command.rejected`，只含 channel/session/principal/rejection/error code，不含正文或参数；`localapi.CommandResponse.RetryAfterMS` 与 Local/attach/chat 命令面接线；`app.auditSink` 实现该 sink。`internal/model/gateway.go` 新增 `GatewayQueueStats`，SQLite 新增 `GatewayInboxStats`/`GatewayOutboxStats`（全状态补零、深度排除终态、最老待处理只计非终态，outbox 排除 unknown），并有真实 SQLite 测试。`internal/app/health.go` 在控制面开启时新增 `gateway_inbox`/`gateway_outbox` 检查（深度 ≥8,000、最老 ≥5m、inbox unknown >0、outbox unknown/dead 降级（retry_wait 只展示）；worker/恢复循环缺失或停止为 error），`gateway` 检查列出已启用渠道并给出限流计数（控制面 Channel 健康聚合随 M5-12 接线）；详情只有计数/时长，无 principal/session/正文；关闭开关时队列检查为 disabled，旧 `/healthz` 行为不变。加固：Envelope 附件引用拒绝绝对路径、`~`、盘符与 `..`；`PlatformChannelOptions.MediaRoots` 让出站附件在 PathGuard 内解析，敏感文件名阻断，错误不含原始路径；`Receipt.Validate` 限制消息 id 数量/长度/控制字符，worker 对非法 receipt 记 `unknown`/`invalid_receipt` 且不落盘，`ResolveUnknown` 同样校验；inbox/outbox 错误摘要统一经 `observability.RedactString` 脱敏。安全语料 `internal/gateway/m5_security_test.go` 覆盖 §26.13 七类威胁：伪造 principal（claims 被忽略、跨 channel principal/foreign binding 拒绝）、重放（inbox/outbox 幂等、深度 1）、跨 session 审批（Broker 零调用）、队列洪水（限流结构化拒绝 + 命令旁路 + `GATEWAY_QUEUE_FULL`）、附件逃逸（绝对/`~`/盘符/`..`/raw_ref 拒绝、PathGuard 出站解析、敏感文件阻断）、outbox 泄漏（敏感 metadata 不入库、渠道错误摘要脱敏）、恶意 Channel（超量/超长/控制字符 receipt 不落盘并转 unknown、跨 channel/入站 Send 拒绝）。`make check` 与 `go test -race ./internal/gateway/ ./internal/app/ ./internal/store/sqlite/ ./internal/model/` 通过；文档更新 `docs/gateways.md` §6.2、`docs/configuration.md`、`docs/limitations.md`。outbox 观测事件按 design.md §26.14 统一为 `gateway.delivery.pending/sending/sent/retry/failed/dead/unknown/cancelled/reconciled`（failed/dead/unknown 不再合并为 `gateway.error`），并以 store 测试锁定；审批 `approval.*` 仍走 Runtime 事件总线与审计 JSONL，`gateway_events` 投影留 M5-12。偏差：限流阈值/队列容量/健康阈值暂硬编码，无 YAML 配置项；重试率以 `retry_wait` 计数呈现，未按时间窗口计算；限流当前接入 Local API/attach/chat 统一命令面，Telegram/Webhook 控制面切换留 M5-12（旧 Router 路径不变）；事件游标仍未挂 Local API SSE，一并留 M5-12；审批 `gateway.approval.*` 的 `gateway_events` 投影留 M5-12；无 Prometheus `/metrics`，`/healthz` 是本期轻量指标面。下一步 M5-12。

#### M5-12 集成、迁移与 v1.1 门禁

- [x] 状态：已完成（2026-12-03）；本地同步边界经用户确认并记录于 design.md §26.18.9
- 依赖：M5-00..M5-11
- 设计依据：design.md §26.11、§26.15、§24
- 内容：
  - 全入口 demo：CLI、attach、Local API、Telegram fake、Webhook、cron、subagent 均产生 Envelope；外部渠道与 cron/subagent 的最终回复经 outbox，本地同步回复直接返回。
  - v1.0 → v1.1 迁移演练：备份、additive migration、功能开关、回滚到旧路径；保留历史 session/binding 可读。
  - kill -9/崩溃/重复投递/租约恢复/soak 与行为对照测试；确认 v1.0 功能无回归。
  - 将 `gateway.control_plane.enabled` 的发布默认值改为 `true`（开发期保持 `false`），并验证关闭开关可回滚到旧路径。
  - 更新 `docs/`、配置样例、运维/回滚说明与 v1.1 发布清单。
- 产出：M5 集成 demo、迁移/回滚报告、文档、v1.1 release candidate。
- 验收：§26.15 中适用于 v1.1 的验收（1–5、7–10）全部满足；第 2 条按 §26.18.9 的本地同步边界限定为外部渠道与 internal origin；ACP/Web 相关第 6 条留到 v1.2；`make check`、race、崩溃/soak、安全语料通过；无已知 P0；文档可复现。
- 预估：1.5d
- 备注：新增 `internal/app/gateway_channels.go`（从 legacy 启动逻辑抽取共享 `externalChannelSpec`：Telegram/Webhook 配置校验、adapter、Authorizer、附件 inbox/fetcher、workspace/artifacts `MediaMount`）与 `internal/app/gateway_control_plane.go`（v1.1 外部渠道组合根：`StorePrincipalResolver`/`StoreBindingResolver`、启动前 inbox recovery、`PlatformChannel` 启动、单 `InboxWorker`、Runtime 事件订阅与每会话去重、最终回复/审批请求/审批结果写入 `gateway_outbox`、`ChannelHealth` 快照）。`serve.go` 在 `gateway.control_plane.enabled=true` 时按 recovery → local plane → external channels → outbox → cron internal origin 的顺序装配，关闭顺序相反；关闭开关时 legacy `startGateway`/cron deliverer 与协议完全不变。`outboxRuntime` 暴露 `manager`；`local_control_plane.go` 改为用 context 携带本次命令的已验证 principal（移除共享可变字段），local/external 共用一个审批门禁也不互相污染；新增 `gateway.approval.requested/resolved` 的 `gateway_events` 投影（summary 仅 approval id/tool/decision，截断 512 rune，不含命令正文）。`internal/gateway` 新增 `SendPlain`（outbox 在 Markdown 被平台拒绝时按 legacy 行为降级）、`MediaMounts` 前缀解析、`PrepareInboundAttachments` 共享入站附件下载、`PrincipalFromRecord`/`BindingFromRecord` 执行前重读权限；`Store.GatewayBinding` 与 `Store.RecordGatewayEvent` 支撑执行时绑定校验与审批事件投影。`gateway.control_plane.enabled` 默认改为 `true`；`config.example.yaml`/`docs/configuration.md` 注明 `false` 回滚语义。`internal/app/m5_12_test.go` 覆盖 Telegram fake 入站→inbox→turn→outbox、限流旁路、未授权用户零状态、重复 stop 幂等、渠道健康聚合、审批投影（含文件副作用与无命令正文）、Webhook HMAC 端到端、开关回滚/备份后历史与队列行保留；`chat_test.go` 覆盖默认控制面与显式回滚两条斜杠命令路径。文档新增/更新 `docs/release-notes-v1.1.0.md`、`docs/v1.1-release-checklist.md`、`docs/gateways.md` §1.1、`docs/limitations.md`、`CHANGELOG.md`、`README.md` 与 `docs/README.md`。验证：`make check`（fmt/vet/test/test-race/build）通过；`go test -race ./...` 全部通过；15 秒缩放 soak（2 workers）PASS（60 turns、0 失败、WAL 0）；`TestGatewayInboxCrashDurability`/`TestGatewayOutboxCrashDurability` 与 `TestM5Security*` PASS；Markdown 链接/围栏检查 53 个文件 0 错误。边界（2026-12-03 用户确认）：CLI/attach/Local API 保留 v1.0 同步请求/响应——它们产生已验证 Envelope 并统一经 CommandService，但不创建 `gateway_inbox` 行，命令/助手回复也不写异步 `gateway_outbox`（仅外部渠道与 cron/subagent 走持久队列）。design.md §26.18.9 已记录理由与影响，§26.15 第 2 条限定为“外部渠道与 internal origin 的所有出站”；`docs/gateways.md` §1.1、`docs/limitations.md` 与 v1.1 清单同步声明。剩余门禁仅为发布日人工项（真实 Telegram/Webhook、Docker/SSH、macOS/Windows/WSL、干净 VM、72h soak、tag/GitHub Release）。ACP/Web 入口、事件游标 SSE、子 Agent 外部投递配置、Prometheus `/metrics` 与可配置阈值不在 v1.1 范围。下一步：用户确认本地同步边界后进入 v1.1 发布日流程。

**M5 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M5-A 设计冻结 | M5-00 | §26.16 决策定稿，契约 fixture 就绪 |
| M5-B Core Ready | M5-01、M5-02、M5-03 | 现有 Telegram/Webhook 被包装；Principal/Binding 可用；行为不变 |
| M5-C Local + Commands | M5-04、M5-05、M5-06 | CLI/attach 走 Local Channel；命令语义统一 |
| M5-D Reliable | M5-07、M5-08、M5-09、M5-10、M5-11、M5-12 | 持久 outbox、内部 origin、恢复/安全、v1.1 门禁 |

**M5 依赖与并行**：

- M5-01 完成后，M5-02、M5-03 可并行；M5-04/M5-05 在 M5-03 后并行。
- M5-06 需要 M5-03/M5-04/M5-05；M5-07 需要 M5-04 与 M5-02。
- M5-08/M5-09 在 M5-07 后并行；M5-10 依赖它们；M5-11 可与 M5-10 后半段并行（接口先定）。
- M5-12 依赖全部任务；预计总工期约 22 人日，单人约 5–6 周，2 人并行约 3–4 周。

**v1.1 发布门禁**：

- [x] 所有入口产生 Envelope（principal/binding/idempotency key 完整）。
- [x] 所有外部渠道与 internal origin 出站先写 outbox；CLI/attach/Local API 的同步请求/响应直接返回，作为 2026-12-03 用户确认的边界记录于 design.md §26.18.9（见 M5-12 备注）。
- [x] CLI/attach/Telegram/Webhook 命令与审批行为一致；cron/subagent 不再直接投递。
- [x] kill -9 后外部入站不丢、非幂等副作用不重复、最终回复可恢复；重复入站/发送被幂等抑制（本地同步请求不在持久恢复保证内）。
- [x] v1.0 数据迁移、备份、回滚演练通过；现有 Local API 协议无需破坏性修改。
- [x] `gateway.control_plane.enabled` 在 v1.1.0 默认 `true`；设为 `false` 可回滚且不丢已持久化 inbox/outbox。
- [x] `make check`、`go test -race ./...`、崩溃/soak、安全语料通过；无已知 P0。
- [x] 文档包含 Gateway 契约、迁移/回滚、队列运维与已知限制（本地同步边界已显式声明）。
- [x] 明确未实现 ACP/Web/新平台，且没有宣称这些能力可用。

**与 M3/M4 的衔接**：

- M3/M4 已全部完成，v1.0.0 已于 2026-12-02 发布并合并到 `main`；M5 不改变既有任务的状态与优先级，当前从 M5-00 设计冻结开始。
- M3-05 Dashboard 必须通过 Local API 访问，不得直接打开/写 SQLite；若在 M5 前实现，按现有 Local API 契约设计，M5-06 后自动受益。
- M4-01..M4-05 的 v1.0 发布流程不受 M5 影响；M4-02 的安装/服务管理只管理 `shelton serve`，不要求 v1.1 Gateway 已就绪。
- M5 的 schema/迁移在 v1.0 发布后单独进入；不与 M3/M4 的数据库迁移混批，不做双写。
- 若需要提前验证方向，最多在 M3-09 后开展 M5-00 的设计冻结；M5-01 起的代码实现等待 v1.0 发布。

---

### M6：多入口与本地连续性（v1.2，v1.1 之后）

**版本定位**：v1.2 完成 §26 预留的 G5（ACP/Web shell），并补齐本地长跑所需
的 session actor LRU、`gateway_events` 观测游标与 Windows 配置 smoke 修复。
核心约束：`serve` 仍是唯一 runtime；ACP/Web 只是 Local API 客户端；零数据库
迁移（schema 保持 v5）。

**目标**：

- 提供 ACP v1 瘦客户端 `shelton acp`：附着已有 `serve`，支持
  `initialize`、`session/new`、`session/prompt`、流式 update、审批与取消；
  不打开 SQLite、不取得 profile 锁、不内嵌第二套 Agent 循环。
- 提供 Web chat shell：浏览器经现有 Local API 完成历史加载、发送、SSE
  流式、工具状态、审批、停止与新会话；不直接访问 SQLite。
- 新增 `GET /local/gateway/events`：复用 `gateway.EventCursor` 暴露有界
  `gateway_events` 观测游标（`evt_<seq>`，limit 1–1000，`Reset` 语义）。
- 实现 session actor LRU：默认 128 个活跃 actor / 空闲 45 分钟驱逐；仅驱逐
  完全空闲且无排队、订阅、审批或子 Agent 的会话；重开从 SQLite 恢复。
- 修复 `config.example.yaml` 的 Windows `${SHELTON_HOME}` YAML 转义问题，
  恢复 Windows release smoke。
- 保持 v1.1 行为与数据兼容；v1.2 与 v1.1 二进制可互相打开数据库。

**范围**：

- `internal/app`：Runtime session registry 的 LRU、lastUsed、后台清理、
  健康计数；`internal/agent/event` 暴露订阅者计数。
- `internal/acp` + `cmd/shelton`：JSON-RPC 2.0/stdio 协议桥、session key
  映射、Local API 客户端调用、SSE 事件映射、审批桥、取消与错误码。
- `web/`：Dashboard 内的 chat 面板/页面；仅新增聊天/审批/停止/新会话写操作。
- `internal/localapi`：`/local/health.workspace` 加法字段、gateway 事件游标
  端点与客户端方法。
- 配置：`server.session_cache_size`、`server.session_idle_timeout_seconds`
  及校验/样例/文档。
- Windows 配置样例与测试修正；v1.2 集成 demo、回归、文档与发布清单。

**非目标**：

- ACP v2 preview、`session/load`/resume、ACP 客户端 `fs/*`/`terminal/*`、
  image/audio/embedded resource、ACP `mcpServers`、单进程多 workspace、
  自动启动 `serve`。
- Web 富 Markdown/附件/语音/多用户/RBAC/移动端/离线消息队列。
- 本地消息级 delivery cursor/ack/replay；游标仅用于 `gateway_events` 观测。
- 新消息平台、远程 MCP、legacy 路径删除、预算硬停止、Prometheus
  `/metrics`、可配置限流/队列阈值（后两项留 v1.3）。
- SSH 后端的 ACP；Web 聊天可用，但 ACP 在 v1.2 返回 unsupported。

**迁移原则**：Zero schema change（不新增表/列/索引/迁移）、Additive Local
API（仅加字段/端点）、No second runtime（ACP/Web 不打开 DB）、Feature
detection（控制面关闭时降级）、Reopen from SQLite（LRU 不持久化会话状态）、
Rollback-safe（v1.1/v1.2 数据库互开）。详细契约见 `design.md` §27。

#### M6-00 设计冻结与任务切分

- [x] 状态：done（2026-12-03）
- 依赖：M5-12、v1.1.0 发布
- 设计依据：design.md §27（新增）、§26.15、§26.18.7–§26.18.9
- 内容：
  - 冻结 ACP v1 传输、能力、session key、prompt/update、审批与错误契约。
  - 冻结 Web chat shell 的 token、端点、审批、渲染与降级边界。
  - 冻结本地 gateway 事件游标的端点、投影、Reset 与非目标。
  - 冻结 session actor LRU 默认值、可驱逐条件、软上限与重开语义。
  - 冻结零迁移、Windows YAML 修复与 v1.2 验收标准。
  - 新增 M6-00..M6-06 任务、依赖、里程碑与 v1.2 发布门禁。
- 产出：`design.md` §27；`PLAN.md` M6；跨章节引用同步。
- 验收：设计与计划一致；无代码/运行时/schema 变化；不宣称 ACP/Web 已实现。
- 预估：0.5d
- 备注：2026-12-03 完成。用户确认 v1.2 范围（ACP/Web P0、LRU、事件游标、
  Windows 修复、v1.2 门禁）。`design.md` 新增 §27：ACP v1 瘦客户端只附着
  已有 `serve`，仅文本、拒绝 `mcpServers` 与 client `fs/*`/`terminal/*`，
  `sessionId=acp_<hex>` ↔ `acp:local:<hex>`，`loadSession=false`，审批
  `allow_always` 映射为 `session`；Web chat 走 Local API、默认
  `web:local:default`、token 仅 `sessionStorage`、无 `innerHTML`；事件游标
  `GET /local/gateway/events` 只读 `gateway_events`，不做 local ack/replay；
  LRU 默认 128/45m，仅驱逐 idle、无排队、无订阅、无审批、无子 Agent 的
  actor，软上限并从 SQLite 重开；schema 保持 v5；Windows 样例改单引号 YAML。
  §26.18.7 第 5 条、§26.18.8 删除旧路径条目、§26.18.9 的 v1.2 表述已同步。
  `PLAN.md` 新增 M6-00..M6-06、里程碑、依赖与 v1.2 门禁。无代码/运行时/
  schema 变化；下一步 M6-01。

#### M6-01 Session actor LRU 与健康计数

- [x] 状态：done（2026-12-03）
- 依赖：M6-00
- 设计依据：design.md §27.6、§4、§23；PLAN §6 不变量 1/2
- 内容：
  - 配置 `server.session_cache_size`（0=默认 128，1–10000）与
    `server.session_idle_timeout_seconds`（0=默认 2700，60–86400），更新
    默认值、严格校验、样例与文档。
  - Runtime 为 `runtimeSession` 维护 `lastUsed`；在 Submit/Subscribe/Status/
    Messages/Interrupt/NewSession/命令/审批访问时刷新。
  - 事件总线暴露订阅者计数；LRU 只驱逐 idle、`Pending()==0`、无订阅、
    无 pending approval、无未完成子 Agent 批次的 actor。
  - 获取/创建后按容量驱逐最旧可驱逐项；后台 tick 执行 idle 超时清理；
    删除 map 与 `beginClose` 在同一临界区，close 在锁外；竞争调用重开。
  - 软上限：无可驱逐项时保留超额并记录 warning/计数，不阻塞新会话；
    `/healthz` runtime 检查增加 active sessions/evictions/over-cap（仅计数）。
  - 测试覆盖容量、idle、运行中/排队/订阅/审批/子 Agent 保护、软上限、
    重开历史、关闭与并发 `-race`。
- 产出：LRU 实现、配置、健康计数、测试、文档。
- 验收：默认 128/45m；受保护会话永不驱逐；驱逐后重开保留同一
  conversation/session/历史；`/healthz` 可读；`go test -race` 通过；现有
  attach/serve 行为不回归。
- 预估：2d
- 备注：2026-12-03 完成。`internal/config` 新增 `server.session_cache_size`（0=128，1–10000）与 `server.session_idle_timeout_seconds`（0=2700，60–86400）并更新默认值/严格校验/样例/文档；`internal/app/runtime.go` 为 `runtimeSession` 增加受 `Runtime.mu` 保护的 `lastUsed`，Submit/Subscribe/SessionStatus/Messages/Interrupt/NewSession/lookup 路径刷新，审批经 `touchApprovalSession` 按 approval ID 反查会话；容量在 acquire/create 后同步检查并排除正在获取的 key（避免创建即被自己驱逐），1 分钟 ticker 执行 idle 清理，`evictSessions` 在 `Runtime.mu` 内删 map + `beginClose`、锁外 close，只淘汰 idle、`Pending()==0`、无事件订阅者、无 pending approval、无未完成子 Agent 批次的 actor；`agent/event.Bus.SubscriberCount` 与 `subagent.Manager.HasUnfinishedForParent` 提供保护信号；无可淘汰项时保留超额、仅一次 transition warning 且不阻塞新会话；`/healthz` runtime 检查输出 `sessions N/L; evictions X; over_cap=bool`（仅计数）。测试覆盖容量/重开历史、idle+订阅、软上限、运行中+排队、pending approval、未完成子 Agent 批次、并发访问与激进 idle 清理；`make check`（fmt-check/vet/test/test-race/build）通过。限制：受保护会话可短暂超过软上限；获取与首次使用之间仍存在被其他调用驱逐后重开的窗口（与 §27.6 一致）。

#### M6-02 ACP v1 瘦客户端

- [x] 状态：done（2026-12-03）
- 依赖：M6-00、M6-01；M5-06/M5-12 的 Local API 命令面
- 设计依据：design.md §27.2–§27.3、§27.8
- 内容：
  - 新增 `internal/acp`：按行 JSON-RPC 2.0 编解码、请求 id 路由、串行写、
    大小上限、stdin EOF/SIGINT 清理；不依赖 Agent/Store 具体实现。
  - `cmd/shelton` 增加 `acp` 子命令：只读 profile 配置与 token，构造
    `localapi.Client`；不打开 SQLite、不取 profile 锁、不自动 start serve。
  - `initialize` 能力（v1、loadSession=false、文本-only、无 MCP）；拒绝
    ACP v2/未知方法。
  - `session/new`：cwd 绝对化+符号链接解析后必须等于
    `/local/health.workspace`；拒绝非空 mcpServers；生成 `acp_<hex>` 与
    `acp:local:<hex>`，创建 runtime session 并返回 `_meta`。
  - `session/prompt`：仅 text blocks、≤64 KiB、idle-only；控制面开启时先走
    `/commands`（handled/rejected 直接回复；message/skill 已由命令端点提交，
    ACP 不再调 `/messages`），关闭时仅普通文本；提交前订阅 SSE，按
    turn/session 过滤。
  - update 映射（text/reasoning/tool_call/tool_call_update/审批/压缩/错误）
    与 stopReason（end_turn/cancelled/max_turn_requests；failed 用 JSON-RPC
    error）。
  - `session/request_permission` 桥：once/session/deny；`allow_always` →
    `session`；不暴露 `always`/`confirm`；跨 session 由服务端拒绝。
  - `session/cancel` 调 `/stop`；并发 prompt 返回 busy；错误码按 §27.3.6。
  - 测试：fake Local API 的契约/错误/超限/workspace/mcp/审批/取消；真实
    `serve` + `acp` stdio 端到端（fake provider）；确认无 DB/锁、日志无
    prompt/参数/密钥。
- 产出：ACP 包、CLI、Local API client 扩展、契约与安全测试、文档。
- 验收：§27.9 第 1–2 条；ACP 客户端可完成多轮文本、工具、审批与取消；
  控制面关闭/ssh 后端/workspace 不匹配结构化拒绝；`make check` 与
  `-race` 通过。
- 预估：3d
- 备注：2026-12-03 完成。新增 `internal/acp`：`rpc.go` 按行 JSON-RPC 2.0 编解码（1 MiB 帧上限、超限行排空、保留客户端 id 原字节、串行 `frameWriter`、批量请求拒绝），`server.go` 分离 stdin 读取与请求分发、任务跟踪与 5s 关闭宽限、`initialize`（仅 v1、loadSession/图片/音频/嵌入上下文/MCP 全 false、`authMethods: []`）、`session/new`（绝对 cwd + EvalSymlinks 后必须等于 `/local/health.workspace`，空 workspace/ssh → `-32001`，非空 mcpServers → `-32602`，crypto/rand 生成 `acp_<32 hex>` / `acp:local:<32 hex>` 并返回 `_meta`），`prompt.go`（仅 text 块、总文本 ≤64 KiB、idle-only、每 session 单 in-flight prompt、订阅 SSE 先于 `/commands`、message/skill 不再调 `/messages` 以免重复提交、handled/rejected 直接发 chunk、控制面关闭时斜杠输入 `-32001`、按 turn + 已知 runtime session id 过滤、压缩子段跟随、`turn.finished`/`session.error`/流关闭映射、错误摘要脱敏 ≤300 B、tool 参数不转发、tool 文本脱敏截断 ≤8 KiB；`session/request_permission` 仅 once/session/deny，`approval.resolved` 按 approval id 清除，超时/客户端取消/错误回复/EOF 一律 deny，404/409 视为已解决；`session/cancel` 与 ctx 取消 best-effort `/stop` 并返回 `cancelled`）。`internal/localapi` 的 `/local/health` 新增 `workspace` 加法字段与 `Options.Workspace`；`internal/app/serve.go` 仅在 local/docker 后端以绝对 workspace 填充，新增 `app/local_client.go` 复用 `attachClient` 提供薄客户端构造。`cmd/shelton/acp.go` + `main.go` 接线：`--home/--profile/--config/--socket/--server/--token/--token-file`（socket 与 server 互斥），不打开 SQLite、不取 profile 锁、不自动启动 serve；stdout 仅协议帧，诊断写 stderr。测试：`internal/acp` 以 httptest fake Local API 覆盖 initialize/协议错误/1 MiB 超限/string id/workspace 相等与符号链接/子目录/相对路径/缺失路径/mcpServers/ssh 空 workspace/不可达 runtime、prompt 流式映射与参数不泄漏、不重复提交、handled/rejected、控制面关闭、busy/并发 prompt、审批选项与 once/session/deny/取消/错误/空结果映射、approval.resolved 与迟到响应、跨 session/turn 过滤、压缩子段、terminal 状态映射与密钥脱敏、session.error、cancel、参数校验（空块/非文本/超 64 KiB 及恰好 64 KiB）、EOF deny/`/stop`、SSE 关闭错误；`cmd/shelton` 新增真实 `serve` + `acp` stdio e2e（fake provider、临时 home/workspace、Unix socket）：initialize、session/new、prompt 收到 `reply-1` 与 `end_turn`、provider 收到 prompt、`/local/sessions/{key}/messages` 可读同一历史、stderr 不含 prompt/API key、关闭 stdin 后 acp 与 serve 均干净退出；`go test -race ./internal/acp/ ./cmd/shelton/` 通过。文档：`design.md` §27.3.1 补充 CLI 连接覆盖参数，§27.3.4 修正 message/skill 不再二次提交；新增 `docs/acp.md` 并更新文档索引/README/CHANGELOG/limitations。`make check` 通过。限制/偏差：无 loadSession/history 重放、无 ACP MCP 与 client fs/terminal 能力、仅文本；审批本地安全网超时 5m30s 未做加速单测（Broker 侧的 `approval.resolved` 路径已测）；ACP 只连接本地 socket/TCP，不支持远端；不新增表/迁移。

#### M6-03 Web chat shell

- [x] 状态：done（2026-12-03）
- 依赖：M6-00、M6-01；M5-06/M5-12 的 Local API 命令面
- 设计依据：design.md §27.4、§27.8；§26.18.9
- 内容：
  - `web/` 增加 chat 面板：token 仅 `sessionStorage`；健康/feature/workspace
    探测；默认 key `web:local:default`，允许合法 key 切换。
  - 加载 `/local/sessions/{key}` 与 `/messages`；用 `fetch` + Authorization
    读取 `/local/events` SSE；重连后重拉历史。
  - 发送走 `/commands`（feature 开启）或 `/messages`（降级）；渲染文本增量、
    工具状态、审批卡片、错误；停止/新会话；审批 once/session/deny。
  - 全部输出用 `textContent`/`pre`，禁用 `innerHTML`/第三方脚本；无 cookie/
    localStorage/URL token；不直接访问 SQLite。
  - 测试：静态资源/CSP/无 innerHTML 扫描；Go httptest 覆盖 token/feature/
    降级路径；浏览器回环 TCP 手工或脚本验收并记录。
- 产出：chat 静态资源、必要的 Local API 接线、测试与文档。
- 验收：§27.9 第 3 条；控制面开启/关闭两条路径可用；审批与停止/新会话
  正常；无 XSS/密钥泄漏；现有 Dashboard 只读页面不回归。
- 预估：2.5d
- 备注：2026-12-03 完成。`web/static/app.js`/`index.html`/`style.css` 新增 Chat 面板：token 只经表单写入 `sessionStorage`（无 cookie/localStorage/URL token），`/local/health` 探测 `control_plane`/`workspace`，默认 key `web:local:default` 并按至少两段 `[A-Za-z0-9._-]+` 校验切换；启动加载 `/local/sessions/{key}` 与 `/messages?limit=100`，用 `fetch` + Authorization 读取 `/local/events?session=` SSE（generation 失效、1s→5s 重连、重连与 `turn.finished` 后重拉历史、`context.compressed` 跟随子段）；控制面开启时发送走 `/commands`，`message`/`skill` 已由命令端点提交、前端不再 POST `/messages`（避免双 turn），`handled`/`rejected` 仅展示响应文本，审批 once/session/deny 正常；降级（无 `control_plane` feature）时纯文本走 `/messages`、斜杠命令客户端拒绝并提示。渲染流式文本、thinking、工具 started/progress/finished、审批卡片、压缩提示、错误、Stop 与 New session，全部 `el()`/`textContent`/`pre`，无 `innerHTML`/`insertAdjacentHTML`/`outerHTML`/`document.write`/`EventSource`/第三方脚本；CSP 不变。测试：`internal/dashboard` 静态安全扫描（chat 标记、禁止模式、要求 sessionStorage 与 Local API 端点）；`internal/localapi` `TestWebChatFlowFeatureAndDegradedPaths`（匿名 401、feature/workspace、`/commands` message 单次 runtime 提交、无 Commands 时 `/commands` 404 与 `/messages` 202）；`cmd/shelton` 新增 opt-in `TestWebChatBrowserSmoke`（`SHELTON_WEB_BROWSER_SMOKE=1`，真实二进制 serve + fake OpenAI SSE provider + headless Chrome DevTools pipe）：控制面路径审批 once→工具→回复、New session、Stop 取消（provider 3 请求/1 工具调用/canceled=1），降级路径 `/messages` + `/status` 拒绝，本机 PASS（4.29s）。文档：新增 `docs/web-chat.md`，更新 README/docs 索引/CHANGELOG/limitations/ARCH/testing/CLAUDE。`make check`、`go test -race ./...`（含未缓存 `-race ./internal/dashboard ./internal/localapi ./cmd/shelton`）与 Markdown 链接/围栏检查通过。限制：纯文本、100 条历史、单 key、需回环 TCP、不写 `gateway_inbox`/`gateway_outbox`、浏览器验收仅 Chrome headless 且 opt-in；下一步 M6-04。

#### M6-04 本地 gateway 事件游标

- [x] 状态：done（2026-12-03）
- 依赖：M6-00；M5-10 的 `EventCursor`、M5-12 的 Local API 接线
- 设计依据：design.md §27.5、§26.10、§26.14
- 内容：
  - `GET /local/gateway/events`：bearer、必填合法 session key、cursor
    （`evt_<seq>`）、limit 1–1000（默认 100）；仅控制面开启时挂载。
  - 复用 `gateway.EventCursor.Read`；响应含 events/cursor/has_more/reset/
    oldest_seq/latest_seq；投影仅 seq/event_id/type/channel/session_key/
    summary/created_at。
  - 不返回 principal/inbox/outbox/payload/原始错误；不创建 session、不触发
    turn、不写数据库；控制面关闭返回 404。
  - `localapi.Client` 增加方法与类型；测试覆盖分页、过滤、Reset、空投影、
    裁剪、超前 cursor、非法 cursor、无认证、关闭开关与投影脱敏。
- 产出：端点、客户端方法、测试、文档。
- 验收：§27.9 第 4 条；与 `EventCursor` 语义一致；无聊天重放/ack 宣称。
- 预估：1d
- 备注：2026-12-03 完成。`internal/localapi` 新增 consumer-side `GatewayEvent`/`GatewayEventPage`/`GatewayEventReader` 与 `GET /local/gateway/events`：bearer 由既有中间件继承；`session` 必填并调用 `session.ValidateKey`；`cursor` 取 `evt_<seq>`（空白 trimmed）；`limit` 1–1000 默认 100，非法值 400；reader 为 nil（控制面关闭）时返回结构化 404 且不读投影。`internal/app/local_gateway_events.go` 将 `gateway.EventCursor.Read` 适配为 Local API 类型，只投影 seq/event_id/type/channel/session_key/summary/created_at（不转发 principal/inbox/outbox/payload），并把 `GATEWAY_INVALID_ENVELOPE` 映射为 `invalid_input`、其余为 internal。`serve.go` 在 `plane != nil`（控制面开启）时构造 cursor 并传给 Local API。`localapi.Client.GatewayEvents(ctx, key, cursor, limit)` 新增。测试：localapi fake reader 覆盖匿名 401、缺 session/非法 key、limit 0/1001/非数字、cursor 透传、默认 limit 100、空 cursor 省略、reader 错误 400、关闭 404 与响应禁词；app 真实 SQLite store 覆盖会话过滤、分页与 has_more、超前 cursor Reset、裁剪后旧 cursor Reset、空投影、非法 cursor 400、投影脱敏（principal/inbox/outbox/payload 与具体 id 不出现）；真实 `serve` + curl 手工确认开启 200（空页 cursor/bounds 正确）、匿名 401、非法 key 400、`gateway.control_plane.enabled=false` 404。文档：`docs/m2-observability.md` §6、`docs/testing.md` §3.10，更新 README/CHANGELOG/limitations/ARCH/CLAUDE。`make check`、未缓存 `go test -race ./internal/gateway/ ./internal/localapi/ ./internal/app/` 与 Markdown 链接/围栏检查通过。限制：事件游标只是 `gateway_events` 观测投影读取面，不是聊天消息重放，也不提供 local ack/replay；仅控制面开启时可用；单页上限 1000，无跨 session 聚合。下一步 M6-05。

#### M6-05 Windows 配置 smoke 修复

- [x] 状态：done（2026-12-03）
- 依赖：M6-00
- 设计依据：design.md §27.7、§27.11；`docs/v1.1-release-checklist.md` §5.1
- 内容：
  - `config.example.yaml` 中所有 `${SHELTON_HOME}` 路径改为 YAML 单引号，
    避免 Windows 路径反斜杠在双引号标量中触发 `\U` 非法转义。
  - 检查测试/fixture 中同类双引号写法；必要时改为单引号或块标量。
  - 增加 `SHELTON_HOME` 为 Windows 风格路径时的配置加载测试；确认
    Linux/macOS 解析不变。
  - 恢复 `Release smoke (windows-latest)`；若 CI 环境仍有限制，记录明确
    原因与替代验证。
- 产出：配置样例/测试修正、CI 结果、文档记录。
- 验收：Windows 路径插值下 `config.example.yaml` 可解析；Windows release
  smoke 通过（或平台限制被记录）；其他平台不回归。
- 预估：0.5d
- 备注：2026-12-03 完成。`config.example.yaml` 中所有 `${SHELTON_HOME}` 路径
  （`server.socket`、`security.protected_paths`、`logging.file`/`audit_file`）与
  MCP 注释中的 `${HOME}` 示例改为 YAML 单引号；文件头注明 Windows 反斜杠在
  双引号标量中会成为 `\U` 非法转义。`cmd/shelton` 的 8 个集成/演示测试夹具
  （release smoke、chat、web chat、soak、M3、ACP、M2、崩溃恢复）同步改单引号。
  新增 `internal/config` 的 `TestExampleConfigLoadsWithWindowsStyleHome`：以
  `C:\Users\runneradmin\AppData\Local\shelton` 为 home 加载真实
  `config.example.yaml`，断言 socket/logging/protected_paths 插值后保留反斜杠；
  Linux 上会先经 `filepath.Abs` 加前缀，但同样的 `\U` 序列仍能触发旧双引号
  失败，因此该测试也是回归守卫；`TestExampleConfigLoadsAndValidates` 保持
  Linux/macOS 行为不变。`.github/workflows/ci.yml` 移除 smoke matrix 的
  `best_effort`/`continue-on-error`，Ubuntu/macOS/Windows 均为必过项；Windows
  job 覆盖构建、版本与最小对话，原生进程树限制仍记录在 `docs/windows.md`。
  文档同步：`docs/windows.md`（单引号说明、CI 必过）、`docs/release.md`、
  `docs/configuration.md`（§1.2 插值说明与全部示例）、`docs/security.md`、
  `README.md`、`design.md` 附录 A、`CHANGELOG.md`、`docs/limitations.md`、
  `ARCH.md`、`docs/testing.md`、`docs/README.md` 与 v1.1 发布记录注记。
  验证：`go test ./internal/config -run TestExampleConfigLoads -count=1 -v`、
  `go test ./cmd/shelton -run '^TestReleaseSmoke$' -count=1`、`make check` 与
  Markdown 链接/围栏检查通过。限制：本机无法运行 Windows runner，
  `windows-latest` 的实际通过需下一次 CI 运行确认；该 job 只覆盖发布冒烟，
  完整 Windows 单元/安全路径语料仍不在 CI 内。下一步 M6-06。

#### M6-06 v1.2 集成与门禁

- [x] 状态：done（2026-12-03）
- 依赖：M6-01..M6-05
- 设计依据：design.md §27.9
- 内容：
  - M6 集成 demo：真实 `serve` + fake provider，覆盖 ACP 多轮/工具/审批/
    取消、Web 聊天、gateway 事件游标、LRU 驱逐/重开。
  - 零迁移验证：v1.1 数据库直接启动 v1.2，schema 仍 v5；备份/恢复与
    `doctor`；v1.2 数据可被 v1.1 打开。
  - 回归：CLI/attach/Telegram/Webhook/cron/subagent；控制面开启/关闭；
    LRU 在 attach/SSE/审批/运行中场景不误驱逐。
  - 安全：ACP workspace 逃逸/mcpServers/非文本/跨 session 审批；Web token/
    XSS/无 DB；游标投影无 principal/queue/payload。
  - 发布材料：CHANGELOG、v1.2 发布说明/检查清单、README/docs/
    limitations 更新；明确未实现项。
  - 门禁：`make check`、`go test -race ./...`、15s soak、安全语料、
    Markdown 检查；Windows smoke（M6-05）。
- 产出：集成 demo、门禁报告、文档与 v1.2 release candidate。
- 验收：§27.9 全部满足；无已知 P0；v1.2 与 v1.1 回滚安全。
- 预估：1.5d
- 备注：已完成（2026-12-03）。`cmd/shelton/m6_demo_test.go` 新增
  `TestM6GateDemo`（真实二进制 `serve` + fake provider：Web chat
  `/commands`+SSE 单次提交、gateway 事件游标原始投影、ACP
  initialize/workspace/mcpServers/非文本拒绝、多轮历史、LRU 驱逐与重开、
  `terminal` 工具审批 once、`session/cancel`、零迁移
  `doctor`/`backup`/`restore`）与 `TestM6VersionInterop`（v1.1.0 二进制
  `doctor`/`session search`）；新增 `scripts/m6-gate.sh`/`make m6-gate`，无
  `v1.1.0` tag 时互开子项显式 SKIPPED。验证：`make check`、未缓存
  `go test -race -count=1 ./...`（41 个有测试的包全部 ok）、`make m6-gate`
  （demo 1.27s、互开 1.06s）、15s soak（60 turns/0 失败/usage 60/WAL 0/
  DB 376 KiB）、M5 安全语料七类、v1.2 ACP/Web/游标/LRU/回滚测试、Markdown
  58 文件 0 错误；无 P0。门禁期修复两处测试夹具：ACP fake Local API SSE
  改为每连接独立 fan-out（原共享 channel 在 race 下偶发吞事件），demo 在
  后续 prompt 前轮询 idle（遵循 §27.3.4，`turn.finished` 可能先于 actor
  变 idle）；生产代码未改。文档新增 `docs/release-notes-v1.2.0.md`、
  `docs/v1.2-release-checklist.md`、`docs/m6-gate-report.md`，更新
  CHANGELOG/README/ARCH/docs/acp/testing/limitations/README 索引与 CLAUDE。
  限制：真实 Docker/SSH/macOS/Windows/WSL/干净 VM、真实
  Telegram/Webhook、systemd reboot、72h soak、离机备份与 v1.1 真实归档
  回滚留发布日；v1.1 严格 YAML 解码，回滚前需移除 v1.2 专属配置键
  `server.session_cache_size`/`server.session_idle_timeout_seconds`，数据库
  无需降级。

**M6 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M6-A 设计冻结 | M6-00 | §27 定稿，M6 任务与门禁就绪 |
| M6-B 本地连续性 | M6-01、M6-04、M6-05 | LRU、事件游标、Windows smoke |
| M6-C 多入口 | M6-02、M6-03 | ACP 与 Web chat 可用 |
| M6-D 发布 | M6-06 | v1.2 集成、回归与发布材料 |

**M6 依赖与并行**：

- M6-00 完成后，M6-01、M6-04、M6-05 可并行。
- M6-02 依赖 M6-01（idle/驱逐语义）与 Local API；协议骨架可先于 M6-01
  后半段开始。
- M6-03 依赖 M6-01；事件游标不是 Web chat 的硬依赖。
- M6-06 依赖全部任务；预计总工期约 10.5 人日。

**v1.2 发布门禁**：

- [x] ACP v1 入口可用且只附着已有 `serve`；无第二 runtime/SQLite/锁。
- [x] Web chat shell 经 Local API 完成聊天/审批/停止/新会话；无直接 DB。
- [x] `GET /local/gateway/events` 语义、脱敏与关闭开关行为符合 §27.5。
- [x] Session actor LRU 默认 128/45m，受保护会话不驱逐，重开历史不丢。
- [x] 零迁移：schema 仍 v5；v1.1/v1.2 数据库可互开；备份/恢复通过。
- [x] Windows `config.example.yaml` 可解析；v1.2.0 的 SQLite URI 启动缺陷
  由 v1.2.1 修复，`windows-latest` `TestReleaseSmoke` 在 CI 与发布 workflow
  实际通过，并成为 `publish`/`docker` 的前置门禁。
- [x] CLI/attach/Telegram/Webhook/cron/subagent 不回归；`make check`、
  `go test -race ./...`、15s soak、安全语料与 Markdown 检查通过。
- [x] 文档明确 ACP/Web 用法、workspace/文本限制、本地同步边界、LRU 配置、
  游标语义与未实现项。

---

### M7：可靠运营（v1.3，v1.2 之后）

**版本定位**：v1.3 不增加新入口、平台或 Provider，不新增数据库迁移；把
已有预算配置变成硬保护，补齐会话清理与标准指标，使 Shelton 可长期运营。
详细契约见 `design.md` §28。

**P0 范围**：预算硬保护（M7-01）、会话生命周期（M7-02）、Prometheus 指标
与可配置限制（M7-03）。

**P1 范围**：保留期与磁盘治理（M7-04）、attach 命令对齐（M7-05）。P1 延期
需用户明确同意，并在发布说明与 `PLAN.md` 记录。

**仅评估**：legacy 本地同步路径删除，不在 v1.3 实现。ACP `session/load`
原为评估项，因编辑器重启后无法恢复会话的缺陷，于 2026-12-04 经用户确认
提前实现（M7-07）。

**非目标**：新平台/Provider、Web 搜索/抓取、多模态、远程 MCP、子 Agent
深度/树级预算、多租户/RBAC、serve 期间在线删除、Prometheus 第三方依赖、
新的 SQLite 迁移。

**约束**：

- 零迁移：schema 保持 v5；v1.2/v1.3 数据库互开。
- 新配置键只做加法；v1.2 严格 YAML，回滚前必须移除 v1.3 专属键。
- 预算、删除与指标不得泄漏 prompt、消息正文、工具参数或密钥。
- 现有默认值不变；唯一行为变化是预算从“仅展示”变为“强制执行”。

#### M7-00 设计冻结与任务切分

- [x] 状态：done（2026-12-03）
- 依赖：无
- 设计依据：design.md §28
- 内容：
  - 冻结预算语义：token 按 turn、成本按 conversation（压缩不重置）、
    80% 警告、模型调用边界检查与 `budget_exceeded` 终止。
  - 冻结会话 `list/show/delete`：只读在线、删除离线、`--yes`/
    `--dry-run`、conversation 级联、FTS/绑定/cron/子 Agent 处理与审计。
  - 冻结 `GET /local/metrics`：bearer、手写 Prometheus 文本、低基数
    指标名/标签、部分采集失败降级与零写入。
  - 冻结 gateway 限流/容量/健康阈值/保留期配置结构、默认值与回滚条件。
  - 冻结 P1 范围与仅评估项；新增 M7-00..M7-06、依赖、里程碑与 v1.3 门禁。
- 产出：`design.md` §28；`PLAN.md` M7；§24/§27.10 的 v1.3 指引同步。
- 验收：文档评审通过；无代码、运行时或 schema 变化。
- 备注：2026-12-03 完成。用户确认 v1.3 范围与默认值（强制现有预算、
  conversation 级成本、conversation 级离线删除、手写 Prometheus 文本）。
  `design.md` 新增 §28（预算 28.2、会话 28.3、指标 28.4、可配置限制
  28.5、P1 28.6/28.7、评估项 28.8、验收 28.9 与决策 28.11）；`PLAN.md`
  新增 M7 章节与门禁。无代码/运行时/schema 变化；下一步 M7-01。

#### M7-01 预算硬保护

- [x] 状态：done（2026-12-06）
- 依赖：M7-00
- 设计依据：design.md §28.2
- 内容：
  - `agent.Runner` 增加 turn token 上限、conversation 成本上限与
    conversation 用量读取接口；turn 开始时从 `usage_events` 按
    `sessions.conversation_id` 汇总成本（含压缩段），读取失败 fail-closed。
  - 每次模型调用前检查，越界以 `budget_exceeded` 终止并追加确定性预算
    摘要；响应后累加，工具调用越界时不执行工具，按取消路径写
    `CANCELED` 结果再终止。
  - token 统计覆盖主循环与压缩摘要调用；成本统计覆盖 conversation 内
    全部已记录 usage。
  - 80% 警告（每 turn/维度一次）、`budget.exceeded`/`budget.cost_unknown`
    事件与审计、进程内计数；未知 pricing 降级为 token-only 并让 `doctor`
    warn。
  - chat、Runtime/serve、gateway、cron 与 subagent 装配配置；`/status`
    可选展示本轮用量，不改变协议（可选部分未实现，协议不变）。
  - 测试：边界、跨 turn/压缩累计、子 Agent 独立、`0` 关闭成本、未知
    定价、工具越界序列、各入口 app 级与 `-race`。
- 验收：§28.2.4 全部满足；审计/事件无正文；无 schema 变化。
- 备注：2026-12-06 完成。`internal/agent/runner.go` 实现 `turnBudget`
  （token 先于 cost 判定，`Usage.Total()` 只累加 input+output）、turn
  开始读取 conversation 基线、模型调用/压缩摘要后累加、工具越界走
  `finishBudget`（assistant tool-call + 全部 `CANCELED` 结果 + 确定性摘要）、
  最终回答越界仍 `completed`；`BudgetCounters` 进程计数；
  `budget.warning`/`budget.exceeded`/`budget.cost_unknown` 事件与审计行只含
  dimension/used/limit/percent。`internal/store/sqlite/usage.go` 新增
  `ConversationUsage`（按 `sessions.conversation_id` 汇总，含压缩段）。
  `Runtime`/chat/cron/subagent 共用配置与计数，cron 以摘要为输出、subagent
  加 `[budget reached]` 前缀；gateway `budget_exceeded` 改为投递持久化的
  预算摘要（无摘要时才回退通用提示）。`shelton doctor` 新增成本定价检查
  （未定价模型 warn，不阻断）。测试：`internal/agent/budget_test.go` 覆盖
  等于/超过边界、跨 turn/压缩段成本、`0` 关闭、未知定价、读取失败
  fail-closed、选项校验与无正文；`internal/app/budget_app_test.go` 覆盖
  chat、Local API/serve、cron、subagent 与 Telegram/Webhook 控制面两个维度
  （token 越界摘要与下一 turn 成本基线立即终止，模型仅 1 次调用）。
  文档更新 configuration/limitations/faq/README 与 `config.example.yaml`。
  零迁移，schema 仍 v5。

#### M7-02 会话生命周期 CLI

- [x] 状态：done（2026-12-06）
  备注：`list/show` 使用 `OpenReadOnly`、不取 profile 锁，serve 运行时可执行；
  `delete` 持独占锁并要求 `--yes`（`--dry-run` 免 `--yes`），与执行共享同一
  选择逻辑；单事务按 §28.3.2 级联 conversation 及压缩/子 Agent 子孙，活跃子
  Agent 或非终态 gateway 队列行整体拒绝、失败回滚；提交后写无正文
  `session.deleted` 审计。零迁移，schema 仍 v5。
- 依赖：M7-00
- 设计依据：design.md §28.3
- 内容：
  - 扩展 `shelton session`：`list`（limit/source/json）、`show`
    （session id 或绑定 key）、`delete`（`--session`/`--conversation`、
    `--yes`、`--dry-run`、`--json`）。
  - `list/show` 经 `OpenReadOnly` 在 serve 运行时只读可用；`delete` 持
    profile 锁并要求停 serve，缺 `--yes` 拒绝。
  - Store 新增会话解析、只读元数据/usage 聚合与 conversation 级删除事务；
    按 §28.3.2 处理 messages/FTS、sessions、usage_events、绑定、approvals、
    tool_audit、cron_runs、gateway 队列/绑定与 subagent_jobs；非终态子
    Agent 或队列行拒绝删除。
  - `session.deleted` 审计（计数、无正文）；`--dry-run` 与执行共享选择
    逻辑；失败无部分删除。
  - 测试：在线只读、锁冲突、dry-run 零写入、FTS 清理、级联、拒绝矩阵、
    审计脱敏、v1.2 互开与备份/恢复。
- 验收：§28.3.4 全部满足；CLI 帮助与文档更新。

#### M7-03 Prometheus 指标与可配置限制

- [x] 状态：done（2026-12-06）
  - 备注：Local API 新增 Bearer 认证的 `GET /local/metrics`
    （`text/plain; version=0.0.4; charset=utf-8`，手写 exposition，5s 上限，
    只读零写入）；`internal/app/metrics.go` 采集 build/uptime、session LRU、
    turn 状态、预算计数、gateway inbox/outbox 状态与最老待处理、渠道健康、
    限流拒绝与 cron job 状态，控制面/cron 关闭时省略对应分组，单源失败只递增
    `shelton_metrics_collect_errors_total{source}` 并仍返回 200；标签仅为固定
    枚举/渠道名/build 信息。新增 `gateway.control_plane.limits`（13 字段，
    默认等于 v1.2 硬编码值，`0` 取默认，越界被 `config validate` 拒绝）并装配
    到 limiter、inbox/outbox 容量、`/healthz` backlog/oldest 阈值与
    `RetentionPolicy`；v1.2 默认行为不变，回滚需删除整个 `limits` 块。测试：
    config 默认/越界/加载、localapi 认证/格式/方法/404、app 冻结指标集与真实
    store 计数、单源失败、关闭降级、并发 scrape、limits 映射与 limiter 接线；
    零迁移，schema 仍 v5。下一步 M7-04。
- 依赖：M7-00、M7-01（预算计数）
- 设计依据：design.md §28.4、§28.5
- 内容：
  - Local API 新增 `GET /local/metrics`：继承 bearer 认证，返回
    `text/plain; version=0.0.4`；手写 exposition，无新依赖。
  - app 侧采集器聚合 Runtime（active/over_cap/evictions/turn 状态/预算
    计数）、Store（inbox/outbox 状态计数、最老等待、cron job 状态）与
    gateway（渠道健康、限流次数）；每源失败跳过并递增
    `shelton_metrics_collect_errors_total`，5s 总超时，零写入。
  - 指标名/标签按 §28.4.2 冻结；禁止用户标识与正文；控制面/cron 关闭时
    正确降级。
  - 配置新增 `gateway.control_plane.limits`（限流、容量、健康阈值、保留
    期）；零值取默认、越界拒绝；装配 `InboundLimiter`、
    `CreateGatewayInbox/Outbox`、`/healthz` 阈值与 `RetentionPolicy`。
  - 测试：认证/方法/格式/标签基数、与真实状态一致、关闭降级、采集失败、
    并发 scrape、配置默认/非法值/回滚说明。
- 验收：§28.4.3 与 §28.5 满足；v1.2 默认行为不变。

#### M7-04 保留期与磁盘治理（P1）

- [x] 状态：done（2026-12-06）
- 依赖：M7-00、M7-03（保留期配置）
- 设计依据：design.md §28.6
- 内容：
  - `context.artifact_ttl_days` 生效：启动后与每 6 小时清理过期 artifact
    普通文件，跳过符号链接；失败 best-effort。
  - 新增 `logging.audit_retention_days` 与 `cron.run_retention_days`，
    保留当天审计文件；只删终态 cron run；有界批量与短事务。
  - `shelton doctor` 增加 DB+WAL/artifacts/审计/checkpoints 容量报告与
    warn 阈值，不自动删除。
  - 测试：TTL 边界、符号链接、当天文件保护、cron 终态过滤、doctor 报告、
    配置禁用/默认与 `-race`。
- 验收：安全清理且不触碰用户消息/usage/记忆；文档更新。
- 完成备注：`internal/app/retention.go` 的 janitor 在 `serve`（gateway
  recovery 之后）与 standalone `chat` 启动后立即执行一次，之后 artifacts
  每 6 小时、审计/cron 每 24 小时；`observability.PruneAuditLogs` 只匹配
  `<prefix>-YYYY-MM-DD.jsonl` 且永不删除当天文件；`Store.PruneCronRuns`
  保留每个 job 的最近一次终态结果与全部 `running` 行，1000 行有界批次。
  `doctor` 新增只读 `capacity` 检查（合计 >2 GiB warn、200k 条目上限、
  不删除）。新增 `retention.prune` 审计仅含计数；测试覆盖 TTL 边界/符号
  链接/当天文件/cron 过滤/批量/默认值以及消息、usage、MEMORY/USER 不被
  触碰。零迁移，schema 仍 v5；`make check` 通过；下一步 M7-05。

#### M7-05 attach 命令对齐（P1）

- [x] 状态：done（2026-12-06）
- 依赖：M7-00；M5-06 的 Local API 命令面
- 设计依据：design.md §28.7
- 内容：
  - attach 经既有 `/commands` 增加 `/compact`（idle-only）与只读
    `/skills`、`/memory`；复用 CommandService 与 `CommandResponse.text`，
    不新增端点/事件。
  - `/model`、`/resume` 继续仅 standalone chat，`/help` 与文档说明差异。
  - 测试：attach TCP e2e 覆盖压缩、技能/记忆输出、运行中拒绝与降级路径。
- 验收：三命令行为与 standalone 一致；协议不变。
- 完成备注：`localCommandPlane` 注册 `handleCompact`/`handleSkills`/
  `handleMemory`；格式化抽到 `internal/app/command_format.go`
  （`skillsListText`/`memorySummaryText`/`compactSummaryText`），standalone
  chat 与 attach 共用同一字节输出。`/compact` 经 `runtime.session` →
  `Actor.Compact`，压缩后刷新 `effect.sessionID`、清理旧段审批并跟随新段；
  运行中由 CommandService 的 idle-only 策略返回既有 busy 文案。
  `CommandServiceOptions.HelpSuffix` 为本地命令面追加
  “`/model, /resume and /skills reload are only available in standalone
  chat.`”，不改注册表。attach 客户端仅为 `/compact` 使用 5 分钟超时（摘要
  模型调用可能超过普通命令 15 秒），控制面关闭时三个命令被客户端拒绝。
  测试：`TestLocalCommandPlaneReadOnlyAndCompactCommands`（平面输出/压缩/
  binding/审批清理）、`TestAttachControlPlaneCompactSkillsMemory`（TCP e2e
  两轮 → `/skills`/`/memory` → 运行中拒绝 → 空闲压缩 → 新段）、
  `TestAttachDegradedRejectsControlPlaneCommands`（降级提示与零 provider
  调用）、gateway help suffix 测试。零迁移，schema 仍 v5；`make check`、
  `make m6-gate` 与 Markdown 检查通过；下一步 M7-06。

#### M7-06 v1.3 集成与门禁

- [x] 状态：done（2026-12-06；本机与发布日门禁全部通过，v1.3.0 已发布；
  真实平台/72h soak 人工验收仍留发布后执行）
- 依赖：M7-01..M7-05（P1 经确认可延期）
- 设计依据：design.md §28.9
- 内容：
  - `cmd/shelton/m7_demo_test.go`：真实 `serve` + fake provider 覆盖预算
    越界终止与工具不执行、80% 警告、`/local/metrics` 认证与格式、会话
    list/dry-run/delete（serve 停止后）与 FTS 清理、cron/subagent 预算。
  - `TestM7VersionInterop`：v1.2 二进制打开 v1.3 profile；`doctor`/
    `backup`/`restore`；schema 仍 v5。
  - 新增 `scripts/m7-gate.sh` 与 `make m7-gate`；15s soak、安全语料、
    Markdown 检查。
  - 文档：CHANGELOG、v1.3 发布说明/检查清单、configuration/observability/
    security/limitations/README/ARCH/CLAUDE；明确预算语义、删除不可恢复、
    指标名称/标签、回滚需移除新配置键。
- 验收：§28.9 全部满足；无 P0；发布材料可复现。
- 备注：2026-12-06 完成。`cmd/shelton/m7_demo_test.go` 的 `TestM7GateDemo`
  以真实 `serve` + fake provider + 回环 TCP 覆盖：匿名/错误 token 的
  `/local/metrics` 401 与正确 token 的 200/内容类型/冻结指标分组、无密钥与
  prompt 泄漏；80% `budget.warning`；预算越界 `budget.exceeded`、工具文件未
  创建、确定性摘要；子 Agent 与 cron 共享预算计数并分别产生
  `[budget reached]` 通知和成功 run；SIGTERM 退出 0；serve 停止后
  `session list --json`/`session search`/`delete --dry-run`（零写入）与真实
  级联删除（计数与 dry-run 一致、FTS 归零、`session.deleted` 审计）；审计
  含 `budget.warning`/`budget.exceeded`/`subagent.completed`/`cron.run.end`
  且不含 prompt 正文；`doctor --json` 无 error 且 schema 5。`TestM7VersionInterop`
  以 `SHELTON_M7_V12_BIN` 指定的 v1.2.2 二进制打开 v1.3 profile，验证
  `doctor`/`session search`/`backup`，再由 v1.3 `restore` 并确认数据仍可
  检索。`scripts/m7-gate.sh` 在存在本地 `v1.2.2` tag 时自动构建互开二进制，
  否则显式 skip；`make m7-gate` 已接入 Makefile。
  验证结果：`make check`（fmt-check/vet/test/test-race/build）exit 0；
  `go test -race -count=1 ./...` 全包 exit 0（`cmd/shelton` 25.0s、
  `internal/app` 106.6s）；`make m7-gate`（demo 2.46s/互开 1.42s）；
  15s soak（60 turns/0 失败/WAL 0）；安全语料（`TestM1Security*` 与
  `TestM5SecurityCorpus` 七类）通过；`make m6-gate`（demo 1.51s/互开
  1.28s）回归通过；Markdown 链接/围栏检查（64 个文件）通过。无 P0。
  文档：CHANGELOG `[1.3.0]`、`docs/release-notes-v1.3.md`、
  `docs/v1.3-release-checklist.md`、README/ARCH/docs/PLAN/CLAUDE 同步；
  明确预算边界、删除不可恢复、指标名称/标签、回滚需移除新配置键。
  零迁移，schema 仍 v5。发布日（2026-12-06）：`make release VERSION=v1.3.0`
  生成五平台归档并通过 `sha256sum -c`、`release-smoke`、`deploy-smoke`
  （systemd SIGKILL 重启）与 `upgrade-smoke`（v0.9.0-upgrade-smoke →
  v1.3.0）；tag `v1.3.0` → `da46091`，Release run `47622668098` 的 verify/
  verify-windows/publish/docker 全部 success，GitHub Release 7 个资产与
  GHCR `ghcr.io/victorllm/shelton:v1.3.0`/`latest` 已发布，Release 正文使用
  `docs/release-notes-v1.3.md`。剩余真实 Docker/SSH/Telegram/Webhook/
  macOS/Windows/WSL、干净 VM、systemd reboot、72h soak 与离机加密备份为
  发布后人工验收。

#### M7-07 ACP `session/load` 与有界历史重放（补丁）

- [x] 状态：done（2026-12-04）
- 依赖：M6-02（ACP v1 瘦客户端）；不依赖其他 M7 任务
- 设计依据：design.md §27.3.7、§28.1
- 背景：编辑器（Paseo 等）在 ACP 进程重启后按 `agentCapabilities.loadSession`
  恢复；此前 Shelton 广告 `false`，客户端报 “does not support ACP session
  resume”。根因是 ACP session 只存在于进程内，需从持久绑定恢复。
- 内容：
  - `initialize` 广告 `loadSession: true`；新增 `session/load`：
    `acp_<32 hex>` → `acp:local:<hex>` 严格映射，cwd/mcpServers 与
    `session/new` 同样校验。
  - Local API 新增只读 `GET /local/sessions/{key}/exists`（不创建会话）；
    未知 id 返回 `-32602`，旧 serve 404 → `-32001`。
  - 经 `GET .../messages?limit=100&max_text_bytes=4096` 以
    `user_message_chunk`/`agent_message_chunk` 重放最近展示消息；工具/
    审批/更早历史不重放；响应 `{}`；重复 load 不二次重放。
  - `GET .../messages` 的 `max_text_bytes` 仅截断响应且先复制切片，不得
    修改存储消息；ACP 侧对旧 runtime 再做 rune 安全截断。
  - 测试：契约/未知 id 不创建/非法 id/workspace 与 mcpServers/ssh/
    旧 runtime/不可达/重复 load/历史失败/截断/真实 prompt 续聊；
    `-race`。
- 验收：§27.3.7 与 §28.9 第 9 条满足；`make m6-gate` 与 ACP/attach 回归
  通过；零迁移；文档更新且不宣称工具/审批可重放。
- 备注：2026-12-04 完成。见下方进度日志。

#### M7-08 per-session workspace（补丁）

- [x] 状态：done（2026-12-05）
- 依赖：M6-02（ACP 桥）、M7-07（`session/load`）；不依赖 M7-01..M7-06
- 设计依据：design.md §29；§27.3.3/§27.3.6/§27.3.7/§27.8/§27.10 同步
- 背景：借鉴 Hermes 的 per-session cwd。此前 ACP 要求 `cwd` 等于
  `agent.workspace`，一个 `serve` 只能服务一个项目；编辑器切换项目需重启
  runtime 或改配置。
- 内容：
  - 配置 `agent.workspace_roots`（绝对路径列表，默认空）：`agent.workspace`
    始终允许；请求目录必须解析符号链接后等于或位于允许根内；缺失/相对/
    普通文件/逃逸拒绝；Windows 大小写不敏感比较。
  - `conversations.metadata["workspace"]` 保存规范化路径（零迁移）；
    `Runtime.OpenSession(key, workspace)` 创建/重开（空请求沿用该 key 已保存
    的 workspace，新 key 则用默认）；已绑定不同 workspace 返回 conflict；
    保存值失效 fail closed；`/new` 沿用 key 当前 workspace。
  - Local API `POST /local/sessions/{key}/open` 与 `SessionStatus.workspace`
    加法字段；`errors → HTTP` 映射复用现有错误码。
  - 每 workspace 工具栈（env/checkpoint/process/registry/frozen set）按
    canonical path 引用计数缓存；默认栈共享；LRU 驱逐释放；MCP 进程级共享。
  - ACP `session/new` 转发 editor cwd；旧 serve 404 且 cwd 等于 health
    workspace 时降级，否则 `-32001`；`session/load` 要求 cwd 与保存
    workspace 一致（不一致 `-32602`）。
  - 测试：白名单解析/符号链接逃逸；单进程两 session 不同目录执行
    `pwd`；持久化与重启恢复；`/new` 保持目录；冲突/越界；栈共享/驱逐
    重建；ACP new/load 与旧 runtime；Local API 路由；配置校验；`-race`。
- 验收：§29.7 全部满足；`make check`（含全量 `-race`）与既有 ACP/attach
  回归通过；零迁移；文档明确 subagent/cron/standalone chat 仍用默认
  workspace，不支持 session 内切换或每 session MCP。

#### M7-09 v1.2.2 补丁发布

- [x] 状态：done（2026-12-05；本机门禁全部通过；tag `v1.2.2` → `3253031`，
  Release run `47495303815` 的 verify/verify-windows/publish/docker 全部通过，
  GitHub Release 与 GHCR 镜像已发布）
- 依赖：M7-07、M7-08；不依赖 M7-01..M7-06
- 内容：把 v1.2.1 之后的 ACP `session/load`、per-session workspace 与
  provider 工具调用参数修复作为 v1.2.2 发布；更新 CHANGELOG、发布说明、
  发布检查清单、README/ARCH/docs/limitations/SECURITY/PLAN/CLAUDE；运行
  `make check`、未缓存全量 `-race`、`make m6-gate`、15s soak、安全语料、
  发布归档与 `release-smoke`、`deploy-smoke`/`upgrade-smoke`、Markdown
  检查；创建 tag、推送并确认 release workflow 的 verify/verify-windows/
  publish/docker。
- 验收：本机门禁全部通过；五平台归档与 `SHA256SUMS` 可校验；GitHub
  Release 归档完整；零迁移（schema 仍 v5）；文档不宣称未实现能力。
- 备注：v1.2.2 以 v1.2.1 后三个提交（`3e9e046`、`ec7d41e`、`261161c`）为
  范围，零迁移、schema 仍 v5。本机 `make check`、未缓存全量 `-race`、
  `make m6-gate`（demo 1.68s、v1.1 互开 1.46s）、15s soak（60 turns/0
  失败/WAL 0）、Gateway 安全语料、ACP/Local API、五平台归档与校验和、
  `release-smoke`、`deploy-smoke`、`upgrade-smoke` 全部通过。发布日首次 run
  `47494671707` 因 `/queue` 断言调度竞争在 verify 失败；修复提交 `3253031`
  后 tag 重指并重跑，run `47495303815` 的 verify/verify-windows/publish/
  docker 全部通过。发布材料与发布日结果见
  [v1.2.2-release-checklist.md](./docs/v1.2.2-release-checklist.md)。

#### M7-10 保护路径配置接线（安全前置补丁）

- [x] 状态：done（2026-12-06）
- 依赖：无
- 设计依据：design.md 安全模型；docs/security.md、docs/configuration.md
- 背景：`security.protected_paths` 已写入配置、文档与样例，但
  `app.newExecutionEnvironment` 从未把它传给 local/docker 执行环境，文件工具
  始终使用 `security.DefaultProtectedPaths()`；同时默认值依赖进程环境
  `SHELTON_HOME`，`--home` 指定的 profile home 未必自动受保护。
- 内容：
  - `newExecutionEnvironment` 接收 `config.Paths`，local/docker 传入有效保护
    路径；SSH 继续使用远端固定列表，不把本地路径映射为远端路径。
  - 有效列表为 profile/base home、`security.DefaultProtectedPaths()` 与
    `security.protected_paths` 的并集；配置项只增不减，避免修复后反而削弱
    现有默认保护。
  - 测试：自定义保护路径被 `read_file`/`write_file` 拒绝；自定义 `--home`
    在未导出 `SHELTON_HOME` 时仍保护 profile home；未配置时默认保护不变；
    app 级 `-race`。
  - 文档：configuration/security/config.example 说明“内置基线 + 追加”语义。
- 验收：文件工具实际执行配置的保护路径；默认安全不回归；`make check` 通过。
- 备注：2026-12-06 完成。local/docker 现在接收有效保护路径；`--home` profile
  home 与 base home 始终受保护；`security.protected_paths` 仅追加。新增
  `internal/app/environment_test.go` 覆盖自定义路径读写拒绝、profile home
  保护与并集语义；`make check`（含全量 `-race`）通过。SSH 行为不变。

**M7 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M7-A 设计冻结 | M7-00 | §28 定稿，M7 任务与门禁就绪 |
| M7-B 运营核心 | M7-01、M7-02、M7-03 | 预算、会话、指标可用 |
| M7-C 运营打磨 | M7-04、M7-05 | 保留治理、命令对齐 |
| M7-D 发布 | M7-06 | 已发布（tag `v1.3.0` → `da46091`，run `47622668098`；GitHub Release 7 资产与 GHCR 镜像） |
| M7-E ACP 恢复补丁 | M7-07 | `session/load` 与有界历史重放 |
| M7-F per-session workspace | M7-08 | 单进程多 ACP 项目目录，cwd 持久化/恢复 |
| M7-G v1.2.2 补丁发布 | M7-09 | 已发布（run `47495303815`；GitHub Release 7 资产与 GHCR 镜像） |

**M7 依赖与并行**：

- M7-00 完成后，M7-01 与 M7-02 可并行；M7-03 的路由/配置骨架可先开始，
  指标计数依赖 M7-01。
- M7-04 依赖 M7-03 的保留期配置；M7-05 只依赖 M7-00 与既有命令面。
- M7-07 独立于 M7-01..M7-05，只依赖 M6-02 的 ACP 桥；已提前完成。
- M7-08 独立于 M7-01..M7-06，依赖 M6-02 与 M7-07；与 M7-01 可并行。
- M7-06 依赖全部任务；P0 约 10.5 人日，含 P1 约 14 人日。

**v1.3 发布门禁**：

- [x] 预算 token/成本上限在 chat/serve/gateway/cron/subagent 强制执行；
  80% 警告、未知定价降级与预算审计符合 §28.2。
- [x] `session list/show` 可在 serve 运行时只读使用；`delete` 离线、需
  `--yes`、支持 `--dry-run`，级联与拒绝矩阵符合 §28.3。
- [x] `GET /local/metrics` 认证、格式、低基数标签与降级符合 §28.4；值与
  真实状态一致。
- [x] gateway 限流/容量/健康阈值/保留期可配置，默认值与 v1.2 行为一致，
  非法值拒绝。
- [x] P1 完成，或经用户明确同意延期并在发布说明/PLAN 记录。
- [x] 零迁移：schema 仍 v5；v1.2/v1.3 数据库互开；备份/恢复通过。
- [x] ACP `session/load`：能力广告、只读存在性探测、有界重放、未知 id
  不创建会话与旧 serve 降级符合 §27.3.7；`make m6-gate` 与 ACP/attach
  回归通过。
- [x] 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不
  回归；`make check`、未缓存 `go test -race ./...`、`make m7-gate`、
  15s soak、安全语料与 Markdown 检查通过；无已知 P0。
- [x] 文档明确预算/删除/指标/配置/回滚与未实现项，不宣称未实现能力。

---

### M8：会话连续性与统一入口（v1.4，v1.3 之后）

**版本定位**：v1.4 不增加渠道、Provider、工具或数据库迁移；把已有会话
与命令能力在所有入口上对齐，使只读操作不阻塞 serve、破坏性操作显式
确认、外部渠道隐私边界一致。详细契约见 `design.md` §30。

**P0 范围**：只读在线检索（M8-01）、统一命令面与 attach 恢复（M8-02）、
在线安全删除（M8-03）。

**P1 范围**：Gateway 事件 SSE（M8-04）、自动会话标题（M8-05）。P1 延期
需用户明确同意，并在发布说明与 `PLAN.md` 记录。

**非目标**：新渠道/Provider/工具、HTTP/SSE MCP、子 Agent 深度、PTY、
legacy gateway 路径删除、排队消息持久化、运行中或带订阅者删除、轮次间
后台压缩、`server.auto_start`、多租户/RBAC、新配置键与新迁移。

**约束**：

- 零迁移：schema 保持 v5；v1.2/v1.3/v1.4 数据库互开。
- 零新增配置键；唯一激活的既有配置项是 `auxiliary.title`。
- 行为变化仅限：serve 中可搜索、外部群聊拒绝内容型命令、在线删除需
  显式 `--online`；必须写入 CHANGELOG 与 limitations。
- 新端点继承 Local API Bearer 认证；删除、审批、黑名单、gateway 默认
  拒绝与路径约束不得放宽。

#### M8-00 设计冻结与任务切分

- [x] 状态：done（2026-12-06）
- 依赖：无
- 设计依据：design.md §30
- 内容：
  - 冻结 v1.4 范围：只读检索、统一命令面、在线删除、事件 SSE、自动
    标题。
  - 冻结默认决策：P0+P1 全做；外部内容型命令仅私聊；在线删除显式
    `--online`；标题默认确定性回退 + `auxiliary.title` 优化。
  - 冻结零迁移、零新增配置键与 v1.3 互开约束；新增 M8-00..M8-06、
    依赖、里程碑与 v1.4 门禁。
- 产出：`design.md` §30；`PLAN.md` M8；`CLAUDE.md` 状态同步。
- 验收：文档评审通过；无代码、运行时或 schema 变化。
- 备注：2026-12-06 完成。用户确认 P0+P1 范围与四个默认决策。`design.md`
  新增 §30（目标 30.1、约束 30.2、只读检索 30.3、命令面 30.4、在线删除
  30.5、事件 SSE 30.6、自动标题 30.7、数据汇总 30.8、安全 30.9、验收
  30.10、非目标 30.11、决策 30.12）；`PLAN.md` 新增 M8 章节与门禁。
  零迁移，schema 保持 v5；无代码/运行时/schema 变化；下一步 M8-01。

#### M8-01 只读 `session search`

- [x] 状态：done（2026-12-06）
- 依赖：M8-00
- 设计依据：design.md §30.3
- 内容：
  - `SessionSearchCLI` 改为 `config.Load` + `sqlite.OpenReadOnly`，
    不取 profile 锁、不 `EnsureDirs`、不写数据库。
  - 查询语义、过滤、游标、排序、`--json` 与退出码不变。
  - 测试：serve 持锁时搜索可用；搜索零写入；FTS/trigram/LIKE 结果与
    离线一致；损坏 DB fail-closed。
- 验收：§30.10 第 1 条满足；`make check` 通过；文档更新。
- 备注：2026-12-06 完成。`internal/app/session.go` 的 `SessionSearchCLI`
  复用 `withReadOnlySessionStore`（`config.Load` + `OpenReadOnly`，不取
  profile 锁、不写库）；查询、过滤、游标、`--json` 与退出码不变。
  `internal/app/session_admin_test.go` 新增 `TestSessionSearchWorksUnder
  ProfileLock`（持锁搜索 1 条命中，DB SHA-256 前后一致、无审计文件）与
  `TestSessionSearchFailsClosedOnCorruptDatabase`。同步
  docs/m2-session-search、troubleshooting、session-lifecycle、faq、
  limitations 与 README/ARCH 的锁语义。`make check` 通过；零迁移，
  schema 仍 v5；下一步 M8-02。

#### M8-02 统一命令面与 attach 恢复

- [x] 状态：done（2026-12-06）
- 依赖：M8-00、M8-01
- 设计依据：design.md §30.4
- 内容：
  - Local API 新增只读 `GET /local/sessions/resolve`（跟随 active 段，
    不创建会话）；`attach --resume <session-id>` 启动时解析 key。
  - 共享 `localCommandPlane` 新增 `/model`（idle-only、校验、重建
    Runner/Actor、写回 `sessions.model`、审计）与 `/skills reload`
    （idle-only、重建 prompt 快照）；更新 HelpSuffix。
  - 渠道策略：外部群聊拒绝 `/memory`、`/skills`、`/skills reload`、
    `/model`；外部私聊、本地、ACP、Web chat 允许；legacy Router 不变。
  - 测试：resolve 契约、attach e2e、模型切换与重启持久化、运行中拒绝、
    skills reload 生效、群聊拒绝矩阵、ACP/Web 继承、`-race`。
- 验收：§30.10 第 2–5 条满足；零迁移；文档更新。
- 备注：2026-12-06 完成。Local API 新增只读 `GET /local/sessions/resolve`
  （`Store.ResolveActiveSession` 跟随压缩后的 active 段，未知/已结束/未绑定
  返回 404/409/409，空或 >512 字节 400，不创建 actor/会话/binding）；
  `attach --resume <session-id>` 与 `--session` 互斥，连上 serve 后解析 key，
  serve 不可达/404/409 退出 1 且不创建会话，attach 仍不打开 SQLite。
  `localCommandPlane` 注册 `/model [name]`（无参数显示；切换要求 idle 且无
  排队，`router.Resolve` 校验、`newRunner` 重建 Runner、`Actor.SwapRunner`
  切换、写回 active 段 `sessions.model`、失败回滚、审计
  `session.model.changed`）与 `/skills reload`（经 `Runtime.ReloadSkills`/
  `Runner.ReloadPrompt` 重建快照）；`HelpSuffix` 仅说明 `/resume` 差异。
  `privateOnlyAllowed` 按 gateway 规范化 `ChannelKind` + `chat_type` 收敛，
  外部群聊/频道/缺失/损坏 metadata fail-closed，拒绝 `/skills`、
  `/skills reload`、`/memory`、`/model`；本地/ACP/Web/外部私聊允许。
  测试：resolve 契约与 store 解析/写回（含 stale binding、interrupted、
  ended、未知、空值）、attach TCP e2e（按 id 恢复、未知 id 不创建会话、
  `--session`/`--resume` 互斥）、`/model` 显示/切换/无效目标/重启持久化/
  下次 provider 请求、busy `/model` 与 `/skills reload` 拒绝、群聊拒绝矩阵、
  零迁移。`make check`（fmt/vet/test/全量 `-race`/build）通过；同步
  docs/m2-serve-attach、limitations、gateways、telegram、web-chat、acp、
  migration、getting-started、troubleshooting、README。零迁移，schema 仍
  v5；下一步 M8-03。

#### M8-03 在线安全删除

- [x] 状态：done（2026-12-06）
- 依赖：M8-02
- 设计依据：design.md §30.5
- 内容：
  - Local API 新增 `POST /local/sessions/{key}/delete`：`dry_run` 零写入；
    真实删除要求 `confirm`；idle/无排队/无订阅/无审批/无未完成子
    Agent/无非终态 gateway 队列才执行。
  - Runtime `deleting` 标记阻止删除期间重建；复用单事务级联并验证零
    残留；提交后写无正文 `session.deleted` 审计；失败回滚。
  - CLI `session delete --online`（id→key 只读解析；`--dry-run` 免
    `--yes`；serve 未运行提示离线模式）；离线行为不变。
  - 测试：dry-run 零写入、级联/FTS/绑定清零、拒绝矩阵、并发提交冲突、
    删除后新会话、审计脱敏、`-race`。
- 验收：§30.10 第 6 条满足；文档更新。
- 备注：已完成（2026-12-06）。`internal/app/session_delete.go`（Runtime
  删除生命周期：`deleting` 标记、`createMu` 跨级联持有、目标
  `lifecycle` 写锁、按 conversation 拒绝第二个 resident key、前置条件、
  失败清理与惰性重建）、`internal/localapi`（路由/请求/客户端 +
  `CodeSessionDeleting`→409）、`internal/app/session_admin.go`
  （`SessionDeleteOnline`：id→key 经只读 `session show`、健康探测、
  serve 不可达提示离线模式）、`cmd/shelton/session.go`（位置参数与
  `--online/--socket/--server/--token/--token-file`）。删除期间同 key 的
  Submit/Subscribe/命令与 `session()`/Open/New 返回 `SESSION_DELETING`；
  dry-run 也检查共享 conversation。测试覆盖 dry-run 零写入、级联与 FTS/
  绑定清零、审计仅计数、运行中 turn/排队/订阅者/审批/gateway 非终态/
  并发删除/共享 key 拒绝矩阵、失败后可继续使用、删除后新会话、在线
  id→key/dry-run/confirm/serve 不可达与 CLI flag 解析；`make check`
  （含全量 `-race`）通过。零迁移，schema 仍 v5；下一步 M8-04。

#### M8-04 Gateway 事件 SSE（P1）

- [x] 状态：done（2026-12-06）
- 依赖：M8-00；复用既有 `gateway.EventCursor`
- 设计依据：design.md §30.6
- 内容：
  - `GET /local/gateway/events/stream`：Bearer 认证，先回放后跟随；
    投影与 REST 一致；`id`/`event`/heartbeat；裁剪或超前发送 reset；
    支持 `Last-Event-ID`；并发上限 16；控制面关闭 404；零写入。
  - 测试：实时事件、游标分页、reset、401/404、连接上限、serve 关闭、
    投影无正文、`-race`。
- 验收：§30.10 第 7 条满足；文档更新。
- 备注：已完成（2026-12-06）。`internal/localapi/localapi.go` 新增
  `GET /local/gateway/events/stream`：与 REST 共用 `GatewayEventReader`，
  reader 缺失时 404；先做一次读取再写 SSE 头，非法 cursor 仍返回 JSON
  400；随后按 500ms 轮询一页（100 条）跟随，`has_more` 积压立即续读。
  帧为 `id: <seq>`、`event: gateway.event`、`data` 与 REST 投影完全一致；
  裁剪/超前/空投影先发 `event: reset`（`oldest_seq`/`latest_seq`）；每
  15 秒 `: heartbeat`。query `cursor` 优先，`Last-Event-ID` 的纯十进制
  序号归一化为 `evt_<seq>`。并发信号量 16，超出 429；请求取消或 serve
  关闭（BaseContext）时连接结束；全程只读零写入。测试覆盖回放/reset/
  跟随/`Last-Event-ID` 优先级/401/404/400/16 连接上限/上下文取消/积压
  续读，以及真实 store 上的回放、跟随、裁剪 reset 与投影脱敏；`make
  check` 与未缓存全量 `-race` 通过。零迁移，schema 仍 v5；下一步 M8-05。

#### M8-05 自动会话标题（P1）

- [x] 状态：done（2026-12-06）
- 依赖：M8-00；复用既有 `auxiliary.title` 配置目标
- 设计依据：design.md §30.7
- 内容：
  - 交互会话首次成功 turn 后异步生成一次标题；已有标题不覆盖；排除
    cron/subagent；每 conversation 单飞；budget_exceeded 跳过。
  - `auxiliary.title` 已配置时调用辅助模型（15s 超时、单行 ≤40 rune、
    清洗）；未配置/失败时确定性回退（首条 user 首行 ≤40 rune）。
  - 写入 `conversations.metadata["title"]`；usage 记入会话；`session
    list/show` 与 Dashboard 展示；v1.3 忽略。
  - 测试：一次生成、不重复、回退、预算跳过、并发单飞、usage、零迁移、
    `-race`。
- 验收：§30.10 第 8 条满足；文档更新。
- 备注：已完成（2026-12-06）。`internal/app/session_titles.go` 的
  `titleGenerator` 由 Runtime 与 standalone chat 装配：每个 conversation 首次
  成功 turn 后异步一次，已有标题（metadata 或旧 `conversations.title` 列）
  永不覆盖，cron/subagent 跳过，`budget_exceeded` 或空最终回答跳过，按
  conversation 单飞、最多 2 个并发（非阻塞获取，否则直接回退）；`Close`
  先给 2 秒宽限期再取消并再等 2 秒，`closed` 标记与 `wg.Add` 同锁避免
  WaitGroup 竞态。`auxiliary.title` 配置时调用辅助模型（15s 超时、不重试、
  首条 user/assistant 各 2 KiB、输出清洗为单行 ≤40 rune、`security.ScanMemory`
  扫描），未配置/失败/空输出回退首条 user 首行确定性标题；usage 按实际服务
  provider/model 定价记入会话，未定价且启用成本上限时发
  `budget.cost_unknown` 并递增进程计数。写入
  `conversations.metadata["title"]`（零迁移，schema 仍 v5）；
  `internal/store/sqlite/session_titles.go` 提供 `ConversationOpeningTexts`
  （跨压缩段）与 `SetConversationTitleIfEmpty`（单事务、双写路径判空）；
  `GetConversation`/`ListSessions`/`ListSessionSummaries`/`ShowSession` 统一
  优先 metadata 再回退旧列，`session list` 文本新增 title 字段，Dashboard
  既有 `conversation_title` 自动生效，v1.3 忽略该 metadata。测试覆盖回退一次
  写入、模型清洗/usage/定价、失败与空输出、已有标题零调用、cron/subagent
  跳过、并发单飞、cost_unknown 事件、chat/Runtime 端到端、预算跳过与跨段
  取值；`go test -race ./internal/app ./internal/store/sqlite ./internal/agent
  ./internal/model ./cmd/shelton` 通过。文档同步 configuration/providers/
  limitations/session-lifecycle/m3-dashboard/testing；下一步 M8-06。

#### M8-06 v1.4 集成与门禁

- [x] 状态：done（2026-12-06）
- 依赖：M8-01..M8-05（P1 经确认可延期）
- 设计依据：design.md §30.10
- 内容：
  - `cmd/shelton/m8_demo_test.go`：真实 `serve` + fake provider +
    回环 TCP 覆盖只读搜索、attach resume、`/model`、`/skills reload`、
    群聊拒绝、在线删除 dry-run/真实级联、SSE、标题与 v1.3 互开。
  - 新增 `scripts/m8-gate.sh` 与 `make m8-gate`；15s soak、安全语料与
    Markdown 检查。
  - 文档：CHANGELOG、v1.4 发布说明/检查清单、README/ARCH/docs/
    limitations/security/testing/PLAN/CLAUDE；明确行为变化与回滚。
- 验收：§30.10 全部满足；无 P0；零迁移；发布材料可复现。
- 完成备注：新增 `cmd/shelton/m8_demo_test.go`（`TestM8GateDemo` 以真实
  `serve` + fake provider + 回环 TCP 与 Webhook gateway 覆盖 §30.10：
  serve 持锁时只读 `session list/search/show`、attach `--resume` 与
  `/status`/`/model`/`/skills reload`/`/memory`、模型切换跨 serve 重启
  持久化、外部群聊内容型命令拒绝矩阵、在线删除 dry-run 零写入/
  `SESSION_DELETING`/真实级联/删除后新会话、gateway 事件 SSE 认证/
  回放/跟随/reset/投影脱敏、确定性标题的 `session list/show` 与
  Dashboard 展示、`doctor` schema 5；`TestM8VersionInterop` 用
  `SHELTON_M8_V13_BIN` 以 v1.3.0 二进制打开 v1.4 profile 验证
  `doctor`/`session search`/`session list`/`backup` 与 v1.4 `restore`）、
  `scripts/m8-gate.sh` 与 `make m8-gate`（v1.3 tag 缺失时明确 SKIPPED）；
  新增 `docs/release-notes-v1.4.md`、`docs/v1.4-release-checklist.md`，
  同步 CHANGELOG/README/ARCH/SECURITY/docs（README、testing、security、
  limitations、session-lifecycle、m2-observability、m2-serve-attach、
  configuration）与 PLAN/CLAUDE。验证：`make check`（fmt-check/vet/
  test/test-race/build，exit 0）、未缓存 `go test -race -count=1 ./...`
  （48 包 ok/0 失败）、`make m8-gate`（demo 14.37s/互开 1.41s）、
  `make m6-gate`（1.56s/1.28s）、15s soak（118 turns/0 失败/WAL 0）、
  安全语料（app 2 项 + gateway 7 子项/恶意 Channel 3 子项）、
  `internal/app -count=3` 压力（117s，通过）与 Markdown 67 文件检查通过；
  无 P0；零迁移，schema 仍 v5，零新增配置键。发布日（2026-12-06）：本地
  `make release VERSION=v1.4.0` 五平台归档 + `sha256sum -c` 5/5、
  `release-smoke`/`deploy-smoke`/`upgrade-smoke` 通过；tag `v1.4.0` →
  `81da482`，Release run `47654673255` 四个 job success，GitHub Release
  7 资产 digest 与远程 `SHA256SUMS` 一致，GHCR `v1.4.0`/`latest` OCI
  index 可匿名拉取，Release body 使用 `docs/release-notes-v1.4.md`。
  偏差：本机无 Docker/SSH/Telegram 实机与 macOS/Windows，真实平台与
  72h soak 留发布后人工验收。

**M8 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M8-A 设计冻结 | M8-00 | §30 定稿，M8 任务与门禁就绪 |
| M8-B 连续性核心 | M8-01、M8-02、M8-03 | 在线检索、命令对齐、在线删除可用 |
| M8-C 入口打磨 | M8-04、M8-05 | 事件 SSE、自动标题 |
| M8-D 门禁 | M8-06 | v1.4 集成门禁与 v1.3 互开 |

**M8 依赖与并行**：

- M8-01 与 M8-04/M8-05 可并行；M8-02 依赖 M8-01 的只读解析路径。
- M8-03 依赖 M8-02 的 per-session 生命周期锁与命令面。
- M8-06 依赖全部任务；P0 约 5.5 人日，含 P1 约 9 人日。

**v1.4 发布门禁**：

- [x] serve 运行时 `session search` 只读可用且零写入。
- [x] `attach --resume`、`/model`、`/skills reload` 在约定的入口可用，
  运行中拒绝与失败回滚符合 §30.4。
- [x] 外部群聊内容型命令拒绝矩阵符合 §30.4.5，私聊/本地/ACP/Web 不
  回归。
- [x] 在线删除 dry-run、前置条件、级联、审计与失败回滚符合 §30.5。
- [x] Gateway SSE 认证、投影、游标、reset、连接上限与关闭行为符合
  §30.6。
- [x] 自动标题生成、回退、单飞、预算跳过与展示符合 §30.7。
- [x] 零迁移：schema 仍 v5；v1.3 二进制 `doctor`/`session search`/
  `backup` 与 v1.4 `restore` 通过。
- [x] 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不
  回归；`make check`、未缓存全量 `-race`、`make m8-gate`、15s soak、
  安全语料与 Markdown 检查通过；无已知 P0。
- [x] 文档明确行为变化、隐私策略、删除边界、标题回退与回滚方式，不
  宣称未实现能力。

---

### M9：联网与互操作（v1.5，v1.4 之后）

**版本定位**：v1.5 不新增消息渠道、数据库表或迁移；补齐 `design.md`
§12.3 已标为 P0、但尚未实现的 Web 读取/检索，以及 §16.2 的 MCP
Streamable HTTP。目标是让 Agent 能在受控 egress 下获取公开信息，并能接入
远程 MCP server，同时保持本地优先、默认关闭与现有审批/审计边界。

**P0 范围**：网络访问安全底座（M9-01）、`web_extract`（M9-02）、
`web_search`（M9-03）、v1.5 集成门禁（M9-05）。

**P1 范围**：MCP Streamable HTTP/SSE（M9-04）。P1 延期需用户明确同意，
并在发布说明与 `PLAN.md` 记录。

**约束**：

- `web.enabled` 默认 `false`；未配置 `web.search` 时 `web_search` 不可用。
  启用后才注册 Web 工具并发起网络请求。
- SSRF 基线始终生效；`security.ssrf_protection` 只控制追加策略，不能关闭
  基线（精确语义由 M9-00 冻结）。
- 新增配置键集中在 `web` 与 `mcp.servers.<name>` 的 transport 字段；零迁移，
  schema 仍 v5。
- 若引入 `golang.org/x/net/html`，必须先经用户确认；否则使用内置轻量
  HTML 文本提取器。
- Web 工具输出一律标记 `untrusted`；仅允许 http/https，不携带 cookie/
  authorization，不下载文件，不执行 JS。
- 不在本版本实现：浏览器自动化、登录态、PDF/OCR、图像/音频、MCP
  resources/prompts/sampling、MCP OAuth、向量检索、新消息平台。

#### M9-00 设计冻结与任务切分

- [x] 状态：done（2026-12-07）
- 依赖：无
- 设计依据：design.md §12.3、§16.2、§17.6；M9-00 新增 §31
- 内容：
  - 冻结 `web` 配置键、默认关闭、工具集/预设、搜索 provider 范围、SSRF
    威胁模型与 `security.ssrf_protection` 语义。
  - 冻结 MCP HTTP transport 配置、认证头、协议版本与回退策略。
  - 冻结新增依赖、非目标、测试语料与 v1.5 门禁。
- 产出：`design.md` §31；`PLAN.md` M9；`CLAUDE.md` 状态同步。
- 验收：用户确认；无代码/运行时/schema 变化。
- 备注：2026-12-07 完成。用户确认 v1.5 范围。`design.md` 新增 §31
  （目标 31.1、兼容 31.2、NetGuard 31.3、Web 工具 31.4、MCP HTTP
  31.5、汇总 31.6、安全 31.7、验收 31.8、非目标 31.9、决策 31.10）。
  冻结决策：`web.enabled` 默认 `false`；NetGuard 基线不可关闭，
  `ssrf_protection=false` 与启用 Web 组合被拒绝；不新增 HTML 依赖，使用
  标准库有界提取器；搜索 provider 先做 SearXNG/Brave；MCP HTTP 使用
  Streamable HTTP（协议 `2025-06-18`，stdio 保持 `2024-11-05`）；HTTP
  MCP 仅 TLS（loopback 例外）；Web 工具审计只记 host/path、状态与计数；
  零迁移。无代码/运行时/schema 变化；下一步 M9-01。
- 预估：0.5d

#### M9-01 网络访问安全底座

- [x] 状态：done（2026-12-07）
- 依赖：M9-00
- 设计依据：design.md §17.6、§31
- 内容：
  - 新增 `internal/security/netguard.go`：URL 校验（仅 http/https、拒绝
    userinfo、长度上限）、DNS 解析、自定义 `DialContext` 固定解析结果
    防 DNS rebinding、拒绝 loopback/private/link-local/multicast/
    unspecified/metadata（含 IPv4-mapped IPv6）、重定向逐跳校验（≤5）、
    响应大小/连接/首字节/整体超时、可选域名 allow/deny。
  - 接线 `security.ssrf_protection`；配置只能追加限制。
  - 测试：SSRF 语料、DNS rebinding、重定向、IPv6/十进制 IP、超时/超大
    响应、`-race`。
- 验收：Web 工具无法访问内网/元数据；默认配置安全；`make check` 通过。
- 备注：2026-12-07 完成。新增 `internal/security/netguard.go`：
  `NewNetGuard`/`Get` 仅允许 http/https，拒绝 userinfo、非 ASCII host、
  非法端口、超长 URL 与控制字符；DNS 一次解析、校验全部地址后固定最多
  8 个公网 IP，`DialContext` 只拨固定 IP（防 rebinding）；拒绝 loopback/
  private/CGNAT/link-local/multicast/unspecified/metadata/IPv4-mapped/
  6to4/NAT64/文档网段；重定向手动逐跳重校验（≤5）；响应大小、连接/TLS/
  首字节/总超时；`allowed_domains`/`denied_domains`（deny 优先，支持
  host 与子域）；禁用环境代理；错误不包含 URL/query/DNS 明细。
  `netguard_test.go` 覆盖 SSRF 地址表、私网/混合 DNS、DNS 失败、IPv6
  字面量、重定向/相对重定向/私网重定向/重定向上限、超大响应、超时/
  取消、非 2xx、gzip、域名策略、非法 URL/域名、配置校验与错误脱敏；
  `go test -race ./internal/security/` 通过。下一步 M9-02。
- 预估：1.5d

#### M9-02 `web_extract`

- [x] 状态：done（2026-12-07）
- 依赖：M9-01
- 设计依据：design.md §12.3、§17.6、§31
- 内容：
  - 新增 `internal/tool/builtin/web` 的 `web_extract` 工具：
    `{url, max_chars?}`；仅接受 http/https，经 NetGuard 抓取。
  - 处理 gzip/charset/HTML `<title>`/正文文本、脚本样式剔除、空白折叠；
    默认与上限 `max_chars` 有界；大结果落 artifacts + 头尾预览。
  - 返回 `untrusted: true` 的结构化结果（url/final_url/title/content/
    truncated/artifact）；审计与错误不含正文与 URL 敏感查询。
  - 不发送 cookie/authorization，不跟随非 http(s) 重定向，不执行 JS。
- 验收：HTML/纯文本/gzip/charset/重定向/超大/超时/SSRF 语料通过；
  `web.enabled=false` 时工具未注册；`make check` 通过。
- 备注：2026-12-07 完成。新增 `internal/web/extract.go`：标准库 HTML
  文本提取（title、script/style/noscript/template/svg/iframe/object/
  embed 剔除、块级换行、实体解码、空白折叠），UTF-8/ASCII/Latin-1/
  Windows-1252/UTF-16 BOM 与 HTML meta charset，text/*、JSON/XML/
  XHTML 支持；`internal/tool/builtin/web` 提供 `web_extract`（url/
  max_chars、`untrusted`、最终 URL/状态/title/charset/truncated/
  injection_warnings），大结果沿用 registry artifact；`internal/security`
  新增 `AuditSanitizer`/`AuditResultSummarizer` 接口与 tool.Set 方法，
  `internal/agent.Runner` 的事件 args_preview 与 tool audit 使用工具级
  脱敏，Web 工具只记录 host+path/状态/长度/计数；`internal/config` 新增
  `web.*`、默认关闭、范围/域名/搜索 provider 校验；`config.example.yaml`
  增加示例；`internal/app/tools.go` 在 `web.enabled` 时构造 NetGuard 并
  注册工具，`web.enabled=false` 时零注册。测试覆盖 HTML/纯文本/JSON/
  Latin-1/Windows-1252/BOM/UTF-16/meta/实体/畸形 HTML/不支持类型、
  工具成功/截断/HTTP 错误/网络错误映射/非法参数/注入警告/审计脱敏/
  注册校验；`go test -race ./internal/security ./internal/web
  ./internal/tool/... ./internal/config ./internal/agent` 通过；应用层
  `TestChatWebToolsFollowConfig` 验证开关注册。下一步 M9-03。
- 预估：2d

#### M9-03 `web_search`

- [x] 状态：done（2026-12-07）
- 依赖：M9-01
- 设计依据：design.md §12.3、§31
- 内容：
  - provider 抽象，P0 支持 SearXNG（自托管 JSON API）与 Brave Search
    （`api_key_env` 从 `.env` 读取）；provider/endpoint 由 `web.search`
    配置。
  - 工具 `{query, count?}`；结果归一化为 title/url/snippet/source；数量
    有界；超时、429、鉴权失败、畸形 JSON 映射为结构化错误；密钥与
    query 不落日志。
  - 测试：两个 fake provider、查询转义、数量上限、429/5xx/畸形响应/
    超时、密钥不泄漏。
- 验收：配置 provider 后搜索结果稳定；未配置时工具不可用；默认无网络
  请求；`make check` 通过。
- 备注：2026-12-07 完成。新增 `internal/websearch`：SearXNG/Brave
  provider、`q`/`count` 编码、SearXNG `/search?format=json`、Brave
  `X-Subscription-Token`、2 MiB 响应上限、无重定向/无环境代理、超时、
  401/403/429/5xx/畸形响应分类、结果去重/非 http(s)/userinfo 过滤/
  title 300/snippet 500 rune；`internal/tool/builtin/web` 新增
  `web_search`（query 1–500、count 1–10、`untrusted`、provider/query/
  results/truncated），审计只记 count/provider/结果数；`internal/app`
  在 `web.enabled` 且配置 provider 时构造 searcher，Brave 缺失
  `api_key_env` 值时启动失败并只报变量名。测试覆盖两种 fake provider、
  查询/数量、去重/非法 URL、401/403/429/5xx/畸形/超大/超时/重定向、
  配置与 query 校验、密钥/query 不泄漏、脱敏与注册校验；下一步 M9-04。
- 预估：2.5d

#### M9-04 MCP Streamable HTTP（P1）

- [x] 状态：done（2026-12-07）
- 依赖：M9-00
- 设计依据：design.md §16.2、§31
- 内容：
  - 抽出 stdio/HTTP transport 接口；`mcp.servers.<name>` 增加
    `transport: stdio|http`（默认 stdio）、`url`、`headers`（值可引用
    `.env`）与既有 `timeout_seconds`。
  - Streamable HTTP：POST JSON-RPC，接受 JSON 或 SSE 响应；处理
    `Mcp-Session-Id`、`initialize`/`notifications/initialized`/
    `tools/list`/`tools/call`；连接失败与 5xx 按 250ms→30s 指数退避
    重连；响应大小有界；header 不落日志。
  - 已有审批、工具过滤、结果截断与 `mcp__<server>__<tool>` 命名不变。
  - 测试：fake HTTP JSON/SSE server、session id、初始化/列表/调用、
    401/5xx/断线重连、畸形响应、stdio 回归、`-race`。
- 验收：远程 MCP 工具可发现并调用；stdio 行为不变；P1 延期需用户确认。
- 备注：2026-12-07 完成。`internal/mcp/client.go` 增加 transport 分支与
  `ClientOptions.Transport/URL/Headers`；`internal/mcp/http.go` 实现
  Streamable HTTP：`initialize`（协议 `2025-06-18`）/
  `notifications/initialized`/`tools/list`/`tools/call`、JSON 与 SSE
  响应、`Mcp-Session-Id`、会话失效对 initialize/list 重试一次、tool
  call 不自动重放、8 MiB 响应上限、无重定向、TLS（loopback http 例外）、
  固定 header 白名单与脱敏、超时映射；`internal/mcp/manager.go` 支持
  HTTP-only 配置并在无 stdio 时不再要求 env lookup；`internal/config`
  增加 `transport/url/headers` 与校验（stdin 字段互斥、URL/header 规则）；
  `internal/app/mcp.go` 转换 headers；`config.example.yaml` 增加 HTTP 示例。
  测试覆盖 JSON/SSE、session 失效重初始化、tool call 不重试、401/403/
  429/5xx/302、超时、配置/header 校验、header 发送与错误不泄漏、
  Manager HTTP 无 env lookup；`go test -race ./internal/mcp` 通过；stdio
  回归测试保持通过。下一步 M9-05。
- 预估：3d

#### M9-05 v1.5 集成与门禁

- [x] 状态：done（2026-12-07）
- 依赖：M9-01..M9-03；M9-04（P1，若未延期）
- 设计依据：design.md §31
- 内容：
  - 新增 `cmd/shelton/m9_demo_test.go`（`TestM9GateDemo`/
    `TestM9VersionInterop`）、`scripts/m9-gate.sh` 与 `make m9-gate`：
    真实二进制 + fake provider + fake Web/搜索/MCP HTTP server，覆盖
    默认关闭、启用后工具可用、SSRF 拒绝、extract/search、MCP HTTP、
    审计与 v1.4 互开。
  - 文档：新增 `docs/web.md` 与 `docs/mcp-http.md`（或扩展
    `docs/m2-mcp.md`），更新 configuration/tools/security/limitations/
    README/ARCH/CHANGELOG/release notes/checklist。
- 验收：门禁全部通过；零迁移；无已知 P0。
- 备注：2026-12-07 完成。新增 `cmd/shelton/m9_demo_test.go`：
  `TestM9GateDemo` 以真实二进制 + fake provider + loopback SearXNG +
  Streamable HTTP MCP server 覆盖工具注册、`web_search` 结果、
  `mcp__remote__ping` 调用、`web_extract` SSRF 拒绝、审计不含 query/
  正文/header 密钥、`doctor` schema 5；`TestM9VersionInterop` 用 v1.4.0
  二进制在移除 `web`/MCP transport 键的配置下执行 `doctor`/
  `session search`/`backup`，再由 v1.5 `restore`。新增
  `scripts/m9-gate.sh`（有 `v1.4.0` tag 时自动构建互开二进制，否则
  明确 SKIPPED）与 `make m9-gate`。文档新增 `docs/web.md`、
  `docs/release-notes-v1.5.md`（草案）与 `docs/v1.5-release-checklist.md`，
  更新 `docs/m2-mcp.md`（HTTP transport）、configuration/tools/security/
  limitations/testing/README/ARCH/CHANGELOG/config.example。验证：
  `make check`（fmt/vet/test/全量 `-race`/build）通过、
  `make m9-gate`（demo 0.78s/互开 0.84s）通过、`make m8-gate`
  （13.81s/0.77s）通过、15s soak（6 turns/0 失败/WAL 0）、Markdown
  68 文件链接与围栏检查通过；无已知 P0。真实公网抓取、真实
  SearXNG/Brave、真实远程 MCP、Docker/SSH/Telegram/Windows/72h soak
  仍需发布前人工验收。零迁移，schema 仍 v5。
- 预估：1.5d

**M9 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M9-A 设计冻结 | M9-00 | §31 定稿，M9 任务与门禁就绪 |
| M9-B 联网核心 | M9-01、M9-02、M9-03 | Web 读取/检索可用且默认关闭 |
| M9-C 互操作 | M9-04 | 远程 MCP over HTTP |
| M9-D 门禁 | M9-05 | v1.5 集成门禁与 v1.4 互开 |

**M9 依赖与并行**：

- M9-01 是 M9-02/M9-03 的前置；M9-02 与 M9-03 可并行（NetGuard 接口先定）。
- M9-04 独立于 Web，可在 M9-00 后并行；M9-05 依赖 M9-01..M9-03，并在
  M9-04 未延期时一并验证。
- P0 约 8 人日，含 P1 约 11 人日。

**v1.5 发布门禁**：

- [x] `web.enabled=false` 时无 Web 工具注册、无新增网络请求；启用后
  `web_extract`/`web_search` 可用。
- [x] SSRF 语料（内网、metadata、IPv4-mapped IPv6、十进制 IP、DNS
  rebinding、重定向链）全部拒绝；`security.ssrf_protection` 不能关闭基线。
- [x] `web_extract` 的 charset/gzip/正文提取/截断/artifact/untrusted 与
  `web_search` 的 provider/错误分类/密钥不泄漏符合 §31。
- [x] MCP Streamable HTTP 的初始化/工具列表/调用/会话 id/重连/审批不变；
  P1 已实现。
- [x] 零迁移：schema 仍 v5；v1.4 二进制可读 v1.5 数据库（回滚前需删除
  `web`/MCP transport 新配置键）。
- [x] 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不
  回归；`make check`、未缓存全量 `-race`、`make m9-gate`、15s soak、
  安全语料与 Markdown 检查通过；无已知 P0。
- [x] 文档明确默认关闭、egress/隐私边界、SSRF 限制、MCP HTTP 配置与
  回滚步骤，不宣称未实现能力。

---

### M10：模型与上下文韧性（v1.6，v1.5 之后）

**版本定位**：v1.6 不新增消息渠道、Provider 或工具，不新增表/迁移；把模型
元数据、Provider 网络韧性与上下文使用量做成可解释、可配置、可诊断的能力。
重点是让未知或长上下文模型不再被保守元数据拖累，让流式请求有明确的分层
超时与有界重试，让 `doctor` 能正确诊断 thinking 模型。

**P0 范围**：模型目录与元数据覆盖（M10-01）、Provider 超时与重试
（M10-02）、模型诊断（M10-03）、v1.6 集成门禁（M10-06）。

**P1 范围**：上下文使用量可见（M10-04）、轮次间后台压缩（M10-05）。P1
延期需用户明确同意，并在发布说明与 `PLAN.md` 记录。

**约束**：

- 零迁移：schema 保持 v5；v1.5 二进制可读 v1.6 数据库。
- 新增配置键集中在 `model.metadata` 与 `providers.<name>` 的超时/重试字段；
  回滚 v1.5 前需删除这些键。
- 默认行为尽量保持 v1.5：重试与后台压缩必须有明确开关或阈值语义，不能
  静默增加成本或改变压缩时机。
- 重试只允许发生在可见输出之前；取消、上下文溢出、鉴权/参数错误不重试。
- 后台压缩只在 actor idle 时执行；新 turn 到达时跳过/取消，不阻塞对话。
- 不改变审批、硬黑名单、gateway 默认拒绝、密钥处理与路径约束。

#### M10-00 设计冻结与任务切分

- [x] 状态：done（2026-12-07）
- 依赖：无
- 设计依据：design.md §5、§6、§8、§19；M10-00 新增 §32
- 内容：
  - 冻结 `model.metadata` 的键形状、覆盖优先级、能力字段与校验规则。
  - 冻结 Provider 总超时/流空闲超时/重试的配置名、默认值与退避策略。
  - 冻结 `doctor` 模型检查与 `--connectivity` 探测语义。
  - 冻结 `context.gateway_threshold` 的后台压缩语义（若 P1 纳入）。
- 产出：`design.md` §32；`PLAN.md` M10；`CLAUDE.md` 状态同步。
- 验收：用户确认；无代码/运行时/schema 变化。
- 备注：2026-12-07 完成。用户确认设计。`design.md` 新增 §32（目标
  32.1、兼容 32.2、模型元数据 32.3、超时/重试 32.4、诊断 32.5、上下文
  可见性 32.6、后台压缩 32.7、汇总 32.8、安全 32.9、验收 32.10、非目标
  32.11、决策 32.12）。冻结：`model.metadata` 配置覆盖优先、未知模型仍
  保守回退；Provider 总/空闲超时默认 120s，重试默认 `max_attempts=1`
  （显式 opt-in），只重试可见输出前的可恢复错误；`doctor` 使用 256 token/
  30s 探测并接受 thinking-only；P1 上下文可见只读估算，gateway 后台压缩
  仅 `context.gateway_threshold` 达到且 idle 时执行；零迁移，schema v5。
  无代码/运行时/schema 变化；下一步 M10-01/M10-02。
- 预估：0.5d

#### M10-01 模型目录与元数据覆盖

- [x] 状态：done（2026-12-07）
- 依赖：M10-00
- 设计依据：design.md §6、§32
- 内容：
  - 补充内置模型目录（至少 Claude 5 家族；现有 OpenAI/DeepSeek 条目保持）。
  - 新增 `model.metadata`，按 model spec（provider/model、裸模型或 alias）
    覆盖 `context_window`、`max_output_tokens`、`supports_tools`、
    `supports_vision`、`supports_reasoning`、`supports_streaming`。
  - Router 解析顺序：配置覆盖 > 内置目录 > 保守 32k/8k；未知模型仍标记
    `Known=false` 并告警。
  - 校验：窗口/输出为正、输出不超过窗口、能力字段合法、spec 可解析。
  - 测试：目录条目、覆盖优先级、alias、非法值、未知模型回退、无配置时
    v1.5 行为不变。
- 验收：未知长上下文模型可通过配置获得准确窗口；`doctor` 能看到覆盖结果。
- 备注：2026-12-07 完成。`model.metadata` 支持 provider/model、裸模型与 alias，覆盖上下文窗口/最大输出/工具/视觉/推理/流式能力；Router 解析顺序为配置覆盖 > 内置目录 > 保守 32k/8k，`ModelInfo.Source` 区分 builtin/config/conservative。内置目录补充 Claude 5（Fable/Opus/Sonnet/Haiku）1M 窗口/128k 输出。`internal/provider/catalog_test.go`、`router_test.go`、`factory_test.go` 与 `internal/config/validate_test.go` 覆盖优先级、provider 隔离、未知模型、非法值、alias 与 factory 装配。
- 预估：2d

#### M10-02 Provider 超时与重试

- [x] 状态：done（2026-12-07）
- 依赖：M10-00
- 设计依据：design.md §6、§32
- 内容：
  - 新增 `providers.<name>.timeout_seconds`（总请求上限，默认保持 120s）
    与 `providers.<name>.stream_idle_timeout_seconds`（SSE 无事件空闲上限）。
  - 在可见输出前对可重试错误做有界重试（指数退避 + jitter，尊重
    `Retry-After`）；成功后清零；失败后再进入 fallback 链。
  - 不重试：取消、上下文溢出、鉴权/权限、参数/非法响应等不可恢复错误；
    已产生可见文本/推理输出后不重试。
  - 为 SSE 增加空闲 watchdog，超时返回 `timeout` 并可重试/fallback。
  - 测试：429 `Retry-After`、5xx、连接中断、停流、取消、已输出不重试、
    fallback 顺序、超时配置边界、`-race`。
- 验收：长时间无事件不再挂死；短暂 5xx/429 可恢复；重试不改变不可恢复
  错误的语义。
- 备注：2026-12-07 完成。新增 `providers.<name>.timeout_seconds`、`stream_idle_timeout_seconds` 与 `retry.max_attempts/initial_backoff_ms/max_backoff_ms`；三个适配器共享 `provider.NewIdleReader` 空闲 watchdog，`provider.NewRetryProvider` 只在可见文本/推理/工具调用前重试，指数退避 + jitter、尊重 `Retry-After` 并封顶，取消/鉴权/上下文溢出/参数错误不重试；factory 在 credential pool 外层装配。测试覆盖空闲读、Retry-After、可见输出前后、不可恢复错误、factory 真实 HTTP 500→成功与配置边界。
- 预估：2.5d

#### M10-03 模型诊断

- [x] 状态：done（2026-12-07）
- 依赖：M10-01、M10-02
- 设计依据：design.md §19、§32
- 内容：
  - `doctor` 新增只读 `model` 检查：解析后的 provider/model、上下文窗口、
    最大输出、是否 Known、是否配置定价；未知元数据/未定价给出 warn。
  - `doctor --connectivity` 使用足够 token 的探测（至少覆盖 thinking 模型的
    推理开销），并区分“有效响应但无可见文本”和真正失败；错误只报
    provider/模型与非敏感信息。
  - 测试：fake thinking-only 响应、未知模型、未定价、正常文本、超时/错误；
    `--json` 字段稳定。
- 验收：本机 DeepSeek thinking 模型不再误报；未知/未定价模型有清晰告警。
- 备注：2026-12-07 完成。`doctor` 新增只读 `model` 检查（provider/model、source、context、output、Known、pricing；未知/未定价 warn），factory 新增无密钥 `MetadataRouter` 供诊断解析；`--connectivity` 探测改为 256 token/30s，并接受 thinking-only 完成（有 reasoning 但无可见文本），空完成仍报错。`internal/app/doctor_test.go` 覆盖元数据报告、reasoning-only 与空响应。
- 预估：1d

#### M10-04 上下文使用量可见（P1）

- [x] 状态：done（2026-12-07）
- 依赖：M10-01
- 设计依据：design.md §8、§19、§32
- 内容：
  - 在 `/status`、`session show` 或 `doctor` 中展示估算上下文 token、
    模型窗口与占比（不写数据库、不改变 prompt）。
  - 明确估算来源与校准状态，避免把估算值当作精确计费。
  - 测试：空会话、压缩段、未知窗口、估算边界与 JSON 输出。
- 验收：用户能看出当前会话离压缩阈值还有多远。
- 备注：2026-12-07 完成。`shelton session show` 新增只读 `context` 估算（prompt snapshot + messages，按 rune 估算，显示 estimated/window/output/percent/source），JSON 字段稳定；缺失/损坏快照时静默省略，不写数据库、不改变 prompt。`internal/app/session_admin_test.go` 覆盖估算输出。
- 预估：1d

#### M10-05 轮次间后台压缩（P1）

- [x] 状态：done（2026-12-07）
- 依赖：M10-01、M10-04
- 设计依据：design.md §8、§30.12、§32
- 内容：
  - 为 `context.gateway_threshold` 定义明确语义：turn 成功结束后，若估算
    上下文达到阈值且 actor idle，异步执行一次压缩；新 turn 到达时跳过/取消。
  - 压缩复用现有 `Runner.Compact`/`CompactSession`，跟随子段、刷新 binding、
    清理旧段审批、发 `context.compressed`（reason=background）。
  - 失败 best-effort，不阻塞下一轮；不改变 preflight 阈值与同步压缩语义。
  - 测试：达到/未达到阈值、忙碌跳过、新 turn 竞态、压缩后 binding/历史、
    关闭阈值/配置 0 的行为。
- 验收：长会话下一次 turn 不再同步等待压缩；`gateway_threshold` 不再是死配置。
- 备注：2026-12-07 完成。`context.gateway_threshold` 现在允许 0（关闭），默认 0.85；gateway/telegram/webhook 会话在 turn 完成后若估算达到阈值且 actor 在短暂等待后仍 idle，则异步调用 `Actor.CompactWithReason(...,"background")`，复用 Runner/CompactSession，刷新 binding、清理旧段审批、写 `context.compressed` 与 `cache_invalidation_cause=background`；新 turn/模型切换优先，失败 best-effort。测试覆盖阈值估算、actor reason、真实 Runtime gateway 会话后台压缩与子段元数据。
- 预估：1.5d

#### M10-06 v1.6 集成与门禁

- [x] 状态：done（2026-12-07）
- 依赖：M10-01..M10-03；M10-04/M10-05（P1，若未延期）
- 设计依据：design.md §32
- 内容：
  - 新增 `cmd/shelton/m10_demo_test.go`（`TestM10GateDemo`/
    `TestM10VersionInterop`）、`scripts/m10-gate.sh` 与 `make m10-gate`。
  - Demo 覆盖：模型元数据覆盖、超时/重试/fallback、thinking 模型诊断、
    上下文可见性（若 P1）、v1.5 互开。
  - 文档：新增 `docs/models.md`（或扩展 providers.md），更新
    configuration/limitations/README/ARCH/CHANGELOG/release notes/checklist。
- 验收：门禁全部通过；零迁移；无已知 P0。
- 备注：2026-12-07 完成。新增 `cmd/shelton/m10_demo_test.go`（`TestM10GateDemo` 真实二进制 + fake provider 覆盖 500→重试、metadata、doctor、thinking-only 探测与 `session show` 上下文；`TestM10VersionInterop` 覆盖 v1.5 打开 v1.6 profile/搜索/备份与 v1.6 restore）、`scripts/m10-gate.sh` 与 `make m10-gate`；`make check`、`make m10-gate`（0.84s/0.82s）通过；零迁移，schema v5。文档见 `docs/models.md`、configuration/providers/limitations/README/ARCH/CHANGELOG 与 v1.6 release notes/checklist。
- 预估：1d

**M10 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M10-A 设计冻结 | M10-00 | §32 定稿，M10 任务与门禁就绪 |
| M10-B 模型与网络 | M10-01、M10-02、M10-03 | 元数据准确、流式可恢复、诊断不误报 |
| M10-C 上下文 | M10-04、M10-05 | 使用量可见、后台压缩生效 |
| M10-D 门禁 | M10-06 | v1.6 集成门禁与 v1.5 互开 |

**M10 依赖与并行**：

- M10-01 与 M10-02 可并行；M10-03 依赖两者。
- M10-04 依赖 M10-01；M10-05 依赖 M10-01/M10-04。
- M10-06 依赖 P0；P1 纳入时一并验证。
- P0 约 7 人日，含 P1 约 9.5 人日。

**v1.6 发布门禁**：

- [ ] `model.metadata` 覆盖生效；未知模型仍保守回退；Claude 5 家族已收录。
- [ ] Provider 总超时/流空闲超时生效；可见输出前有界重试/退避/`Retry-After`；
      不可恢复错误与已输出流不重试。
- [ ] `doctor` 模型检查与 `--connectivity` 对 thinking 模型不误报。
- [ ] 上下文使用量可见（P1）；`gateway_threshold` 后台压缩语义明确（P1）。
- [ ] 零迁移：schema 仍 v5；v1.5 二进制在删除新配置键后可读 v1.6 数据库。
- [x] 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不回归；
      `make check`、未缓存全量 `-race`、`make m10-gate`、15s soak、安全语料
      与 Markdown 检查通过；无已知 P0。
- [ ] 文档明确模型元数据、超时/重试、诊断与回滚步骤，不宣称未实现能力。

---

### M11：多模态输入与附件工作流（v1.7，v1.6 之后）

**版本定位**：v1.7 不新增 Provider、消息平台或工具；把图片与文本文件作为
统一 user message 的附件送入 Agent 核心，覆盖 CLI、Telegram、Web chat、ACP，
并按模型能力 fail-closed。零迁移，schema 保持 v5；新增 `attachments.*` 配置
与 `<home>/attachments/` 内容寻址库。

**P0 范围**：附件库与契约（M11-01）、TurnInput/Actor/Provider 能力与历史
降级（M11-02）、CLI/Telegram（M11-03）、Web chat/ACP（M11-04）、安全与
诊断（M11-05）、v1.7 门禁（M11-06）。

**P1 范围**：PDF 文本提取（M11-07）、附件保留/清理与图片元数据剥离
（M11-08）。

**约束**：
- 零迁移：不新增表/列/索引；消息 content JSON 保存 `Ref`，附件字节存文件。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF 安全边界。
- 附件不进入 system prompt；文本附件按不可信内容包装；审计不记内容。
- provider adapter 不直接读本地路径；Runner 解析 `Ref` 为 base64/Data。

#### M11-00 设计冻结与任务切分

- [x] 状态：done（2026-12-07）
- 依赖：v1.6.0 已发布
- 设计依据：design.md §33
- 内容：冻结 `ContentPart.Ref`、附件库布局、`attachments.*` 键、Provider
  能力降级、CLI/Web/Telegram/ACP 入口、备份/回滚边界。
- 验收：设计写入 `design.md`；PLAN 任务与门禁就绪；无代码变化。
- 预估：0.5d

#### M11-01 附件库与输入契约

- [x] 状态：done（2026-12-07）
- 依赖：M11-00
- 设计依据：design.md §33.2/33.3/33.4
- 内容：
  - `model.ContentPart` 增加 `Ref`；新增 `internal/attachment` 内容寻址库
    （sha256、原子写、0600/0700、去重、MIME/大小/尺寸校验、侧车元数据）。
  - `attachments.*` 配置、默认值、严格校验；`Paths.AttachmentsDir()`；
    `EnsureDirs`、备份 managed paths、`doctor capacity`。
  - 文本附件导入与不可信包装；拒绝 SVG/HTML/PDF/远程 URL（P0）。
- 验收：同内容只存一份；超限/类型不符/路径逃逸拒绝；备份恢复附件可读。
- 预估：2d

#### M11-02 TurnInput、Actor 与 Provider 能力

- [x] 状态：done（2026-12-07）
- 依赖：M11-01
- 设计依据：design.md §33.2/33.5
- 内容：
  - `agent.TurnInput` 增加附件；Runner 构造多 part user message，通过
    `AttachmentResolver` 解析 Ref；纯文本行为不变。
  - `session.Actor` mailbox 保存 text+attachments；`Runtime.SubmitContent`；
    Local API submit 接受附件引用。
  - 新图片 + `supports_vision=false` 返回 `UNSUPPORTED_CONTENT`；历史图片
    对非视觉目标替换占位符；压缩摘要剥离图片。
- 验收：fake vision provider 收到 image part；非视觉拒绝/历史降级不破坏
  `ValidateSequence`；压缩摘要无图片。
- 预估：2d

#### M11-03 CLI 与 Telegram 入口

- [x] 状态：done（2026-12-07）
- 依赖：M11-02
- 设计依据：design.md §33.6
- 内容：
  - `shelton chat --image/--file`（可重复）；交互 `/attach <path>` 下一条
    消息携带附件；错误结构化、路径不泄漏。
  - Telegram 复用下载/限额管线，把成功图片导入附件库并生成 image part，
    文本附件转为文本 part；控制面与 legacy Router 一致。
- 验收：CLI 单轮/交互、Telegram fake 图片/文件、超限/失败提示与审计。
- 预估：2d

#### M11-04 Web chat 与 ACP 入口

- [x] 状态：done（2026-12-07）
- 依赖：M11-02
- 设计依据：design.md §33.6/33.7
- 内容：
  - bearer `POST /local/sessions/{key}/attachments`（base64 JSON）与 Web chat
    文件选择/预览/移除；提交带 attachment refs。
  - ACP `promptCapabilities.image=true`、解析 image content block（base64/
    data URI）、导入附件库；`session/load` 不重放图片。
- 验收：Web 上传/提交/SSE 不重复提交；ACP image prompt 进入同一 TurnInput。
- 预估：2d

#### M11-05 安全、诊断与回滚

- [x] 状态：done（2026-12-07）
- 依赖：M11-01..M11-04
- 设计依据：design.md §33.8/33.9
- 内容：
  - 图片/文本类型与尺寸校验、路径/符号链接 containment、文本扫描、审计
    `attachment.imported/rejected`（无内容/原路径）；库容量上限。
  - `doctor model` 报告 supports_vision；`doctor capacity` 统计附件；
    v1.6 回滚说明（删除 `attachments.*`，附件目录可忽略）。
- 验收：安全语料覆盖 SVG/HTML/超限/逃逸/注入文本；审计无密钥/内容。
- 预估：1d

#### M11-06 v1.7 集成与门禁

- [x] 状态：done（2026-12-07）
- 依赖：M11-01..M11-05
- 设计依据：design.md §33.9
- 内容：
  - 新增 `cmd/shelton/m11_demo_test.go`（`TestM11GateDemo`/
    `TestM11VersionInterop`）、`scripts/m11-gate.sh`、`make m11-gate`。
  - 门禁覆盖 fake vision provider、CLI/Telegram/Web/ACP、非视觉拒绝、
    历史占位、备份恢复、v1.6 互开。
  - 文档：`docs/attachments.md`（或扩展 models/tools）、configuration/
    gateways/web-chat/acp/limitations/README/ARCH/CHANGELOG/release notes/
    checklist。
- 验收：门禁通过；零迁移；无已知 P0。
- 预估：2d

#### M11-07 PDF 文本提取（P1）

- [x] 状态：done（2026-12-07；引入 `github.com/ledongthuc/pdf` BSD 纯 Go 解析器，用户已确认）
- 依赖：M11-01/M11-02
- 设计依据：design.md §33.10
- 内容：PDF 文本层提取（不接 OCR）、有界输出、不可信包装、失败回退；
  依赖评估需用户确认。
- 验收：文本 PDF 可读；扫描 PDF 明确报 unsupported；无新服务依赖。
- 预估：1.5d

#### M11-08 附件保留与清理（P1）

- [x] 状态：done（2026-12-07；`shelton attachments stats/prune`、未引用清理、`attachments.retention_days` 启动清理与 JPEG/PNG EXIF/GPS 剥离）
- 依赖：M11-01..M11-06
- 设计依据：design.md §33.3/33.10
- 内容：扫描 messages 中 Ref 清理孤儿 blob；`attachments.retention_days`
  （0 关闭）与手动 prune；图片 EXIF/GPS 剥离；容量告警。
- 验收：不删除仍被引用的附件；0 关闭；备份/恢复后清理不误删。
- 预估：1.5d

**M11 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M11-A 设计冻结 | M11-00 | §33 定稿，M11 任务与门禁就绪 |
| M11-B 附件底座 | M11-01、M11-02 | 附件库、TurnInput、能力降级可用 |
| M11-C 多入口 | M11-03、M11-04 | CLI/Telegram/Web/ACP 图片与文本附件 |
| M11-D 门禁 | M11-05、M11-06 | 安全/诊断/备份与 v1.7 门禁 |
| M11-E P1 | M11-07、M11-08 | PDF 文本、保留清理与元数据剥离 |

**M11 依赖与并行**：

- M11-01 是 M11-02 的前置；M11-02 是 M11-03/M11-04 的前置。
- M11-03 与 M11-04 可并行；M11-05 贯穿并依赖多入口。
- M11-06 依赖 P0；M11-07/M11-08 为 P1，若延期需在 PLAN 记录。
- P0 约 9.5 人日，含 P1 约 11.5 人日。

**v1.7 发布门禁**：

- [x] 图片与文本附件从 CLI/Telegram/Web/ACP 进入统一 user message。
- [x] 非视觉模型拒绝新图片、历史图片降级、摘要不携带图片。
- [x] 附件库内容寻址/去重/0600/0700；备份恢复可读；doctor capacity 统计。
- [x] 零迁移：schema 仍 v5；v1.6 二进制可读文本消息数据库（附件目录可忽略；含 image ref 的消息需 v1.7）。
- [x] 安全语料：SVG/HTML/超限/路径逃逸/文本导入拒绝与审计无内容。
- [x] 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不回归；
      `make check`、未缓存全量 `-race`、`make m11-gate`、15s soak、安全语料
      与 Markdown 检查通过；无已知 P0。
- [x] 文档明确附件类型/限额/隐私/回滚，不宣称未实现能力。

---

### M12：持久自动化与恢复（v1.8，v1.7 之后）

**版本定位**：首次引入迁移 0006，schema v6。本地排队消息跨重启恢复；中断
turn 不重放；后台压缩扩展到 Runtime CLI/ACP/Web。P1 处理待审批恢复与子
Agent 预算树。

**P0 范围**：设计冻结（M12-00）、队列存储/迁移（M12-01）、Actor/Runtime
接线（M12-02）、全入口后台压缩（M12-03）、队列可观测与 UX（M12-04）、门禁
（M12-05）。

**P1 范围**：待审批恢复（M12-06）、子 Agent 预算树（M12-07）。

**约束**：
- 新增迁移 0006；v1.7 不能直接读取 v1.8 数据库，回滚需 v1.7 备份。
- `dispatched`/running 不重放；`queued` 可恢复；所有状态推进幂等。
- 不改变 gateway inbox/outbox 与本地同步请求/响应边界。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF 安全边界。

#### M12-00 设计冻结与任务切分

- [x] 状态：done（2026-12-07）
- 依赖：v1.7.0 已发布
- 设计依据：design.md §34
- 内容：冻结 schema 0006、状态机、恢复 at-most-once、Actor QueueStore、
  后台压缩范围、queue retention/API/回滚。
- 验收：`design.md` §34 定稿；PLAN 与任务依赖就绪；无代码变化。
- 预估：0.5d

#### M12-01 队列存储与迁移 0006

- [x] 状态：done（2026-12-07）
- 依赖：M12-00
- 设计依据：design.md §34.2
- 内容：
  - 新增 `0006_session_queue.sql`：队列表、状态、索引、FK/级联；
  - model SessionQueueMessage/state、store Enqueue/Claim/Finish/List/Recover/Prune；
  - 容量、幂等/条件更新、queue retention、附件 Ref 扫描、session delete 级联。
- 验收：schema v6；迁移/备份/恢复；状态机和幂等测试；附件 retention 不误删。
- 预估：2d

#### M12-02 Actor 与 Runtime 持久队列

- [x] 状态：done（2026-12-07）
- 依赖：M12-01
- 设计依据：design.md §34.3
- 内容：
  - `session.Actor` 可选 QueueStore；submission 携带 queue id；Enqueue/Claim/
    Finish；RestoreQueued；nil 时保持内存行为。
  - Runtime 为 resident session 装配 queue store；SubmitContent 先落盘；
    turn 完成/取消/失败落终态；newRuntimeSession 恢复 queued；
    `/new` 取消旧队列；崩溃恢复 dispatched→interrupted。
- 验收：并发 submit/claim/finish、崩溃重启、重复提交、queue 满、`/new`/delete、
  附件 ref 行为通过。
- 预估：2.5d

#### M12-03 全入口后台压缩

- [x] 状态：done（2026-12-07）
- 依赖：M12-02
- 设计依据：design.md §34.4
- 内容：
  - Runtime session 去掉 gateway-only 过滤；CLI/ACP/Web 成功 turn 后达到
    `context.gateway_threshold` 且 idle 时后台压缩；
  - queued 新消息/新 turn 取消后台压缩；binding/审批/段切换复用既有逻辑；
  - standalone chat 若无法安全 actorless 取消，列入 P1 并明确文档。
- 验收：CLI/ACP/Web 压缩、忙碌跳过、新 turn 取消、cron/subagent 不回归。
- 预估：1.5d

#### M12-04 队列可观测与 UX

- [~] 状态：partial（2026-12-07；Local API + CLI queue list/clear 已实现；Dashboard/doctor 队列面板待补）
- 依赖：M12-02
- 设计依据：design.md §34.5
- 内容：
  - 只读 `GET /local/sessions/{key}/queue`；`Submitted.queue_id` 加法字段；
  - `shelton session queue list|clear` 或等价命令；`/status`/Dashboard/doctor
    展示 queued 数与最老时间；审计恢复/中断计数。
- 验收：不影响同步 submit；不泄漏正文；CLI/API/Dashboard 输出稳定。
- 预估：1d

#### M12-05 v1.8 集成与门禁

- [x] 状态：done（2026-12-07）
- 依赖：M12-01..M12-04
- 设计依据：design.md §34.7
- 内容：`m12_demo_test.go`、`scripts/m12-gate.sh`、`make m12-gate`；SIGKILL
  重启恢复、dispatched 不重放、附件/retention、delete 级联、迁移/备份恢复、
  后台压缩竞态、doctor schema 6；文档/release notes/checklist。
- 验收：门禁通过；无已知 P0；零范围外功能。
- 预估：2d

#### M12-06 待审批恢复（P1）

- [x] 状态：done（2026-12-07；重启时未决审批标记 interrupted，不自动恢复/批准）
- 依赖：M12-02
- 设计依据：design.md §34.8
- 内容：评估 approvals 表信息是否足以安全恢复 pending；不足时重启标记
  interrupted/expired 并提供重新执行路径，不伪造审批。
- 验收：不自动批准、不丢审计；安全语料通过。
- 预估：2d

#### M12-07 子 Agent 预算树（P1）

- [ ] 状态：planned（2026-12-07；子 Agent 预算树留待后续版本）
- 依赖：M12-02
- 设计依据：design.md §34.8
- 内容：父 conversation 预算覆盖子 Agent 树；聚合 usage、树级取消/上限；
  不影响独立 cron 会话预算。
- 验收：树级预算/取消、父与子独立段、审计；race。
- 预估：2d

**M12 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M12-A 设计冻结 | M12-00 | §34 定稿、迁移 0006 与恢复语义 |
| M12-B 持久队列 | M12-01、M12-02 | 队列落盘、崩溃恢复、at-most-once |
| M12-C 自动化 | M12-03、M12-04 | 全入口后台压缩、队列可观测 |
| M12-D 门禁 | M12-05 | v1.8 集成、迁移与恢复门禁 |
| M12-E P1 | M12-06、M12-07 | 审批恢复、子 Agent 预算树 |

**M12 依赖与并行**：

- M12-01 是 M12-02 前置；M12-02 是 M12-03/M12-04 前置。
- M12-03 与 M12-04 可并行；M12-05 依赖 P0。
- M12-06/M12-07 为 P1，若延期需在 PLAN 记录。
- P0 约 9 人日，含 P1 约 13 人日。

**v1.8 发布门禁**：

- [x] `queued` 消息恢复且只执行一次；`dispatched` 不重放（store/actor/runtime 重启测试；未执行真实 SIGKILL 二进制门禁）。
- [x] 并发 submit/claim/finish、queue 满、`/new`、delete、附件 retention 稳定。
- [x] Runtime CLI/ACP/Web 后台压缩达到阈值生效，新 turn 取消；cron/subagent 不变。
- [x] 迁移 0006、backup/restore、doctor schema 6、v1.7 回滚说明。
- [x] `make check`、未缓存全量 `-race`、`make m12-gate`、15s soak、安全语料
      与 Markdown 检查通过；无已知 P0。
- [x] 文档明确 schema v6、at-most-once、同步边界与队列 retention，不宣称
      未实现能力。

---

### M13：安全治理与数据主权（v1.9，v1.8 之后）

**版本定位**：配置化审批策略、脱敏审计查询/导出、age 加密备份与安全诊断；
P0 不新增表/列。P1 处理持久授权、数据导出/擦除与附件敏感内容扫描。

**P0 范围**：M13-00 设计冻结、M13-01 策略引擎、M13-02 审计查询、M13-03
加密备份、M13-04 安全诊断、M13-05 门禁。

**P1 范围**：M13-06 持久授权/审批恢复、M13-07 数据导出/擦除、M13-08 附件扫描。

**约束**：
- 硬黑名单最先执行；策略 `allow` 不得绕过；`deny` 对安全命令也生效。
- 审计/错误/日志不输出 prompt、回复、参数原文或密钥。
- 加密备份新增 `filippo.io/age`（BSD-3，纯 Go），用户已确认范围。
- v1.8 schema v6 保持不变；P1 持久授权若需迁移 0007 单独评审。

#### M13-00 设计冻结与任务切分

- [x] 状态：done（2026-12-08）
- 依赖：v1.8.0 已发布
- 设计依据：design.md §35
- 内容：冻结 policy 匹配顺序/字段、审计查询字段、age 备份格式、doctor
  安全项与回滚。
- 验收：`design.md` §35；PLAN M13；无代码变化。
- 预估：0.5d

#### M13-01 审批策略引擎

- [x] 状态：done（2026-12-08）
- 依赖：M13-00
- 设计依据：design.md §35.2
- 内容：ApprovalsConfig policy 规则、严格校验；approval.Broker 评估
  deny→require→allow→mode/headless；shell/tool 请求接入；审计 decision；
  硬黑名单优先；测试矩阵。
- 验收：allow/deny/require、glob/prefix/cwd、越权与黑名单不可绕过。
- 预估：2.5d

#### M13-02 审计查询与导出

- [x] 状态：done（2026-12-08）
- 依赖：M13-00
- 设计依据：design.md §35.3
- 内容：Store 只读查询 tool_audit/approvals；`shelton audit query` 过滤/
  `--json`/`--export`；Local API 只读端点；脱敏字段校验。
- 验收：过滤/排序/限额/导出；无正文/密钥。
- 预估：2d

#### M13-03 加密备份与恢复

- [x] 状态：done（2026-12-08）
- 依赖：M13-00
- 设计依据：design.md §35.4
- 内容：age identity/recipient、`backup --encrypt-to`、`restore --identity`、
  可选 `backup keygen`；加密整个归档；篡改/错误 identity/权限测试。
- 验收：加密备份恢复；明文备份兼容；密钥不泄漏。
- 预估：2d

#### M13-04 安全诊断与治理

- [x] 状态：done（2026-12-08）
- 依赖：M13-01..M13-03
- 设计依据：design.md §35.4
- 内容：doctor security 检查（审批 mode/策略数量、审计保留、附件/备份明文
  提示、敏感文件权限）；不显示密钥/正文。
- 验收：doctor 输出稳定、无秘密；warn 不阻止启动。
- 预估：1d

#### M13-05 v1.9 集成与门禁

- [x] 状态：done（2026-12-08）
- 依赖：M13-01..M13-04
- 设计依据：design.md §35.6
- 内容：`m13_demo_test.go`、`scripts/m13-gate.sh`、`make m13-gate`；策略/
  审计/加密备份/doctor/v1.8 互开；release notes/checklist。
- 验收：门禁通过；无已知 P0。
- 预估：2d

#### M13-06 持久授权与审批恢复（P1）

- [~] 状态：partial（2026-12-08；session 级授权已持久化到 run/approval-session-grants.json（仅哈希）；always/tool 授权仍为进程内，未决审批继续标记 interrupted）
- 依赖：M13-01
- 设计依据：design.md §35.5
- 内容：评估持久 session/always 授权；不足则安全标记 interrupted；如新增
  迁移 0007 需单独确认。
- 验收：不自动批准、不丢审计。
- 预估：2d

#### M13-07 数据导出与擦除（P1）

- [~] 状态：partial（2026-12-08；`shelton session export` 已实现消息/附件/metadata 导出；profile 擦除与二次确认擦除待后续）
- 依赖：M13-02
- 设计依据：design.md §35.5
- 内容：session/profile 导出消息/附件/记忆/技能/审计；擦除默认 dry-run、
  先备份、二次确认；不改变 session delete。
- 验收：导出可读、擦除可恢复、无密钥。
- 预估：2d

#### M13-08 附件敏感内容扫描（P1）

- [ ] 状态：planned（2026-12-08；文本/PDF 附件敏感内容扫描待后续）
- 依赖：M13-01
- 设计依据：design.md §35.5
- 内容：文本/PDF 提取文本用 security 扫描；记录 finding 类型，不记录正文；
  审计/诊断展示计数。
- 验收：凭据/持久化/注入语料；不误改附件内容。
- 预估：1d

**M13 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M13-A 设计冻结 | M13-00 | §35 定稿 |
| M13-B 策略与审计 | M13-01、M13-02 | 策略 engine、审计查询/导出 |
| M13-C 加密与诊断 | M13-03、M13-04 | age 备份、doctor security |
| M13-D 门禁 | M13-05 | v1.9 集成门禁 |
| M13-E P1 | M13-06..M13-08 | 持久授权、导出/擦除、附件扫描 |

**M13 依赖与并行**：

- M13-01 是 M13-04 前置；M13-02 独立于 M13-03。
- M13-05 依赖 P0；P1 延期需在 PLAN 记录。
- P0 约 10 人日，含 P1 约 15 人日。

**v1.9 发布门禁**：

- [x] 硬黑名单优先，policy allow/deny/require 矩阵与路径/glob 测试通过。
- [x] 审计查询/导出脱敏；无正文/密钥。
- [x] age 加密备份/错误 identity/篡改/恢复；密钥 0600。
- [x] doctor security 无秘密；明文风险提示。
- [x] `make check`、全量 `-race`、`make m13-gate`、15s soak、安全语料与
      Markdown 检查通过；无已知 P0。
- [x] 文档明确规则、密钥管理与回滚。

---

### M14：可观测性与自动化收尾（v1.10，v1.9 之后）

**版本定位**：完成 v1.8/v1.9 遗留的运营与自动化闭环：队列面板、子 Agent
预算树、附件敏感内容扫描、低基数延迟指标与长稳/故障门禁。P0 零迁移，
schema 保持 v6；P1 评估持久 always/tool 授权与 profile 数据导出/擦除。

**P0 范围**：M14-00 设计冻结、M14-01 队列可观测、M14-02 子 Agent 预算树、
M14-03 附件扫描、M14-04 延迟指标、M14-05 长稳故障门禁、M14-06 集成门禁。

**P1 范围**：M14-07 持久 always/tool 授权、M14-08 profile 数据导出/擦除。

**约束**：
- 不新增迁移/表/列；复用队列、usage、审计与附件 sidecar。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF 与本地同步边界。
- 指标/Dashboard/doctor 只输出计数/状态/时长；标签不使用 session、principal、
  命令、job id 或正文。
- 72h soak 作为发布前人工门禁；CI 跑 15s/60s 缩放版与故障注入。

#### M14-00 设计冻结与任务切分

- [x] 状态：done（2026-12-08）
- 依赖：v1.9.0 已发布
- 设计依据：design.md §36
- 内容：冻结队列投影、预算树、指标名/标签、长稳门禁与 P1 边界。
- 验收：design.md §36 定稿；PLAN M14 与依赖就绪；无代码变化。
- 预估：0.5d

#### M14-01 队列可观测性（完成 M12-04）

- [x] 状态：done（2026-12-08；Dashboard sessions/detail 队列投影、doctor 最老 queued；store per-key 统计；无正文）
- 依赖：M14-00
- 设计依据：design.md §36.2
- 内容：Dashboard sessions 增加只读队列计数/最老等待；Dashboard 会话表展示；
  doctor queue 计数与年龄；复用既有 queue API/CLI，不新增写路径。
- 验收：queued/dispatched/interrupted/terminal 投影稳定；无正文；serve 持锁时
  只读；查询失败降级 warn。
- 预估：1.5d

#### M14-02 子 Agent 预算树（完成 M12-07）

- [x] 状态：done（2026-12-08；父 turn 通过 context 把 `BudgetTree` 传给 delegate；`ConversationUsage` 聚合子 Agent 后代；测试覆盖树超限/父成本基线）
- 依赖：M14-00
- 设计依据：design.md §36.3
- 内容：根 conversation 与子 Agent 共享树级 token/成本预算；聚合后代
  `usage_events`；根耗尽取消子批次；子上限不得超过根剩余；独立 cron 不受影响；
  审计仅含计数/百分比。
- 验收：树级累计/取消/子上限/独立 cron/并发 race 测试；工具结果保留、
  未执行工具 CANCELED、不重放。
- 预估：2.5d

#### M14-03 附件敏感内容扫描（完成 M13-08）

- [x] 状态：done（2026-12-08；文本/PDF 提取文本 `ScanMemory` finding 类型写 sidecar；审计仅记计数；不阻断、不改附件）
- 依赖：M14-00
- 设计依据：design.md §36.1/§36.2
- 内容：文本与 PDF 提取文本使用 security 扫描；finding 类型写 sidecar；
  审计记录导入 finding 计数；不阻断、不修改附件；图片/二进制不扫描。
- 验收：凭据/持久化/注入语料；sidecar 无正文；扫描失败 best-effort；
  审计无命中文本。
- 预估：1d

#### M14-04 Prometheus 延迟与错误指标

- [x] 状态：done（2026-12-08；turn/provider/tool/queue/cron duration histograms；固定 bucket/低基数标签；5s scrape 上限）
- 依赖：M14-01..M14-03
- 设计依据：design.md §36.4
- 内容：在现有手写 exposition 增加 turn/provider/tool/queue/cron histogram 与
  error counter；固定 bucket 与低基数标签；5s 总超时；单源失败降级。
- 验收：固定指标集/标签/格式；并发 scrape；无 session/命令/正文标签；关闭
  控制面/cron 时省略对应分组。
- 预估：1.5d

#### M14-05 长稳与故障注入门禁

- [x] 状态：done（2026-12-08；`m14-gate` 组件/真实 serve demo/15s soak；72h 仍为 `SOAK_DURATION=72h make soak` 人工门禁）
- 依赖：M14-01..M14-04
- 设计依据：design.md §36.5
- 内容：`scripts/m14-gate.sh`、`make m14-gate`；真实 serve+fake provider
  demo；15s/60s soak；provider 500/超时、metrics 单源失败、队列恢复注入。
- 验收：demo 与 15s/60s soak 通过；72h 命令与报告模板有文档；不依赖真实外网。
- 预估：1.5d

#### M14-06 v1.10 集成与门禁

- [x] 状态：done（2026-12-08；`m14-gate`、release notes/checklist、README/docs/limitations/testing/CHANGELOG 同步；P1 M14-07/08 亦完成）
- 依赖：M14-01..M14-05
- 设计依据：design.md §36.7
- 内容：`m14_demo_test.go`、release notes/checklist、文档/配置/限制同步；
  `make check`/全量 `-race`/`make m14-gate`；schema v6 与历史 interop skip。
- 验收：门禁通过；无已知 P0；无正文/密钥泄漏；发布材料就绪。
- 预估：1.5d

#### M14-07 持久 always/tool 授权（P1）

- [x] 状态：done（2026-12-08；`approvals.persist_always` 默认关闭；shell always 哈希+TTL 持久化；tool always 仍进程内；`shelton approvals revoke`；损坏/过期 fail-closed）
- 依赖：M14-01
- 设计依据：design.md §36.6
- 内容：显式 `approvals.persist_always`；shell always 带 TTL/撤销；tool always
  默认仍进程内；只存哈希；损坏/过期 fail-closed；不自动恢复 pending。
- 验收：默认行为不变；显式开启后重启授权/过期/撤销/篡改矩阵；无命令原文。
- 预估：2d

#### M14-08 profile 数据导出/擦除（P1）

- [x] 状态：done（2026-12-08；`profile export` 可读导出排除 `.env`/run/logs；`profile erase` 默认 dry-run、要求备份+`--yes --confirm erase`、独占锁、保留 config/.env/backups）
- 依赖：M14-01
- 设计依据：design.md §36.6
- 内容：profile 导出排除 `.env`/密钥/运行 token；擦除默认 dry-run、先备份、
  独占 profile 锁、二次确认；不改变 session delete。
- 验收：导出可读且无密钥；擦除可恢复；误删/并发/锁冲突拒绝矩阵。
- 预估：2d

**M14 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M14-A 设计冻结 | M14-00 | §36 定稿 |
| M14-B 运营可见 | M14-01、M14-03 | 队列面板、附件 finding |
| M14-C 预算与指标 | M14-02、M14-04 | 预算树、延迟指标 |
| M14-D 门禁 | M14-05、M14-06 | 长稳/故障/集成门禁 |
| M14-E P1 | M14-07、M14-08 | 持久授权、导出/擦除 |

**M14 依赖与并行**：

- M14-01/M14-03 可并行；M14-02 独立；M14-04 依赖 01–03 的数据源。
- M14-05 依赖 01–04；M14-06 依赖全部 P0。
- P0 约 9.5 人日，含 P1 约 13.5 人日；P1 延期需在 PLAN 记录。

**v1.10 发布门禁**：

- [ ] 队列 Dashboard/doctor 投影只读、无正文；serve 持锁可用。
- [ ] 子 Agent 预算树累计/取消/独立 cron/并发通过。
- [ ] 文本/PDF finding 类型入 sidecar，审计无正文；扫描失败降级。
- [ ] 指标低基数、固定 bucket、5s 超时、单源失败降级。
- [ ] `make check`、全量 `-race`、`make m14-gate`、15s/60s soak、Markdown
      与安全语料通过；无已知 P0。
- [ ] 发布说明明确 schema v6、72h 人工门禁与 P1 状态。

---

### M15：CLI 与 Paseo 交互增强（v1.11，v1.10 之后）

**版本定位**：把 `shelton` 的命令行与 ACP/Paseo 桥接从“可调用”提升为可发现、
可诊断、可解释。P0 解决 serve 未运行提示、命令发现、会话/预算可见性和附件
命令路由；P1 补齐 doctor/logs/search/resume；零迁移，schema 保持 v6。

**P0 范围**：M15-00 设计冻结、M15-01 ACP 就绪与 Paseo 诊断、M15-02 命令发现、
M15-03 `/session`/`/budget`、M15-04 附件命令路由、M15-05 `shelton status`、
M15-06 集成门禁。

**P1 范围**：M15-07 `/doctor`/`/logs`/压缩可读性、M15-08 `/find`/`/sessions`/
`/resume`、M15-09 completion 与 `paseo setup`。

**P2 范围**：M15-10 ACP MCP servers 与更完整 `session/load` 历史。

**约束**：
- ACP/Paseo 仍是瘦客户端：不打开 SQLite、不取 profile 锁、不自动启动第二个
  runtime；默认不自动修改 Paseo 配置。
- 命令列表以 `internal/command` 注册表为单一事实源；CLI、ACP、Web 输出同源。
- 输出不包含 prompt、命令原文、附件内容、principal 或密钥。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF。

#### M15-00 设计冻结与任务切分

- [x] 状态：done（2026-12-09）
- 依赖：v1.10.0 已发布
- 设计依据：design.md §37
- 内容：冻结 ACP 就绪检查、命令元数据、`/session`/`/budget` 字段、附件路由、
  CLI status/logs 与 P1/P2 边界。
- 验收：design.md §37 定稿；PLAN M15 与依赖就绪；无代码变化。
- 预估：0.5d

#### M15-01 ACP 就绪与 Paseo 诊断

- [x] 状态：done（2026-12-09；`acp --ensure-serve` 结构化离线错误、`shelton paseo doctor` 配置/二进制/serve 检查；未暴露自动启动）
- 依赖：M15-00
- 设计依据：design.md §37.2
- 内容：`shelton acp --ensure-serve`；未运行时结构化 stderr 与 systemd 提示；
  可选 `--start-serve`（显式、失败 fail-closed）；`shelton paseo doctor` 只读
  检查 provider 命令、版本、serve、锁与 ACP 版本。
- 验收：serve 停止时可操作错误；不自动并发启动；Paseo 配置不被修改；无密钥。
- 预估：1.5d

#### M15-02 命令发现与 ACP 广告

- [x] 状态：done（2026-12-09；`AvailableCommands` 元数据、`acp --print-commands --json`、session/new `availableCommands`；`/help` 过滤本地命令，排除 resume/exit）
- 依赖：M15-00
- 设计依据：design.md §37.3
- 内容：从 command registry 生成元数据；`acp --print-commands --json`；
  尝试 ACP `available_commands_update`，否则 session/new 后简短 `/help` 提示；
  `/help` 与 print-commands 同源。
- 验收：命令/别名/usage/summary/idle-only 稳定；未知命令拒绝；无隐藏参数泄漏。
- 预估：1.5d

#### M15-03 /session 与 /budget

- [x] 状态：done（2026-12-09；共享 `/session`/`/budget`，ACP/attach/本地命令面；context/queue/limits/last-turn/stop status；chat 同步基础版本）
- 依赖：M15-01
- 设计依据：design.md §37.4
- 内容：新增共享命令 `/session`（ACP/内部 id、key、workspace、model、context、
  queue）与 `/budget`（turn token/cost、上限、0=disabled、stop reason、最近压缩
  fallback 类别）；ACP/attach/Web 同源；`/status` 增加版本与 ACP key。
- 验收：字段与 session/log 一致；无 prompt/命令正文；长会话可解释 budget stop。
- 预估：2d

#### M15-04 附件与命令路由

- [x] 状态：done（2026-12-09；ACP 斜杠命令+图片在上传/模型前拒绝；命令始终走命令面，普通附件消息保持原路径）
- 依赖：M15-00
- 设计依据：design.md §37.5
- 内容：ACP 在附件处理前分流斜杠命令；不接受附件的命令返回稳定拒绝；
  普通消息保持现有附件路径；不写附件引用到命令结果。
- 验收：带附件 `/status` 不调用模型；普通附件消息不受影响；审计脱敏。
- 预估：1d

#### M15-05 shelton status

- [x] 状态：done（2026-12-09；只读 `shelton status` 聚合版本/serve/DB/queue checks，支持 `--json`/socket 覆盖；无写库）
- 依赖：M15-01
- 设计依据：design.md §37.6
- 内容：只读聚合版本、serve 状态、profile lock、schema/WAL、queue、活跃
  sessions、预算与最近错误；`--json`；不重启、不写库。
- 验收：serve 运行/停止均可读；无正文/密钥；退出码稳定（0/1/2）。
- 预估：1d

#### M15-06 v1.11 集成与门禁

- [x] 状态：done（2026-12-09；`m15_demo_test.go`、`scripts/m15-gate.sh`、`make m15-gate`；真实 serve+ACP 覆盖命令发现/session/budget/附件拒绝/status/paseo doctor）
- 依赖：M15-01..M15-05
- 设计依据：design.md §37.8
- 内容：`m15_demo_test.go` 真实 serve + ACP/Paseo 风格 prompt、命令广告、
  `/session`/`/budget`、附件拒绝、status；`scripts/m15-gate.sh`；release notes/
  checklist/索引/限制；schema v6 与历史 interop skip。
- 验收：`make check`、全量 `-race`、`make m15-gate`、Markdown 与安全语料通过；
  无 P0；Paseo 手工验收清单。
- 预估：1.5d

#### M15-07 /doctor、/logs 与压缩可读性（P1）

- [x] 状态：done（2026-12-09；`/doctor`、`/logs [n]` 脱敏尾部、`/compact` 前后 context/previous session/fallback 信息；ACP/本地/chat 接入）
- 依赖：M15-03
- 设计依据：design.md §37.7
- 内容：只读 `/doctor`（config/DB/provider/serve/queue）、`/logs [n]`（脱敏尾部）、
  `/compact` 前后 token/段/fallback 原因；不输出 provider 原文。
- 验收：无密钥；fallback 原因稳定；`/compact` 不改变压缩语义。
- 预估：1.5d

#### M15-08 /find、/sessions 与 /resume（P1）

- [x] 状态：done（2026-12-09；`/find` 只返回 session/conversation/source，`/sessions` 有界列表；`/resume` 在 ACP 返回映射并指向 `session/load`/`attach --resume`）
- 依赖：M15-03
- 设计依据：design.md §37.7
- 内容：复用只读 session search/list；`/find` 返回 id/标题/摘要；`/sessions`
  有界列表；`/resume <id>` 映射/重绑 ACP 会话；不打印 transcript。
- 验收：未知/过期 id 拒绝；workspace/审批边界不绕过；无正文泄漏。
- 预估：2d

#### M15-09 completion 与 paseo setup（P1）

- [x] 状态：done（2026-12-09；bash/zsh/fish completion；`shelton paseo setup` 默认打印，`--write` 备份后写入 0600）
- 依赖：M15-02
- 设计依据：design.md §37.6/§37.7
- 内容：bash/zsh/fish completion；`shelton paseo setup` 打印/校验配置，显式
  `--write` 才写入并先备份；`logs --follow` 限 TTY。
- 验收：completion 可生成；setup 不改文件除非显式；备份 0600。
- 预估：1.5d

#### M15-10 ACP MCP 与历史重放（P2）

- [x] 状态：done（2026-12-09；ACP `mcpServers` 保持明确不支持并保留安全配置；`session/load` 增加工具活动/100 条截断提示）
- 依赖：M15-06
- 设计依据：design.md §37.7
- 内容：评估/实现 ACP `mcpServers` 或保持明确不支持；`session/load` 增加
  工具调用摘要与截断提示。
- 验收：不支持时错误清晰；支持时安全评审通过；历史重放无重复副作用。
- 预估：3d

**M15 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M15-A 设计冻结 | M15-00 | §37 定稿 |
| M15-B 就绪与发现 | M15-01、M15-02 | serve 就绪、命令广告 |
| M15-C 可解释性 | M15-03、M15-04、M15-05 | session/budget/附件/status |
| M15-D 门禁 | M15-06 | v1.11 集成门禁 |
| M15-E P1 | M15-07..M15-09 | doctor/logs/search/completion |
| M15-F P2 | M15-10 | ACP MCP/历史重放 |

**M15 依赖与并行**：

- M15-01 是 M15-03 前置；M15-02 独立于 M15-03。
- M15-04 与 M15-03 可并行；M15-05 依赖 M15-01。
- M15-06 依赖 P0；P1/P2 延期需在 PLAN 记录。
- P0 约 8.5 人日，含 P1/P2 约 17 人日。

**v1.11 发布门禁**：

- [x] serve 停止时 ACP 返回可操作错误；`--ensure-serve` 不并发启动 runtime。
- [x] `/help` 与 `acp --print-commands` 同源；Paseo 能发现命令或收到提示。
- [x] `/session`/`/budget` 与 session/log 一致；0 预算显示 disabled。
- [x] 带附件命令不进入模型；普通附件路径不回归。
- [x] `shelton status` 只读、无密钥；`make check`/`make m15-gate`/15s soak/
      Markdown 通过；schema v6。
- [x] 发布说明记录 ACP `/resume` 映射与 MCP 保持不支持的边界。

---

### M17：会话恢复、分支与归档（v1.12，v1.11 之后）

**目标**：保留 session-key + 多入口 + Actor 串行模型，新增 Codex 风格的
Resume / Fork / Archive 语义；不引入 rollout 文件或事件溯源存储。

**P0 范围**：M17-00..M17-04，Schema v7、Resume/Fork/Archive、CLI、Dashboard。
**P1 范围**：M17-05 ACP/Gateway 适配与跨入口 key 加载。

#### M17-00 设计冻结

- [x] 状态：done（2026-12-13；design.md §38 定稿；零代码、零迁移）
- 设计依据：design.md §38
- 内容：确定 Resume 续写 segment、Fork 复制、Archive conversation、turn-level
  ownership、schema v7、API/CLI/Dashboard 边界。
- 验收：关键决策五条写入 §38.16；不改变现有运行时。
- 预估：2d

#### M17-01 schema v7 与 Store

- [x] 状态：done（2026-12-13；schema v7、Archive/Unarchive、Resume 续写 segment、Fork transcript；Store 测试通过）
- 依赖：M17-00
- 设计依据：design.md §38.3–§38.7
- 内容：conversations 增加 archived_at/archive_reason/
  forked_from_conversation_id；新增索引；Store 实现 Archive/Unarchive、
  Resume（active/interrupted/ended/compressed）、Fork（边界校验、messages/FTS
  复制、事务与零残留）。
- 验收：v6→v7 备份与迁移；归档过滤；fork 不复制 usage/approvals/queue；
  resume 不产生双 active segment；race 通过。
- 预估：5d

#### M17-02 Runtime、Local API 与 turn ownership

- [x] 状态：done（2026-12-13；Runtime Resume/Fork/Archive/Unarchive、Local API、archived Chat 拒绝、turn lifecycle 测试通过）
- 依赖：M17-01
- 设计依据：design.md §38.8–§38.9
- 内容：ResumeSession/ForkConversation/ArchiveConversation/
  UnarchiveConversation；key 切换与旧段 end_reason；running/queue/approval
  拒绝；session 事件补充 turn owner；Local API 路由、错误码、认证与审计。
- 验收：多入口同 key；running 时 resume 拒绝；switch 正确结束旧段；
  approval 竞争幂等；不需要重启 serve。
- 预估：5d

#### M17-03 CLI

- [x] 状态：done（2026-12-13；session resume/fork/archive/unarchive CLI 在线模式与 --include-archived）
- 依赖：M17-02
- 设计依据：design.md §38.10
- 内容：`session resume/fork/archive/unarchive`、`session list
  --include-archived`；离线/在线路径与 profile 锁规则；JSON 输出。
- 验收：serve 运行时在线操作；停止时离线 resume；错误码稳定；无正文泄漏。
- 预估：3d

#### M17-04 Dashboard

- [x] 状态：done（2026-12-13；Sessions 详情 Resume/Fork/Archive 操作、Chat key 切换；archived filter 待补）
- 依赖：M17-02
- 设计依据：design.md §38.11
- 内容：Sessions 详情 Resume/Fork/Archive/Unarchive；Chat 切换 key；
  archived filter；Recent 排除 archived；移动端操作；CSRF/confirm。
- 验收：Resume 后 Chat 打开正确 conversation；Fork 原会话不变；Archive
  隐藏且可恢复；浏览器 smoke 通过。
- 预估：4d

#### M17-05 ACP / Gateway 适配（P1）

- [x] 状态：done（2026-12-13；评估完成：ACP 保持 acp:local 隔离，Paseo 无法传自定义 key；记录 limitation，不阻塞 P0）
- 依赖：M17-02
- 设计依据：design.md §38.12
- 内容：评估 `acp --session-key` 或 ACP 扩展；gateway `/resume` 的
  principal/scope 校验；cron/subagent 禁止 Resume/Fork；archived binding 规则。
- 验收：ACP 现有 session/load 不回归；跨入口 key 加载有明确边界；gateway
  不能通过 archived conversation 绕过授权。
- 预估：3d

#### M17-06 集成门禁与发布

- [x] 状态：done（2026-12-13；tag `v1.12.0` → `dfa30df`，Release run `49069565296`；schema v7、M17 gate、浏览器 smoke、15s soak、release/deploy/upgrade smoke 通过）
- 依赖：M17-01..M17-04；M17-05 可延期
- 设计依据：design.md §38.14
- 内容：m17 demo/gate、schema v7 与 v6 互开/迁移、浏览器 smoke、15s soak、
  备份/恢复、发布说明与检查清单。
- 验收：`make check`、全量 `-race`、`make m17-gate`、浏览器 smoke、Markdown
  检查通过；无 P0；发布材料完整。
- 预估：4d

**M17 内部里程碑**：

| 里程碑 | 包含任务 | 结果 |
|---|---|---|
| M17-A 设计冻结 | M17-00 | §38 定稿 |
| M17-B 存储语义 | M17-01 | schema v7、Resume/Fork/Archive |
| M17-C 运行时/API | M17-02 | 多入口 turn-level ownership |
| M17-D 用户入口 | M17-03、M17-04 | CLI + Dashboard |
| M17-E 扩展 | M17-05 | ACP/Gateway |
| M17-F 门禁 | M17-06 | v1.12 门禁 |

**M17 依赖与边界**：

- M17-01 是 M17-02 的前置；M17-03/M17-04 可并行。
- M17-05 不阻塞 P0；如果 ACP 无法传递自定义 session ID，记录为 limitation。
- 不支持在旧 ending segment 上直接追加；Resume 创建续写 segment。
- Archive 不等于 Delete；Delete 继续不可恢复。
- schema v7 不兼容 v1.11 二进制；回滚需恢复 v6 备份。

---

## 5. 关键路径与依赖

### 5.1 关键路径

```text
M0-01 骨架
  → M0-03 配置
  → M0-05 模型
  → M0-06 存储
  → M0-07 Provider
  → M0-09 Agent Loop
  → M0-10 CLI
  → M0-11 M0 门禁
  → M1-01 流式/事件
  → M1-02 Tool Registry
  → M1-03 local Env/terminal
  → M1-05 审批
  → M1-06 Prompt
  → M1-09 压缩
  → M1-10 SessionActor
  → M1-12 M1 门禁
  → M2-01 serve/本地 API
  → M2-03 Telegram
  → M2-05 Cron
  → M2-10 MVP 门禁
  → M4-01 跨平台
  → M4-05 v1.0 发布
  → M5-00 设计冻结
  → M5-01 Gateway Core
  → M5-03 Principal/Binding
  → M5-04 持久 Inbox
  → M5-05 Command Service
  → M5-06 Local Channel
  → M5-07 持久 Outbox
  → M5-08 Cron / M5-09 Subagent
  → M5-10 恢复/幂等
  → M5-11 可观测性/安全
  → M5-12 v1.1 门禁
  → M6-00..M6-06 v1.2 门禁
  → M7-00..M7-06 v1.3 门禁
  → M8-00 v1.4 设计冻结
  → M8-01 只读在线检索
  → M8-02 统一命令面
  → M8-03 在线安全删除
  → M8-04 / M8-05 P1
  → M8-06 v1.4 门禁
  → M9-00 v1.5 设计冻结
  → M9-01 网络访问安全底座
  → M9-02 web_extract / M9-03 web_search
  → M9-04 MCP Streamable HTTP（P1）
  → M9-05 v1.5 门禁
  → M10-00 v1.6 设计冻结
  → M10-01 模型目录/元数据 / M10-02 超时/重试 / M10-03 诊断
  → M10-04 / M10-05 P1
  → M10-06 v1.6 门禁
```

### 5.2 可并行任务

- M0-03 配置 / M0-04 日志 / M0-05 模型 可部分并行。
- M1-06 Prompt / M1-07 Memory / M1-08 Skills 可与 M1-03/04/05 工具安全线并行（接口先定）。
- M2-03 Telegram / M2-04 Webhook / M2-05 Cron / M2-06 Subagent / M2-07 MCP 在 M2-01 完成后可并行。
- M3-01 Docker / M3-02 SSH 可并行；M3-03/04 provider 可并行；M3-05 Dashboard / M3-06 Hub / M3-07 Curator 可并行。
- M5-02 Telegram/Webhook 包装与 M5-03 Principal/Binding 在 M5-01 后并行；M5-04 Inbox 与 M5-05 Command Service 在 M5-03 后并行。
- M5-08 Cron / M5-09 Subagent 在 M5-07 后并行；M5-10 依赖两者；M5-11 可在 M5-10 后半段并行（接口先定）。
- M8-01、M8-04、M8-05 可并行；M8-02 依赖 M8-01；M8-03 依赖 M8-02；M8-06 依赖全部 M8 任务。
- M9-01 是 M9-02/M9-03 的前置；M9-02 与 M9-03 可并行（NetGuard 接口先定）；M9-04 独立于 Web，可与 M9-02/M9-03 并行；M9-05 依赖 M9-01..M9-03，并在 M9-04 未延期时一并验证。
- M10-01 与 M10-02 可并行；M10-03 依赖两者；M10-04 依赖 M10-01；M10-05 依赖 M10-01/M10-04；M10-06 依赖 P0，P1 纳入时一并验证。

### 5.3 依赖冻结点（接口先定）

以下接口应在对应任务开始前冻结，避免并行开发返工：

| 接口 | 冻结时间 | 对应任务 |
|---|---|---|
| `model.Message`/`Event` | M0-05 完成 | M0-05 |
| `Provider` | M0-07 开始前 | M0-07 |
| `Store` | M0-06 开始前 | M0-06 |
| `Tool`/`Registry` | M1-02 开始前 | M1-02 |
| `Environment` | M1-03 开始前 | M1-03 |
| `ApprovalBroker` | M1-05 开始前 | M1-05 |
| `ContextEngine` | M1-09 开始前 | M1-09 |
| `PlatformAdapter` | M2-03 开始前 | M2-03 |
| `SessionActor` 命令 | M1-10 开始前 | M1-10 |
| `Gateway Envelope/Principal/Binding` | M5-01 开始前 | M5-01、M5-03 |
| `Channel`/`InternalOrigin` | M5-01 开始前 | M5-01、M5-02 |
| `Inbox` 状态机 | M5-04 开始前 | M5-04 |
| `CommandService`/审批 Presenter | M5-05 开始前 | M5-05 |
| `Outbox` 状态机 | M5-07 开始前 | M5-07 |
| `NetGuard`/Web fetch/search | M9-01 开始前 | M9-01、M9-02、M9-03 |
| MCP transport | M9-04 开始前 | M9-04 |
| 模型元数据/Provider 超时重试 | M10-01/M10-02 开始前 | M10-01、M10-02、M10-03 |
| 上下文可见性/后台压缩 | M10-04/M10-05 开始前 | M10-04、M10-05 |

---

## 6. 质量门禁

### 6.1 每个任务的最小检查

```bash
gofmt -l .              # 应无输出
go vet ./...
go test ./...
go test -race ./...     # 至少涉及的包
CGO_ENABLED=0 go build ./...
```

或统一：

```bash
make check
```

### 6.2 每个阶段的门禁

| 阶段 | 自动化 | 手工 demo | 安全 | 文档 |
|---|---|---|---|---|
| M0 | 单元 + store 集成 + fake provider + race | 对话/重启恢复 | 密钥不落日志 | README/配置 |
| M1 | prompt golden、工具契约、审批、路径、压缩、race | 多步任务 + 记忆/技能 | 黑名单/路径/注入 | 工具/记忆/技能用法 |
| M2 | gateway fake、cron 时钟、subagent、MCP fake、soak | Telegram + cron + 子 Agent | 授权/配对/审计 | 常驻部署/配置 |
| M3 | provider 契约、docker/ssh、dashboard e2e、hub 扫描 | 容器任务/fallback/Dashboard | 容器加固/SSRF/导入 | Dashboard/Hub/安全 |
| M4 | 跨平台 build、benchmark、故障演练 | 干净安装/升级/恢复 | 发布审计 | 完整用户文档 |
| M5（v1.1） | Envelope/Channel 契约、inbox/outbox 状态机、kill -9、race | CLI/attach/Telegram fake/cron/subagent 全入口 | principal 伪造/重放/跨 session 审批/队列洪水/outbox 泄漏 | Gateway 契约/迁移/回滚 |
| M9（v1.5） | NetGuard 语料、Web fetch/search fake、MCP HTTP 契约、race | 真实 URL/SearXNG/Brave/远程 MCP 手工 | SSRF/DNS rebinding/egress/密钥 | Web/MCP HTTP 配置与限制 |
| M10（v1.6） | 模型元数据矩阵、SSE 停流/5xx/429、doctor thinking 模型、race | 真实 Claude/OpenAI/DeepSeek 端点手工 | 超时/重试边界、无密钥泄漏 | 模型/超时/诊断/回滚 |

### 6.3 测试矩阵

| 类型 | 覆盖 | 何时做 |
|---|---|---|
| 单元测试 | 纯函数、解析器、校验器、脱敏、路径 | 每个任务 |
| 契约测试 | provider 请求/响应/SSE；MCP JSON-RPC；Gateway Envelope/Channel；Web 抓取/搜索 provider；模型目录/元数据覆盖/超时重试 | M0-07、M1-01、M2-07、M3-03/04、M5-01/02/06、M9-02/03/04、M10-01/02 |
| Golden 测试 | system prompt、压缩摘要结构、工具 schema | M0-08、M1-06、M1-09 |
| 存储集成 | 迁移、FTS、CJK、并发写、血缘；Principal/Binding/Inbox/Outbox | M0-06、M1-09、M2-08、M5-03/04/07 |
| 安全语料 | 审批、黑名单、路径穿越、SSRF、注入、密钥；principal 伪造/重放/队列洪水；DNS rebinding/metadata | M1-05、M1-07、M1-12、M3-06、M5-11、M9-01 |
| 并发/竞态 | SessionActor、工具并行、LRU、cron、inbox/outbox worker/租约；后台压缩与新 turn 竞态 | M1-10、M2-05、M2-10、M5-04/07/10、M10-05 |
| E2E | CLI、attach、serve、Telegram fake、Dashboard；Gateway 全入口；Web/MCP HTTP | M0-11、M1-12、M2-10、M3-05/09、M5-12、M9-05 |
| 故障注入 | 断网、429、kill -9、磁盘满、DB 损坏；重复入站/租约过期；SSE 停流/首字节/5xx/Retry-After | M2-10、M4-04、M5-10/12、M10-02 |
| 性能 | 启动、内存、100 会话、压缩、搜索 | M4-04 |

---

## 7. 风险与触发条件

| 风险 | 触发信号 | 应对 | 负责阶段 |
|---|---|---|---|
| 范围膨胀 | 开始做 v1 范围外的平台/工具 | 回到 PLAN 的 MVP 清单；新任务需用户确认 | 全程 |
| 先做框架后做闭环 | 两周后仍无端到端对话 | 强制回到 M0 walking skeleton；砍非关键抽象 | M0 |
| Prompt 缓存回归 | golden test 失败 / 成本突然上升 | 检查动态内容；禁止 system prompt 变更 | M1+ |
| 消息不变量破坏 | provider 400 / tool 配对错误 | 先修 `model.Repair` 与测试；不绕过 | M0/M1 |
| SQLite 锁/损坏 | `database is locked`、WAL 异常 | 单写队列、busy_timeout、checkpoint、备份 | M0/M2 |
| 审批被绕过 | 安全语料失败 | 阻断合并；硬黑名单优先；补测试 | M1/M2 |
| 注入/SSRF | 外部内容触发异常行为；内网/metadata 可达；敏感 URL 进日志 | 包裹/扫描/NetGuard/DNS 固定/逐跳校验/默认关闭/审计脱敏；沙箱 | M1/M3/M9 |
| Provider 不稳定 | 429/5xx 频繁；长流无事件挂死；thinking 模型诊断误报 | 分层超时、可见输出前有界重试、fallback、模型元数据与诊断测试 | M1/M3/M10 |
| 常驻崩溃/泄漏 | soak 内存上涨、goroutine 增加 | pprof、超时、取消、LRU、重启恢复 | M2/M4 |
| 子 Agent 失控 | 并发/成本超限、孤儿进程 | 并发/深度/迭代/成本上限；所有权清理 | M2 |
| 技能/记忆污染 | 行为退化、超限 | 扫描、去重、Curator、人工审查 | M1/M3 |
| Windows 兼容 | 进程组/PTY 失败 | 构建标签；v1 以 Linux/macOS 为主，WSL 文档 | M4 |
| 依赖失控 | 引入大框架/cgo/外部服务 | 依赖审查；标准库优先；CGO off | 全程 |
| Gateway 状态机卡住/重复投递 | inbox/outbox 积压、unknown 增加、重复回复 | 单写者、显式状态机、租约/幂等键、kill -9 与对账测试；先冻结契约再实现 | M5 |
| 迁移期双路径回归 | 同一消息被旧/新路径处理，或历史 binding 丢失 | feature flag + no dual write + contract/行为对照；先包装后替换；保留回滚 | M5 |
| v1.1 范围膨胀 | 提前做 ACP/Web/新平台 | M5 非目标；新能力必须新增 PLAN 任务并经用户确认 | M5 |

---

## 8. 待确认决策（M0 内完成）

| # | 决策 | 默认值 | 影响 | 截止 |
|---|---|---|---|---|
| D1 | Go module path | **已确认：`shelton`**（发布到远程仓库时再评估改名） | import 路径、发布 | M0-01 |
| D2 | 项目许可证 | **已确认：暂不添加 LICENSE**（发布前再决定） | 发布/贡献 | M0-01 |
| D3 | 默认 live provider/model | OpenAI-compatible + 用户提供的端点 | M0 验收 | M0-07 |
| D4 | 首发消息平台 | Telegram（design 默认） | M2 范围 | M2-03 前 |
| D5 | Windows 原生支持程度 | 尽力构建；功能以 WSL 为准 | M4 范围 | M4-01 |
| D6 | Web Dashboard 是否纳入 v1.0 | 是（M3-05） | 范围/工期 | M3 开始前 |
| D7 | TUI 框架 | M0 纯 REPL；M2 Bubble Tea | 体验/依赖 | M2-01 |
| D8 | 是否支持 `.hermes.md` 兼容 | 是（design 已定） | 迁移体验 | M1-06 |
| D9 | 外部记忆 provider 是否 v1 支持 | 否（仅接口预留） | 范围 | M3 前 |
| D10 | 是否提供 OpenAI-compatible API server | P1（M3 之后可评估） | 集成能力 | M3 |

> D1/D2 已于 2026-11-25 确认。后续决策变更需更新本表并同步 `design.md`。

---

## 9. 发布清单（v1.0）

- [ ] M0–M4 所有阶段门禁通过。
- [ ] `make check`、`go test -race ./...`、`govulncheck ./...` 通过。
- [ ] Linux/macOS/Windows（或 WSL）构建产物可用。
- [ ] 干净机器安装 → 配置 → 首次对话 ≤ 5 分钟。
- [ ] Telegram（或首发平台）端到端验证。
- [ ] cron、子 Agent、MCP、压缩、记忆、技能演示通过。
- [ ] 审批/硬黑名单/路径/SSRF/密钥安全测试通过。
- [ ] 崩溃恢复、升级、备份/恢复演练通过。
- [ ] 文档完整：快速开始、配置、安全、FAQ、迁移。
- [ ] CHANGELOG、LICENSE、SECURITY.md、版本信息就绪。
- [ ] 无已知 P0 缺陷；P1 缺陷记录并评估。
- [ ] 发布产物含 SHA256；安装脚本校验通过。

---

## 10. 进度日志

> 每次完成任务或阶段门禁后追加一行；不要删除历史。

| 日期 | 阶段 | 任务/门禁 | 状态 | 备注 |
|---|---|---|---|---|
| 2026-11-25 | — | 计划创建 | done | 依据 design.md v0.1；尚未开始实现 |
| 2026-11-25 | — | PLAN.md / CLAUDE.md 完成 | done | 下一步：M0-01 仓库骨架 |
| 2026-11-25 | M0 | M0-01 仓库骨架与工程基线 | done | D1=`shelton`，D2=暂不添加 LICENSE；`make check` 通过；下一步 M0-02 |
| 2026-11-25 | M0 | M0-02 CI 基线 | done | GitHub Actions workflow + 本地 `make check`；本地模拟交叉编译通过；GitHub 远程首次运行待推送后确认；下一步 M0-03 |
| 2026-11-25 | M0 | M0-03 配置、Home 与 Profile | done | config 包 + 严格 YAML/.env/profile/路径/校验 + `config check` + 样例；`make check` 通过；下一步 M0-04 |
| 2026-11-25 | M0 | M0-04 日志、脱敏与 panic 边界 | done | slog logger + redacting handler + 字段 helpers + Recover/Protect + 测试；`make check` 通过；下一步 M0-05 |
| 2026-11-25 | M0 | M0-05 领域模型与消息不变量 | done | message/content/tool/usage/session/event 类型 + ValidateSequence + Repair + 稳定 JSON + 错误码；随机修复 2000 组通过；下一步 M0-06 |
| 2026-11-28 | M0 | M0-06 SQLite 存储与迁移 | done | schema v1 + FTS5/trigram + 迁移备份/幂等 + 单写并发 + repository；sqlite v1.59.0（Go 1.25 兼容）；`make check`/race/交叉编译通过；下一步 M0-07 |
| 2026-11-28 | M0 | M0-07 Provider 契约与 OpenAI Chat（非流式） | done | provider 接口/模型目录/router+别名+fake+config factory；openai_chat 请求/响应/usage/错误分类；httptest 成功/401/403/404/408/429/5xx/超时/畸形 JSON/超大响应；无密钥泄漏；`make check`/race/4 平台交叉编译通过；下一步 M0-08 |
| 2026-11-28 | M0 | M0-08 最小 Prompt 组装 | done | 固定身份/规则 block + 预留分层/cacheable + 工具指导；PromptSnapshot（内容/工具 schema 哈希、模型限制、token 估算、创建时间）；`internal/ctxmgr` ASCII/CJK 启发式 + 输入预算；golden + 字节稳定/时钟无关测试；`make check`/race/4 平台交叉编译通过；下一步 M0-09 |
| 2026-11-28 | M0 | M0-09 最小 Agent 循环 | done | Runner（别名 AgentRunner）+ per-session turn 守卫/取消恢复/panic 边界；prompt + provider Collect + assistant 落盘；迭代上限总结；usage 写回；Store 批量追加/usage；context overflow 错误码与 openai_chat 分类；`make check`/race/4 平台交叉编译通过；下一步 M0-10 |
| 2026-11-28 | M0 | M0-10 CLI chat（standalone） | done | `internal/app.Chat` composition root + profile 锁（Unix flock/Windows 独占句柄）+ `shelton chat` 交互/`-q`/`--resume`/斜杠命令/Ctrl-C；session/usage/错误展示；fake OpenAI 端到端、锁冲突与取消测试；顺带修复 `provider.Collect` 取消/流关闭竞争；`make check`/race/4 平台交叉编译通过；真实外部端点待有密钥时手动验证；下一步 M0-11 |
| 2026-11-28 | M0 | M0-11 M0 集成、文档与门禁 | done | 真实 CLI 子进程 + 临时 `SHELTON_HOME` + fake OpenAI endpoint 的 chat→exit→resume E2E；密钥不进日志/DB/输出；README 快速开始/demo/限制；`make check`/未缓存 race/4 平台交叉编译通过；下一步 M1-01 |
| 2026-11-28 | M0 | M0 门禁 | passed | 全部 M0 任务完成；demo 可重复；安全与文档检查通过；进入 M1 |
| 2026-11-28 | M1 | M1-01 事件总线与流式输出 | done | 事件总线/CLI 流式渲染/OpenAI Chat SSE（含 tool-call 聚合、大小上限、非流式降级）/usage 事件；E2E 使用真实 SSE；`make check`/未缓存 race/交叉编译通过；下一步 M1-02 |
| 2026-11-28 | M1 | M1-02 Tool 接口、Registry 与 Toolset | done | Tool/ApprovalPolicy、严格 schema 子集与注册时冻结、toolset/预设解析、每快照可用性检查、结构化工具错误、panic 恢复、参数/输出上限与脱敏；`tooltest.Echo` 集成测试；`make check`/未缓存 test+race/4 平台交叉编译通过；下一步 M1-03 |
| 2026-11-28 | M1 | M1-03 本地执行环境、terminal 与后台进程 | done | `internal/env` + local（进程组、超时/取消 kill 组、env 白名单、cwd、16 KiB/流有界捕获）；`terminal` 与 `process` 工具（list/poll/wait/log/kill）、内存 Manager（64 条、淘汰、关闭语义）；真实 local 端到端测试覆盖孙进程清理与轮询；`make check`/未缓存 test+race/4 平台交叉编译通过；下一步 M1-04 |
| 2026-11-28 | M1 | M1-04 文件工具与路径安全 | done | `internal/security.PathGuard`（canonical root、缺失路径祖先解析、containment、受保护路径、符号链接/悬空/FIFO 拒绝）；`env.Environment` 文件契约 + local 有界读/原子写/Stat/Glob/Grep；`read_file`/`write_file`/`patch`/`search_files` 与结构化错误；配置默认保护 `config.yaml`/`memories/`/profile 文件；安全语料、原子性与 race 测试；`make check`/未缓存 test+race/4 平台交叉编译通过；下一步 M1-05 |
| 2026-11-28 | M1 | M1-05 审批引擎（manual + 硬黑名单） | done | `internal/approval` 分类器 + Broker（off/smart 回退、超时/取消拒绝、once/session/always/deny、session 隔离、always 两步确认、事件/审计边界）；terminal 执行前授权与容器预留；安全语料、race、终端集成测试；CLI/gateway 前端与 DB/JSONL 审计留 M1-11/M2-01/M2-09；下一步 M1-06 |
| 2026-11-28 | M1 | M1-06 完整 PromptBuilder | done | 8 层固定顺序 + SOUL/项目根上下文/工具与模型指导 + transient；PathGuard 限制、UTF-8/BOM/CRLF 规范化、20k rune 头尾截断；`internal/security` 注入扫描覆盖指令覆盖/系统 prompt 泄漏/隐藏/凭据/不可见 Unicode；Snapshot Encode/Decode/CacheBoundary 持久化到现有列，Runner 按会话冻结并在 resume 兼容时复用；基础/完整 golden 与优先级、恶意内容、符号链接、截断、冻结恢复测试；`make check`/未缓存 test+race/4 平台交叉编译通过；memory/skills 真实快照、Anthropic cache_control、子目录 hint tracker 留后续；下一步 M1-07 |
| 2026-11-28 | M1 | M1-07 记忆系统与 `memory` 工具 | done | `internal/memory` 双文件/rune 上限/`§` 多行条目/唯一匹配/重复与超限状态/原子写 0600/跨 Manager 目录锁；`security.ScanMemory` 叠加凭据与持久化扫描并 fail closed；46 字符快照头 + 用量，Runner 新会话注入并冻结、resume 复用；`app.Chat` 接入；`memory` 工具 add/replace/remove 返回实时 entries/usage，cron/subagent/readonly 预设排除；测试覆盖并发、重启、BOM/CRLF、恶意内容、工具与 app E2E；`make check`/未缓存 test+race/5 平台交叉编译通过；工具循环接入、scan_memory 配置接线、curator 留后续；下一步 M1-08 |
| 2026-11-28 | M1 | M1-08 Skills 系统 | done | `internal/skill` frontmatter 解析/本地+只读 external 发现/平台与工具条件过滤/3000 token 预算 L0 索引/`View` 支持文件与 PathGuard 逃逸防护/六种 manage 动作与原子 0600 写入；`security.ScanSkill` 复用注入与凭据扫描；`skills_list`/`skill_view`/`skill_manage` 工具与结构化错误；Runner `SkillsIndexProvider` 冻结注入；`app.Chat` 索引接入与 `/<skill>` user 消息展开，system prompt 不变；subagent 预设排除 `skill_manage`；测试覆盖解析/条件/预算/逃逸/恶意内容/工具/快照/app E2E；`make check`/未缓存 test+race/5 平台交叉编译通过；工具循环、Hub 导入/bundle、`/skills reload`、curator 留后续；下一步 M1-09 |
| 2026-11-28 | M1 | M1-09 上下文压缩、微压缩与会话血缘 | done | `internal/ctxmgr` token 估算/usage 校准/preflight 阈值/保护尾部计划/结构化摘要与确定性兜底/大工具结果 artifact+头尾预览；`prompt.BlockContextSummary` 固定层；Store 原子 `CompactSession`（parent_session_id、binding 重定向、父段 ended、旧消息与 FTS 保留、回滚）与 trigram+LIKE `SearchMessages`；Runner 每次模型调用预检、摘要后切换子段/刷新快照/发 `context.compressed`、usage 校准、公开 `Compact`；`app.Chat` 接线配置/artifacts、`/compact`、压缩后 session id 跟随、resume 自动定位 active 子段；测试覆盖触发/工具对完整/摘要失败降级/手动压缩/微压缩/resume/store/FTS/prompt/app；`make check`/未缓存 test+race/5 平台交叉编译通过；gateway 85% 压缩、artifact TTL、独立摘要模型留后续；下一步 M1-10 |
| 2026-11-28 | M1 | M1-10 中断、排队、并行工具与结果处理 | done | `internal/session.Actor` 状态机/有界 mailbox/单 turn 串行/中断取消/queue 模式/`SubmitQueued`/仅 idle compact/关闭与 panic 边界；Runner 工具循环（工具定义进入 prompt tool guidance/schema 哈希并下发给 provider、tool_calls 执行后继续、取消时先落 assistant tool-call 与 `CANCELED` 结果、无部分 assistant）；同批工具并行上限 8、`Interactive` 整批串行、按原始顺序落盘；`internal/tool` 统一脱敏/artifact（0600、路径净化、containment）/头尾预览/失败截断/空错误结构化；`app` 本地环境+进程管理器+artifacts 组合，probe-freeze 技能可用性，危险命令无审批前端时 `APPROVAL_REQUIRED`；异步 TTY REPL 新增 `/stop`、`/queue`、`/queue <msg>`、`/new` 语义，管道输入保持顺序；测试覆盖 Actor、并行/串行/顺序、取消、artifact/脱敏、CLI `/stop`/`/queue` 与工具调用 E2E；`make check`/未缓存 test+race/5 平台交叉编译通过；`/approve`/`/deny` 前端与命令注册表留 M1-11，docker/ssh、gateway Actor、排队持久化留后续；下一步 M1-11 |
| 2026-11-28 | M1 | M1-11 CLI 命令系统与斜杠命令 | done | `internal/command` 集中注册表（规范名/别名/唯一前缀/歧义与未知错误/RawArgs/bypass·interrupt·idle-only 策略）；CLI 接入 `/new`、`/reset`、`/stop`、`/status`、`/model`、`/queue`、`/approve`、`/deny`、`/skills`、`/skills reload`、`/memory`、`/compact`、`/resume`、`/help`、`/exit`；未知斜杠先尝试技能展开后提示且不进模型；运行中 idle-only 拒绝、`/new` 取消并重建 Actor、`/model` 重建 Runner、`/skills reload` 经 `Runner.ReloadPrompt` 重建持久化快照；交互式 CLI 注入审批 Broker，审批事件渲染，`/approve`/`/deny` 直连 Broker 不阻塞 Actor；测试覆盖解析/前缀/歧义、审批期间 `/status` 与 idle-only、approve/deny 执行语义、模型切换、skills reload prompt、resume 继续历史与 race；`make check`/未缓存 test+race/5 平台交叉编译通过；`/cron` 随 cron 里程碑、gateway 命令适配器随 M2、`/reload` 与审批持久化留后续；下一步 M1-12 |
| 2026-11-28 | M1 | M1-12 M1 集成、安全回归与门禁 | done | `internal/app/m1_demo_test.go`：脚本化 fake provider 的完整 demo（读取→运行检查→patch→复检→写记忆→建技能→新会话复用）+ 安全回归（硬黑名单 manual/off、危险命令 fail-closed、路径穿越、注入记忆、超限记忆、审批超时）+ `-race`；`docs/m1-demo.md` 记录 demo/测试报告/门禁表/用法；README/PLAN 同步；`make check` exit 0、证据测试与五平台交叉编译通过；**M1 门禁通过，下一步 M2-01** |
| 2026-11-28 | M2 | M2-01 常驻运行时、本地 API 与 attach 客户端 | done | `internal/localapi` HTTP/JSON+SSE server/client（Unix socket、TCP bearer token、错误映射、有界请求/响应）；`app.Runtime` 常驻装配（profile 锁、SQLite、provider、审批事件路由、memory/skills/工具冻结、per-key Actor+事件总线+binding 恢复/压缩跟随）；`shelton serve`（Unix `0600`、TCP loopback+`0600` token 文件、优雅退出）、`shelton attach`（事件流、审批、`/status`/`/stop`/`/queue`/`/new`、断线重连、不打开 DB）；`session` key 构建器；serve+attach 真实 Unix socket E2E、Runtime 重启恢复、session 隔离、审批端到端、TCP token 与 socket 权限测试；`make check`/未缓存 race/五平台交叉编译通过；Windows 命名管道与 `server.auto_start` 留后续，attach 高级命令仍用 standalone chat；下一步 M2-02 |
| 2026-11-28 | M2 | M2-02 运行时锁、恢复与优雅退出 | done | 复用 flock/独占句柄锁并改进冲突提示；用 `state_meta` 运行标记弥补 schema 无 `running` 状态，`Store.Recover` 启动 checkpoint/quick_check/标记 interrupted/清标记，Runtime 与 Chat 接入并在恢复后原 id 重开；优雅退出顺序为停入口→取消/落盘→checkpoint→释放锁；新增 store/app/turnstate 测试与真实二进制 kill -9 E2E（并发拒绝、历史可读、死 socket 替换、无 WAL/锁残留）；cron 状态恢复推迟到 M2-05；`make check`/未缓存 race/五平台交叉编译通过；下一步 M2-03 |
| 2026-11-28 | M2 | M2-03 Telegram Adapter | done | `internal/gateway`：`PlatformAdapter`/规范化事件/`Router`/`Authorizer`/`Delivery`/媒体路径与去重；`internal/gateway/pairing`：8 位码、1h TTL、10min 限流、3 pending、5 次锁定 1h、`0600` 跨进程状态；`internal/gateway/platform/telegram`：`getMe`+long polling、私聊/群组/topic/caption/附件规范化、mention/`@otherbot` 过滤、multipart 发送/图片降级文档/下载限制、token 脱敏；`app.startGateway` 装配与 `.shelton/gateway-inbox`（`0700`/`0600`、符号链接逃逸拒绝）；`Runtime.MessagesForSession`；`shelton pairing list|approve|revoke`；命令 `/new`/`/stop`/`/status`/`/queue [msg]`/`/approve`/`/deny`/`/help`/`/<skill>`，运行中默认中断、queue 排队、审批旁路、idle-only 拒绝；分片/Markdown 降级/429 Retry-After/媒体/敏感文件名阻断；授权顺序与默认拒绝、`default_deny=false` opt-out；`docs/m2-telegram-gateway.md`；`make check`/未缓存 test+race/五平台交叉编译通过；Webhook 留 M2-04，gateway 高级命令/语音/编辑/后台压缩留后续；下一步 M2-04 |
| 2026-11-28 | M2 | M2-04 通用 Webhook Adapter | done | `internal/gateway/platform/webhook`：`POST application/json` HMAC-SHA256（`timestamp\nrequest-uri\nbody`，±5 分钟、常量时间比较）、64 KiB 上限（Content-Length+流式）、严格 JSON、route+message_id 10 分钟幂等、route→`gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`、启动时校验路径/标识/回调与重复；出站签名 POST 到 `callback_url`（query 参与签名、不跟随重定向、拒绝附件、2xx 可选 `message_id` 回执），429/408/5xx/网络错误映射 `RetryableError` 并由 `Delivery` 有界重试（3 次、尊重 Retry-After），4xx 不重试；`app.startGateway` 拆 telegram/webhook 并用 `gatewayRunner.routers` 统一启停与失败清理，webhook `AllowAllUsers`（HMAC 即凭证）且无 inbox/media roots；密钥仅 `.env`（≥16 字节、错误只报变量名）；`config.validate` route 校验与受信任集成警告；`docs/m2-webhook-gateway.md`；测试覆盖固定签名向量、错误/篡改/时间窗、两种超限、重放/跨 route、严格 JSON、回调签名/重定向/重试上界、config 与 app 装配；`make check`/未缓存 test+race/五平台交叉编译通过；gateway 高级命令/语音/编辑/后台压缩留后续；下一步 M2-05 |
| 2026-11-28 | M2 | M2-05 Cron | done | `internal/cron`：五段 cron（列表/范围/步长/名称、周 7→0、Vixie DOM/DOW OR）、`every`（1m–365d）、`every Nd at`、RFC3339 `at` 与 IANA 时区；新增 `cron_jobs`/`cron_runs` 迁移与 Store CRUD/due/原子 `ClaimCronRun`（旧 next、暂停、一次性置空）/`FinishCronRun`/`SetCronJobResult`，`Store.Recover` 把遗留 running 标 interrupted；Engine 1s tick、重叠 `skipped_overlap`、全局并发、超时、grace 内补跑一次/超 grace `missed`、无效 schedule 清理、取消与有界停止；Service 校验并管理任务；executor 独立 `conversation(kind=cron)`+`session(source=cron)`、技能正文注入、固定 workdir、cron 工具排除 `cronjob`/`memory`、脚本模式、gateway 投递；无头审批 `deny|allow_safe`；`cronjob` 工具与 `shelton cron list/show/add/pause/resume/run/runs/delete`；启动恢复不重跑被抢占的一次性任务；`docs/m2-cron.md`；测试覆盖 parser/engine/service/store/恢复/headless/工具/executor/投递/CLI；`make check`/未缓存 test+race/五平台交叉编译通过；默认回原会话投递/失败重试/跨 profile/事件触发留后续；下一步 M2-06 |
| 2026-11-29 | M2 | M2-06 子 Agent（Delegation） | done | `subagent_jobs` 增 `batch_id`/`task_index` 与索引（迁移 0003），Store 原子建批/条件抢占与完成/排队取消/整批选择/原子投递/恢复 unknown；`internal/subagent.Manager` 有界队列 + 固定 worker（默认 3）、批量 ≤10、rune 上限、按 `task_index` 汇总结算；`delegate_task` 单任务/批量、结构化错误；app executor 新建 subagent conversation/session（无父历史、SOUL 不加载、项目上下文/记忆快照/技能可用），继承父冻结工具并排除 `delegate_task`/`clarify`/`send_message`/`cronjob`/`code_execution`/`memory`/`skill_manage`，独立环境与进程管理器、无头审批、`delegation.model`；Runner `NoticeProvider` 下一轮投递摘要并重载历史；`/stop`/`/new`/`/resume`/Runtime 中断与关闭取消子批次；`docs/m2-subagent.md`；测试覆盖 manager/store/工具/app 隔离投递与 `/stop` 无孤儿进程；`make check`/未缓存 test+race/五平台交叉编译通过；深度 1/MCP/列表 UI 留后续；下一步 M2-07 |
| 2026-11-29 | M2 | M2-07 MCP Client（stdio） | done | `internal/mcp`：stdio JSON-RPC 2.0（`2024-11-05`）懒启动、initialize/initialized、分页 tools/list、tools/call、按 id 多路复用、进程组清理；`mcp__<server>__<tool>`/toolset `mcp:<server>`、include/exclude、非法名称/schema/注入描述跳过、schema 递归关闭 `additionalProperties`；env 仅安全基线+显式条目+PWD；单请求超时 `MCP_TIMEOUT`、崩溃/启动失败 250ms→30s 指数退避后按需重启、串行启动；结果 `untrusted:true` envelope、文本 100k/结构化 32k 上限、二进制仅摘要；新增 `approval.ToolRequest`/`Broker.RequestTool`（manual/smart 每次审批、off 放行、无前端 fail-closed、headless deny 全拒、allow_safe 仅 readOnly、always 不写 shell allowlist）；`app.setupMCP` 接入父 Agent/subagent/cron，Runtime/chat 关闭清理；`docs/m2-mcp.md`、config 示例；测试覆盖崩溃恢复/超时/env 隔离/分页过滤/审批/截断/并发；`make check`/未缓存 test+race/五平台交叉编译通过；stdio-only、无 list 热刷新、HTTP P1、Windows 子进程树限制；下一步 M2-08 |
| 2026-11-29 | M2 | M2-08 `session_search` 与 FTS 查询 | done | `internal/model` 新增 `SessionSearchQuery/Hit/Result`；`Store.SearchSessionMessages` 参数化跨会话检索：纯 ASCII 走 `messages_fts`，含非 ASCII 且每词 ≥3 rune 走 `messages_fts_trigram`，短 CJK 词回退多词 `LIKE ... ESCAPE '\'`；查询解析短语/词/前缀并逐词加引号，FTS 运算符按字面量处理；支持时间/来源/session 过滤、同 session 前后文、固定最新优先、`limit+1` hasMore 与 base64url 双向 scroll（id keyset + 查询指纹）；`session_search` 工具（toolset `memory`、封闭 schema、显式 context=0、结构化错误）接入父 Agent/子 Agent/cron；`app.SessionSearchCLI` 与 `shelton session search`（limit/context/before/after/source/session/scroll/json，持有 profile 锁）；`docs/m2-session-search.md`；测试覆盖 FTS/trigram/LIKE 路由、CJK/特殊字符、过滤、上下文、双向游标、工具/CLI/profile 隔离与 cron/subagent 可见性；`make check`/未缓存 test+race/五平台交叉编译通过；CLI 需停 serve、每页 ≤50、短 CJK 走 LIKE、JSON 转义标点限制留后续；下一步 M2-09 |
| 2026-11-29 | M2 | M2-09 用量、成本、审计与 doctor | done | 迁移 0004 新增 `usage_events`/`approvals`/`tool_audit`（`tool_audit` 含 turn/tool call，`approvals` 含调用方提供的 tool call 关联）；`model` 新增 usage/audit 记录与过滤器；`provider` 按百万 token 定价并在 factory 注册，缓存 token 从 input 费率中扣除；`Store.RecordUsage` 原子更新会话聚合并写逐次事件，`QueryUsage` 支持时间/session/model 过滤与按模型/会话/UTC 日聚合；`RecordToolAudit`/`RecordApproval` 只存脱敏摘要，审批请求先插入、决定后 upsert；只读 `OpenReadOnly`/`Inspect`（quick_check/schema/大小/WAL）支持 serve 运行时诊断；Runner 记录每次模型调用（含压缩）和每个工具调用的 turn/tool call 审计；`app.auditSink` 输出每日 JSONL（`0700`/`0600`、Detail 脱敏截断）并镜像 turn/压缩/错误/审批/cron/子 Agent/gateway 拒绝事件，best-effort 不阻塞 turn；`shelton usage`（today/session/model/since/until/json，退出码 0/1/2）；`shelton doctor`（profile/config/.env/DB/迁移/锁/磁盘/可选 provider 连通性，退出码 0/1/2，JSON）；`GET /healthz` 认证旁路，DB/profile 锁/gateway/cron 检查，仅 error 返回 503；`docs/m2-observability.md` 与定价示例；`make check`/未缓存 test+race/五平台交叉编译通过；限制：无 `/metrics`、预算停止、JSONL 轮转，Windows 磁盘检查 skip，成本依赖配置定价；下一步 M2-10 |
| 2026-11-29 | M2 | M2-10 M2 集成、Soak 与 MVP 门禁 | done | `TestM2MVPDemo` 真实二进制 demo（serve/local API/write_file/cronjob/HMAC webhook/healthz/SIGINT + usage/cron/audit/doctor 离线校验）；`TestM2ServeSoak` opt-in soak harness（真实 serve、多 local API 会话、`every 1m` cron、`/proc` RSS/线程/FD、DB/WAL、healthz goroutine、资源趋势/退出/WAL/usage/cron 断言、JSON 报告，`make soak`/`scripts/soak.sh`）；`m2_gate_test` 覆盖 429/断网恢复、并行子 Agent 隔离、审计写失败 best-effort；healthz runtime gauge + `Client.HealthReport`；doctor 磁盘 probe 注入；修复 `openai_chat` 断网误判 canceled；10m 缩放 soak 1783 turns/0 失败/10 cron runs/退出后 WAL 0；`make check`/未缓存 test+race/五平台/`make mvp-demo` 通过；偏差：72h 与真实 Telegram 手工留发布前；下一步 M3-01 |
| 2026-12-01 | — | design.md §26 Gateway-centric 提案与 v1.1/M5 计划 | planned | 方向已确认；§26 记录职责边界、Envelope/Principal/Binding、Inbox/Outbox、Channel 契约与分阶段迁移；`PLAN.md` 追加 M5-00..M5-12（约 22 人日）与 v1.1 门禁；不改变当前 M3-01 优先级；代码未开始 |
| 2026-12-01 | M3 | M3-01 Docker 执行后端 | done | 新增 `internal/env/docker` 加固单容器后端（read-only root、cap-drop ALL、no-new-privileges、pids limit、`--init`、默认 network none、tmpfs `/tmp`、workspace bind mount、默认宿主 UID:GID）；terminal/process 经 `docker exec`，文件工具在 bind mount 宿主侧复用 `local.Local` + `PathGuard`；启动/清理/超时/取消有界，启动失败与退出 `docker rm -f`；`app.newExecutionEnvironment` 接入 Runtime/cron/subagent，ssh 明确拒绝，配置校验 image/network；fake Docker CLI 单元与 app 装配测试 + 真实 Docker opt-in 集成测试（无 CLI/daemon/镜像时 skip）；`make check`、未缓存 race、五平台交叉编译通过；偏差：文件工具非逐文件 `docker exec`、每个 runtime/cron run/subagent 独立容器、Windows 宿主拒绝；本机无 Docker，真实集成未执行；下一步 M3-02 |
| 2026-12-02 | M3 | M3-02 SSH 执行后端 | done | 新增 `internal/env/ssh`：系统 OpenSSH multiplex master（`-M -N -S`、`-O check/exit`、私有 `0700` control dir）、严格主机密钥/BatchMode/`known_hosts`/私钥路径（内容不读取不记录）、连接错误映射 `UNAVAILABLE`；远端 workspace 必须绝对存在且拒绝系统目录与 `$HOME/.ssh`、`$HOME/.shelton`、`/etc`；Exec/Start 经 master 执行，超时/取消杀死本地客户端进程组并有界输出；ReadFile/WriteFile/Stat/Glob/Grep 由远程 POSIX 辅助脚本完成，含 realpath containment、保护路径、原子写、offset/limit、1000 条 Glob、5000 候选 Grep，固定退出码映射 FILE_NOT_FOUND/FILE_TOO_LARGE/SECURITY/TOOL_ERROR/UNAVAILABLE；保留宿主审批与硬黑名单，忽略并警告 env_passthrough；`app.newExecutionEnvironment` 接入 ssh，配置新增 port/known_hosts/workspace；fake ssh CLI 与 app 装配测试 + `SHELTON_SSH_TEST_*` opt-in 真实集成测试；`make check`、未缓存 race、五平台交叉编译通过；偏差：无 SFTP、Glob/Grep 候选截断、逐文件 SSH Grep、远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离、cron workdir 仍本地解析、远端 kill 非同步；本机无 sshd，真实集成未执行；下一步 M3-03 |
| 2026-12-02 | M3 | M3-03 Anthropic Messages Adapter | done | 新增 `internal/provider/anthropic`：system blocks、thinking/redacted_thinking 签名按序持久化与重放、tool_use/tool_result 分组（保留 `is_error`）、最多 3 个显式 `cache_control` 断点（API 上限 4，`cache_ttl` 5m/1h）、cache usage 归一化、SSE 增量解析（text/thinking/signature/input_json）、HTTP/SSE 错误分类与密钥脱敏、可见输出前单次非流式回退；factory 接入 `anthropic_messages`，config 校验 `cache_ttl`；golden 多轮请求、非流式响应 fixture 与 SSE 契约 fixture，覆盖断点数量/位置、思考重放、工具参数增量、事件错位/截断、错误映射、端点/请求头/降级/取消；新增 `docs/m3-anthropic-adapter.md`；`make check`、未缓存 race、五平台交叉编译通过；偏差：不支持 server tools/citations/files/batches，内置模型目录未收录 Claude 模型（32k/8k 保守元数据）；下一步 M3-04 |
| 2026-12-02 | M3 | M3-04 OpenAI Responses Adapter、Fallback 与 Credential Pool | done | 新增 `internal/provider/openai_responses`：`/v1/responses` 端点解析、`instructions` + input items（user/assistant/tool、`function_call`/`function_call_output`、扁平 function tools、`prompt_cache_key`、`store:false`），message/function_call item id 持久化到 `Message.Extras["openai_responses_items"]` 并回放；响应与 SSE 共用组装，处理 text/refusal/reasoning delta 与 completed/incomplete/failed/error，usage 归一化（Input 含 cached、CacheRead 子集、Reasoning），可见输出前单次非流式回退、错误分类与密钥脱敏；新增 `internal/provider/fallback.go`（顺序链、429/5xx/auth/timeout/unavailable 可回退、连续 3 次失败熔断 60 秒、成功标注实际 provider/model/Info、可见输出后不切换、MaxTokens 收敛）；新增 `internal/provider/pool.go`（多 key least-recently-failed + round-robin、401/403/429 轮换、60 秒冷却、5xx 不换 key、密钥不泄漏）；Router `SetFallbacks`/`ResolveChain` + 共享熔断；factory 注册 responses、多 key 自动 pool、`model.fallbacks`、`auxiliary` 独立链；config 支持 `api_key_env` 列表、`keys`、`model.fallbacks`、`auxiliary.fallbacks`/保留字段校验与字面量密钥 warning；Runner `SummaryTarget` 使压缩摘要、成本与 usage 使用辅助目标；新增 `docs/m3-responses-fallback.md`；测试覆盖 Responses 映射/SSE/降级、fallback 策略/熔断、key 轮换/冷却、router/factory/config 与辅助压缩归属；`make check`、未缓存 race、五平台交叉编译通过；偏差：fallback 不改变会话默认模型、熔断/key 冷却仅进程内、无退避重试、辅助路由仅压缩；下一步 M3-05 |
| 2026-12-02 | M3 | M3-05 Web Dashboard | done | 新增 `web/` embed 静态外壳与 `internal/dashboard` 数据 API；`/dashboard/` 公开无数据，`/local/dashboard/` 继承 bearer token，提供 sessions/有界 transcript（store `RecentMessages`）、memory、skills、cron/runs、secret-free config、审计日志与 usage；`dashboard.Data` 由 `app.Runtime` 实现，不直接打开 SQLite；前端 token 仅存 `sessionStorage`、fetch 解析 SSE 实时跟随活跃会话、DOM 无 innerHTML；cron pause/resume/run 需 `X-Shelton-Dashboard` + 同源 + `confirm=true`，写 `dashboard.action` 审计；新增静态/CSP、认证、CSRF、密钥脱敏、审计、usage 与 store 限界测试；`docs/m3-dashboard.md` + README/config/CLAUDE 同步；`make check`、未缓存 race、五平台交叉编译通过；偏差：只有 cron 可写、无多用户/RBAC/分页，日志仅最新日文件，浏览器需回环 TCP；下一步 M3-06 |
| 2026-12-02 | M3 | M3-06 Skills Hub 导入与 Bundles | done | 新增 `internal/skill/hub`（URL/GitHub codeload/官方 embed 来源、`skills/.hub/quarantine` 暂存、失败保留、`install.started/completed/rejected` JSONL 审计、UTF-8/注入/凭据/隐藏字符扫描、单文件 1 MiB 与总计 16 MiB 上限、只复制正文显式引用的 `references`/`templates`/`scripts`/`examples`/`assets` 文件、穿越/符号链接/绝对路径忽略或拒绝、本地/外部同名冲突与 `--force` 备份替换、原子 rename）；`lock.json` 记录每文件 SHA256 与排序 `(path, sha256)` tree hash、扫描器版本、flock/独占句柄串行化与原子 `0600` 写，`verify` 报告 missing/extra/modified 并以退出码 1 表示漂移；默认 HTTP client 拨号时拒绝 loopback/私网/link-local/multicast（覆盖重定向/DNS rebinding），重定向 ≤5 且仅 http(s)，lock/审计来源去除 userinfo/query/fragment；新增 `internal/skill/bundle.go` 与 Manager `BundleDir`/bundle 优先 `Command`/`ListAll`：`skill-bundles/*.yaml` 多技能别名、缺失技能跳过、展开为 user 消息且 system prompt 字节不变；新增 `shelton skills list/install/lock/verify/bundle ...` CLI、`internal/app/skills.go` 组装、`skills/official/skill-authoring` starter 与 embed；新增 `docs/m3-skills-hub.md`；测试覆盖恶意技能拦截、SSRF、GitHub 引用复制、确定性 hash、lock 漂移、CLI 全流程与 bundle 缓存稳定；`make check`、未缓存 race、五平台交叉编译通过；偏差：URL 仅单 `SKILL.md`、GitHub 仅 codeload tar.gz、只复制显式引用、官方仅一个 starter、无自动更新/签名校验、bundle 不进 L0/工具集；下一步 M3-07 |
| 2026-12-02 | M3 | M3-07 Memory/Skill Curator | done | 新增 `internal/curator`：`<home>/curator/` 文件状态（usage/suggestions/audit/state.lock，`0700`/`0600`、原子写、flock/独占句柄/O_EXCL 跨进程锁），不新增 SQLite 表；`skill.Manager` 可选 `UsageSink` 在锁外记录 View/Command/bundle 的成功、失败与估算 token，`Recorder` 内存累加并在 review、serve 关闭、chat 退出时 flush；确定性审查覆盖记忆 ≥85% 容量、30 天未使用本地非只读技能、`Loads>=4 && Failures*2>=Loads` 高失败技能，pending 去重、每 key 3 条、总量 200；可选 `auxiliary.curator` 模型审查最近 40 条消息（单条 2000/总计 30k rune），严格 JSON、最多 8 条、仅记忆类，候选经 `security.ScanMemory` 且 remove/replace 必须精确匹配现有条目，失败非致命；建议 `pending → applied/dismissed`、`applied → rolled_back`，apply 保存完整 entries 快照并在状态写失败时恢复记忆，rollback 经 `memory.Manager.Restore`（含空文件快照）；`memory.auto_curate` 仅自动应用 ≤500 rune 的 `memory_add`，从不 replace/remove，仍写快照与 `auto=true` 审计；`audit.jsonl` 覆盖建议生命周期与 review 事件；`shelton curator status/suggestions/review/apply/dismiss/rollback/audit`（`--json`/`--all`/`--session`/`--limit`，退出码 0/1/2，不取 profile 锁，transcript 只读 WAL 懒打开）；`serve` 成功 turn 后 2 分钟防抖空闲审查，`chat` 只记录用量；新增 `docs/m3-curator.md` 与 config 示例注释；测试覆盖 store、分析、apply/rollback（含空快照回归）、模型过滤、auto_curate、审计、CLI、skill sink 锁边界；`make check`、未缓存 race、五平台交叉编译通过；偏差：模型审查限最近 40 条且需 session、子 Agent/cron 不写父用量、技能建议不改 `SKILL.md`、审计不轮转；下一步 M3-08 |
| 2026-12-02 | M3 | M3-08 Checkpoint / Rollback | done | 新增 `internal/checkpoint`：每 workspace 一个 `<home>/checkpoints/<sha256-8>/`（`repo.git`/`state.json`/`audit.jsonl`/`state.lock`，`0700`/`0600`），bare shadow git root commit + refs，显式 git-dir/work-tree、隔离全局配置/hooks/attributes 且子进程只继承白名单环境；扫描普通文件与符号链接，`hash-object --no-filters` → 临时 index → `write-tree` → `commit-tree`；`Begin` 写前快照，文件工具用调用方路径、terminal 重扫后 `diff-tree -z --no-renames` 发现 shell 改动，`Abort` 空路径；内置排除 `.env*`、密钥/证书/凭据、VCS/`.ssh`/`.gnupg`、依赖/构建/缓存目录，超大文件跳过且不进入回滚目标；配额按数量与 `count-objects` 大小剪枝最旧已关闭记录并 `gc --prune=now`，先写 state 再删 ref，被裁剪 session 的会话级回滚 fail-closed；`state.lock` 串行跨进程 git 写/prune/gc/审计；回滚逐路径恢复或删除新建文件，containment/符号链接检查、拒绝目录替换、原子写、保留权限、单 blob 64 MiB、单次 5000 路径，开放式记录需显式 `--path`，会话级取最早快照汇总已完成路径并标记 `Incomplete`；`write_file`/`patch`/前台 `terminal` 审批后执行前自动 checkpoint，失败 fail-closed，后台 terminal 不覆盖；`shelton checkpoint list|rollback|rollback-session|audit`（`--json`/`--path`/`--session`/`--limit`/`--workspace`，退出码 0/1/2，不取 profile 锁）；`app` 在 chat/serve、cron workdir、subagent workspace 装配；新增 `docs/m3-checkpoint.md`、config 示例与 CLI 帮助；测试覆盖恢复/新建删除/符号链接/排除/5 MiB 回滚/配额/会话/逃逸与目录拒绝/开放式/审计尾部/并发串行/workspace key、文件与 terminal 集成、配置校验、CLI；`make check`、未缓存 race、五平台交叉编译通过；偏差：后台 terminal/MCP/脚本/手工修改不覆盖、空目录与权限位/mtime/xattr 不记录、配额可能删除旧 session 记录、压缩段需分别回滚、SSH 后端不可用；下一步 M3-09 |
| 2026-12-02 | M3 | M3-09 M3 集成与门禁 | done | 新增 `cmd/shelton/m3_demo_test.go`：`TestM3GateDemo` 构建真实二进制，以回环 TCP `serve` + fake docker CLI 覆盖 M3 门禁——加固容器启动（只读根、cap-drop、no-new-privileges、pids/网络限制、bind mount、宿主 UID）与 `docker exec` 内不可信 terminal 任务；主 provider 429、备份 provider 服务 3 次调用且 usage `by_model` 仅实际模型；1000 输入/800 缓存读/100 输出 ×3 → cache read 2400、成本 `$0.007020`（无缓存 `$0.013500`，-48%）；`/dashboard/` 公开、`/local/dashboard/` bearer 认证与 config 无密钥；官方技能安装的 lock SHA256/scan/verify 与 started/completed 审计，回环导入 dial 前拒绝（0 请求、退出 1、`install.rejected`）；全局审计含 session/turn/tool.call 且无密钥；checkpoint 回滚删除 `untrusted.txt`；SIGINT 退出 0；`TestM3CompactionTokenEstimate` 记录 20040→7887 token（-60.6%）。新增 `scripts/m3-gate.sh`、`make m3-gate`、`docs/m3-gate-report.md`；`go test -race -run '^TestM3' ./cmd/shelton`、`make check`、未缓存 race、五平台交叉编译通过；偏差：本机无 Docker daemon，真实容器集成测试 skip，发布前须在带 Docker 的主机复跑脚本；缓存/fallback/压缩为脚本化 provider 与确定性估算；下一步 M4-02 |
| 2026-12-02 | M4 | M4-01 跨平台构建与打包 | done | 新增 `scripts/release.sh`：`CGO_ENABLED=0` 交叉编译 linux/darwin amd64+arm64 与 windows/amd64，`-trimpath -buildvcs=false` + `-ldflags` 注入 version/commit/date；Unix 确定性 tar.gz（`gzip -n`/固定 mtime/0755）、Windows zip（zip 或 python3 回退）、`SHA256SUMS` 自检、可选 GPG `SHA256SUMS.asc`、可选 Docker 构建；同一 commit/日期重复构建五归档校验和完全一致。新增 `TestReleaseSmoke`（按发布参数构建当前平台二进制，校验 version 输出并完成回环 fake provider 最小对话与 SQLite 落盘）与 `make release/release-sign/release-smoke/docker`；`main.go` 嵌入 `time/tzdata` 以支持 Windows/distroless 的 IANA cron 时区；新增 Dockerfile（golang:1.25-bookworm → distroless/static nonroot，`/data` 卷）与 `.dockerignore`。CI 新增 `package`（五归档 + checksum）与 `smoke`（Ubuntu/macOS 必过、Windows best-effort）；新增 `release.yml`（`v*` tag → `make check` → GitHub Release 上传 + GHCR 推送）。新增 `docs/release.md`、`docs/windows.md`，README 增加发布章节。验证：Linux 本机 release 归档解包运行与最小对话通过、GPG 临时密钥签名验证通过、五平台 ELF/Mach-O/PE32+ 构建与 Windows/darwin 测试二进制交叉编译通过；`make check`、未缓存 race 通过。偏差/发布门禁：本机无 Wine/qemu/macOS/Windows/WSL 与 Docker daemon，非 Linux 运行时验收依赖 GitHub macOS/Windows runner（Windows best-effort）或人工 WSL；Docker 镜像未在本机构建/运行；下一步 M4-02 |
| 2026-12-02 | M4 | M4-02 安装与常驻部署 | done | `install.sh` 支持 release 下载安装（`--version`/`latest`/`--base-url`/`--archive`），只接受 HTTPS 或 `file://`，按 `SHA256SUMS`/`--sha256` 校验，归档成员仅允许 `shelton`、`config.example.yaml`、`.env.example` 并拒绝符号链接/路径穿越；创建 0700 profile、0600 配置，保留已有配置，安装后运行 `version`、`config check`、首次 `doctor`。`scripts/release.sh` 将两个模板加入五平台归档，release workflow 上传 `install.sh`。新增 `internal/store/sqlite/backup.go`、`internal/app/backup.go` 与 `shelton backup|restore`：`VACUUM INTO` 快照 + manifest，归档含 state.db/config/SOUL/memories/skills/skill-bundles，排除 `.env`、checkpoint、artifacts、logs、gateway、run、curator 与 SQLite sidecar；恢复先校验路径/manifest/schema/SQLite，再移走现有托管数据到 `backups/pre-restore-<UTC>`，要求 `--yes`，备份/恢复持有 profile 锁。新增 systemd 用户 unit、launchd plist、Docker Compose 示例与 `docs/deploy.md`；新增 `scripts/deploy-smoke.sh`/`make deploy-smoke`，用 `file://` release 安装、拒绝篡改归档、校验权限与 doctor、以 `systemd-run --user` 启动 serve 后 SIGKILL 并确认新 PID 重启、备份恢复；Linux/amd64 输出 `deploy-smoke: PASS`。验证：`make check`、未缓存 race、五平台交叉编译、五归档 `sha256sum -c`、归档解包运行与 GPG 签名通过。偏差/发布门禁：本机无 Docker daemon、macOS、Windows 与干净 VM，真实 systemd reboot、launchd、Compose、干净 VM 安装与 Windows 原生服务需发布前人工验收；下一步 M4-03 |
| 2026-12-02 | M4 | M4-03 用户与开发者文档 | done | 新增 `docs/getting-started.md`、`configuration.md`、`providers.md`、`tools.md`、`memory.md`、`skills.md`、`automation.md`、`gateways.md`、`security.md`、`troubleshooting.md`、`faq.md`、`migration.md`、`development.md`、`testing.md`、`limitations.md` 与 `docs/README.md` 索引；重写 `README.md`（状态、5 分钟快速开始、安装、命令表、配置要点、文档导航、安全默认值、开发/测试、限制）与 `ARCH.md`（当前架构速览，更新到 M4-02）；明确标注 webhook loopback 未强制、预算不硬停止、Dashboard 写边界、checkpoint/SSH 限制和发布前门禁；Markdown 相对链接与代码围栏检查通过；验证 `make check`；下一步 M4-04 |
| 2026-12-02 | M4 | M4-04 性能、稳定性与崩溃恢复演练 | done | 新增 `internal/store/sqlite/m4_bench_test.go`：100 会话 × 10 消息 fixture 的 ASCII FTS/trigram/短 CJK LIKE 搜索 benchmark、200 次 append 延迟、用 `PRAGMA max_page_count` 触发真实 `SQLITE_FULL` 并验证类型化错误/恢复/`quick_check`、损坏 DB `Open` fail-closed 且不改写文件；新增 `internal/ctxmgr/m4_bench_test.go`（200 条消息估算与压缩规划）；新增 `cmd/shelton/m4_gate_test.go`（`SHELTON_M4_GATE=1` opt-in，Windows skip）：真实二进制冷启动到 `/healthz`、`/proc` RSS、100 会话、8 个并行 `sleep 1` terminal 调用、provider 503 全挂与恢复、webhook 回调断网与恢复、DB 损坏后 `doctor`/`serve` fail-closed + `restore --yes` + `chat -q` 恢复；新增 `scripts/m4-gate.sh`、`make m4-gate`，串联 M4 测试、既有 kill -9 测试、存储故障测试、benchmark 与 60s soak。实测（4 vCPU Linux）：冷启动 42ms（目标 <300ms）、空闲 RSS 21.4 MiB（目标 <80MB）、100 空闲会话 30.4 MiB/317 goroutines、100 turns/1.32s、8 并行工具 1.02s（串行约 8s）、SQLite append P50 0.41ms/P95 0.86ms、搜索 ASCII 5.23ms/trigram 5.71ms/LIKE 0.29ms、`EstimateMessages` 157µs、`PlanCompaction` 27µs、60s soak 120 turns/0 失败/WAL 0；所有故障演练通过，未修改生产代码。新增 `docs/m4-perf-report.md` 并更新 `docs/README.md`/`README.md`/`docs/testing.md`/`docs/limitations.md`。偏差：session actor 无 LRU/空闲淘汰（100 key 约 +9 MiB，1000 key 会超 80MB 目标）；磁盘满为 SQLite 模拟而非真实 ENOSPC；Telegram 网络故障与 72h soak 仍为发布门禁。验证：`make m4-gate` PASS、`make check`、Markdown 链接/围栏检查；下一步 M4-05 |
| 2026-12-02 | M4 | M4-05 v1.0 发布清单 | done | 新增 `CHANGELOG.md`（1.0.0：Agent/Provider/执行环境/gateway/运维/Dashboard/数据保护/文档，Security 与 Known limitations）、`SECURITY.md`（支持 1.0.x、GitHub 私密漏洞报告、范围与非范围、安全默认值）、`docs/release-notes-v1.0.0.md`（亮点、安装、升级、兼容性、验证记录、已知限制、许可证）与 `docs/v1-release-checklist.md`（版本与材料、P0/P1、本机验证表、发布日 tag/push/平台门禁、回滚）；README 状态更新为 M0–M4-05、安装章节增加升级流程、文档导航加入 CHANGELOG/SECURITY/发布说明/清单、许可证章节改为“经确认不添加”；同步 ARCH、docs/README、release、testing、deploy、limitations、development 与 CLAUDE。LICENSE：用户 2026-12-02 确认不添加（保留所有权利），发布归档不含 LICENSE。新增 `scripts/upgrade-smoke.sh`/`make upgrade-smoke`：release.sh 构建合成上一版本并安装到空 profile，写入 config/.env/记忆标记后通过 `install.sh --version` 升级到 v1.0.0，逐字节校验三个文件未变、权限仍 0600、`doctor` 通过，再做升级后备份/恢复并确认记忆与配置标记保留。验证：`make check`；`make release VERSION=v1.0.0`（五平台归档 + `SHA256SUMS`，`sha256sum -c` 全 OK，版本输出 v1.0.0）；`make release-smoke` PASS；`DEPLOY_SMOKE_VERSION=v1.0.0 make deploy-smoke` PASS（干净 profile 安装、错误 checksum 拒绝、systemd SIGKILL 后新 PID 重启、备份恢复）；`UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke` PASS（linux/amd64，v0.9.0-upgrade-smoke → v1.0.0）；P0：0 个已知未关闭问题；P1 已记录在 `docs/limitations.md`；Go 代码无 TODO/FIXME。偏差/发布日门禁：未创建 tag、未 push、未发布 GitHub Release/GHCR；macOS/Windows/WSL、真实 Docker/SSH/Telegram、干净 VM、真实 systemd reboot、72h soak 与离机加密备份按 `docs/v1-release-checklist.md` 第 4 节由维护者执行；下一步 M5 规划 |
| 2026-12-02 | M5 | M5-00 设计冻结与任务切分 | done | v1.0.0 tag 已推送，GitHub Release/GHCR 已发布，PR #4 已合并到 `main`。用户确认全量 M5-00..M5-12、迁移 0005 五表（`gateway_principals`/`gateway_bindings`/`gateway_inbox`/`gateway_outbox`/`gateway_events`）、开发期 `gateway.control_plane.enabled=false` / v1.1.0 默认 `true`。`design.md` 新增 §26.18：Envelope ID/上限/枚举、Principal/Binding 默认、Channel 能力与错误分类、Inbox/Outbox 租约/重试/保留期、14 个错误码、5 表结构与索引、§26.16 七项决策、旧路径与回滚边界；同步 §26 状态/§26.12/§26.16。新增 `internal/gateway/testdata/m5/contract.json` 与 `internal/gateway/m5_contract_test.go`（3 合法 + 2 非法 Envelope、inbox 18 条/outbox 11 条状态转移、错误码清单），`go test ./internal/gateway` 通过；`make check` 通过；修复 `TestServeAttachConversationOverUnixSocket` 时序 flake（流式回复早于 turn 完成时 `/status` 读到 running；先用 Local API 轮询 idle）；无运行时行为变化；下一步 M5-01 |
| 2026-12-02 | M5 | M5-01 Gateway Core 契约与骨架 | done | 新增 `internal/gateway/errors.go`（14 个 §26.18.5 错误码与 HTTP 映射，错误文本不含 cause）、`validation.go`（Envelope/Inbound 大小、ID 前缀、UTC、metadata 敏感键/深度/节点、raw_ref 逃逸）、`envelope.go`（严格 `DisallowUnknownFields` 解码、Envelope/Inbound 校验、`NewInboundEnvelope` 仅接受已验证 Principal/Binding、isolated 归属检查、thread 父回退、幂等键派生）、`controlplane.go`（Principal/Claims/AuthKind、Binding/Admission/Route/EnvelopeRouter/OutboundDelivery）与 `channel.go`（Inbound 证据、`InboundEventSink`、EventSource/InternalOrigin/Channel、Health、5 类 ChannelError）；`gateway.control_plane.enabled` 加入 config/样例/文档，开发期默认 `false`；`m5_contract_test.go` 改用真实 Envelope 解码/校验，新增 `controlplane_test.go` 覆盖 fake channel 入站→准入→路由→出站闭环、未知字段、敏感 metadata、绑定/声明不一致、错误分类与健康状态；`make check`（fmt/vet/test/test-race/build）通过；未接入 `app`，Telegram/Webhook/Local API 旧路径行为不变；下一步 M5-02 |
| 2026-12-02 | M5 | M5-02 Telegram 与 Webhook 包装为 Channel | done | 新增 `internal/gateway/channel_adapter.go`：`NewInboundFromEvent` 保留 origin/account/peer/thread/platform message id、reply、附件 `Ref`、claims 与 `AuthKind`，chat_type 以 `content.metadata` 携带，幂等键为 `DeriveIdempotencyKey(origin)`（redelivery 稳定）；`PlatformChannel` 实现 `Channel` 生命周期/Health/`Send`，能力降级 Markdown、媒体与超限文本/附件返回结构化 `ChannelErrorUnsupported`，发送错误归类 Retryable/RateLimited/Permanent/Unsupported/Unknown。`gateway.InboundResultSink` 可选扩展让 webhook 在 sink 失败时 HTTP 500 并释放 dedupe 供重试；Telegram offset 即 ack，仅记录失败并降级健康。Telegram/Webhook `Capabilities()` 补齐 `Approval`/`Commands`（文本承载，由 gateway 解析），其余能力不变；pairing/Authorizer/HMAC/附件下载/敏感文件阻断未改，adapter 不调用 Runtime 或不解析业务命令。新增 `channel_adapter_test.go`（映射、非法证据、生命周期、健康、出站映射、结构化失败、错误归类、与旧 Router 的 user+assistant+审计行为对照）与两个平台 `channel_test.go`（签名 webhook 入站/失败重试/出站签名/媒体拒绝、Telegram fake server 入站与出站）；`make check`、`go test -race ./internal/gateway/...` 通过；未接入 `app`，旧路径行为不变，`gateway.control_plane.enabled=false` 可回退；下一步 M5-03 |
| 2026-12-02 | M5 | M5-03 Principal 与 Binding 持久化 | done | 新增迁移 `0005_gateway_control_plane.sql`：按 §26.18.6 仅增 `gateway_principals`（UNIQUE channel+external_id）、`gateway_bindings`（UNIQUE route，索引 session_key/principal_id）、`gateway_inbox`、`gateway_outbox`、`gateway_events` 及索引，时间戳 Unix 秒、JSON TEXT、无 canonical 外键；`session_bindings` 与 pairing JSON 未改。新增 `internal/model/gateway.go`（principal/binding/event 持久化记录与校验，含 ID/枚举/scope/UTC）；`internal/store/sqlite/gateway.go` 提供 `UpsertGatewayPrincipal`（identity 规范 ID、revoked/blocked/pending 不可重新激活、kind 不可变）、`UpsertGatewayBinding`（route 唯一、跨 principal 需 allowReassign、revoked 不可普通复活）、按 route/identity/principal 查询、状态变更与 `GatewayEvents`；创建/更新/重分配/状态变更在同一事务写入 `gateway_events`（summary 含 previous_principal_id）。新增 `internal/gateway/resolver.go`：`StorePrincipalResolver` 按 `AuthKind` 映射 local_owner/trusted_local、external_user paired/allowlisted、service/service、system/service，local 身份固定 `local_owner`、HMAC/service 使用已验证 claims，拒绝 channel 不匹配、伪造 AuthKind、revoked/pending 与 kind 冲突；`StoreBindingResolver` 按精确 route → 可选父 thread 回退（仅同 principal/active）→ 显式 `UnifiedSessionKey`/已有 active unified → 新建 isolated 或 `GATEWAY_UNAUTHORIZED` 解析，`AllowCrossPrincipal` 才允许重分配；`RouteSessionKey` 复用 `session.BuildKey` 构造 `gw:<channel>:<chat_type>:<peer>[:<thread>]`。测试：v4→v5 升级保留 canonical binding/conversation/messages、迁移前 v4 备份与 0600、重复打开不重建；principal 幂等/kind 冲突/revoked/pending、binding 创建/更新/跨 principal/revoked/unified、审计事件与 previous principal、伪造身份/重放、本地自报身份被忽略、跨 principal 拒绝/显式授权、thread 回退、unified 仅本地、缺失策略/非法 key；`make check`（含 test-race）通过；未接入 `app`，`gateway.control_plane.enabled` 仍默认 `false`，旧路径不变。偏差：`gateway_events.event_id` 暂为空（M5-04 接入 envelope 后填充），principal/binding 解析器尚未在 `app` 装配；下一步 M5-04 |
| 2026-12-02 | M5 | M5-04 持久 Inbox | done | 新增 `internal/model/gateway.go` inbox 枚举与状态机（`received→admitted→queued→dispatched→running→completed`，终态 rejected/expired/failed/cancelled，异常 unknown；`GatewayInboxTransitionAllowed`/`GatewayInboxTerminal`/`ValidGatewayInboxStatus`）、`GatewayInbox`/`GatewayInboxTransition`/`GatewayInboxRecovery` 记录与字段校验（gwi_/gwe_ ID、幂等键 1..256、direction/kind/channel、envelope ≤256KiB 合法 JSON、UTC 时间、租约 owner、错误字段）；`internal/model/errors.go` 新增 `queue_full`/`invalid_transition`/`lease_lost`，`internal/gateway/resolver.go` 映射为 `GATEWAY_QUEUE_FULL`/`GATEWAY_INVALID_TRANSITION`/`GATEWAY_LEASE_LOST`。新增 `internal/store/sqlite/gateway_inbox.go`：幂等唯一键（重复返回 canonical 行且 dedupe 先于容量）、非终态容量上限（默认 10,000，超出 `queue_full`）、按 `priority DESC, received_at ASC, id ASC` 原子 claim（attempts+1、租约）、owner 校验续租（过期 owner 返回 `lease_lost`）、`RecoverGatewayInbox`（dispatched/running→unknown `recovery_unknown`；admitted/queued 超 24h→expired `queue_timeout`；received 保留给 admission）、`ExpireGatewayInboxLeases`（过期租约→unknown `lease_expired`），所有状态变更同事务写 `gateway_events` 并填充 envelope `event_id`。新增 `internal/gateway/inbox.go`：`InboxStore` 消费者接口、`InboxManager`（enqueue/claim/renew/transition/recover/expire/depth，拒绝 outbound，默认 60s/20s/24h/10,000）、`InboxPriorityForKind`（approval 100/command 80/message 50/bulk 10）、`InboxWorker`（claim→running、20s 续租、handler 取消、失败→failed `handler_error`、worker 停止→unknown `worker_stopped`、错误摘要 UTF-8/控制字符净化）。测试：`internal/store/sqlite/gateway_inbox_test.go` 覆盖生命周期/幂等/容量/非法转移/租约归属/启动恢复/并发 claim/校验表；`TestGatewayInboxCrashDurability` 以重新执行的测试二进制写入 received/admitted/dispatched/running 后 SIGKILL，重开 DB 后行不丢且恢复计数/状态符合预期；`internal/gateway/inbox_test.go` 覆盖 enqueue/replay/outbound 拒绝/优先级、worker 只执行一次、handler 失败、租约丢失取消 handler、停止记 unknown、文本净化。验证：`make check`、`go test -race ./internal/store/sqlite/ ./internal/gateway/ -run 'TestGatewayInbox|TestInbox|TestSanitizeInboxText'` 通过。偏差：终态保留期 GC（7d/unknown 30d）未实现，留待维护任务；未接入 `app`，`gateway.control_plane.enabled` 仍默认 `false`，Actor mailbox 尚未投影到 inbox（M5-06 起接入）；下一步 M5-05 |
| 2026-12-02 | M5 | M5-05 统一 Command Service | done | 新增 `internal/gateway/command_service.go`：`CommandService.Execute` 以已校验 Envelope + verified Principal/Binding 为输入，交叉校验身份/目标/通道/方向（outbound、暂停 binding、伪造 principal、跨 session 目标拒绝），复用 `command.Default()`；单次结果是 `message`/`skill`/`handled`/`rejected` 之一，命令行不会重复落入模型；未知斜杠先 `SkillExpander`，找不到返回 `unknown_command`，歧义/非法参数/非法 envelope/运行中/不可用/越权/未找到均有稳定 rejection 与 gateway 错误码；优先级 approval/deny/stop=100、status/help=90（新增 `InboxPriorityStatus`）、其他命令=80、消息/技能=50；idle-only 经 `CommandStateReader` 检查 running/queued，reader 缺失 fail-closed；`/help` 由注册表生成。审批新增 consumer 侧 `ApprovalGate`（`PendingApprovals` 按 session；`ResolveApproval(sessionKey, principalID, approvalID, decision)` 携带已校验绑定）与 `ApprovalPresenter`/`DefaultApprovalPresenter`（仅格式化，不决策）；服务只接受同时匹配当前 session+principal 的 approval id，外部 id 返回 `unauthorized` 且 Broker 零调用，`/approve`/`/deny` 文法与旧 Router 一致。测试 `command_service_test.go` 覆盖 local vs Telegram 逐字段对照、技能展开、idle-only、跨 session/principal 审批、Presenter、身份/binding 不一致、kind=command 必含斜杠、单动作、internal origin、handler 错误与优先级；`make check`（含 test-race）通过。偏差：未接入 `app`，副作用仍由 handler 执行，`/new` 中断通过结果 `Policy` 交给调用方；下一步 M5-06 |
| 2026-12-03 | M5 | M5-12 集成、迁移与 v1.1 门禁 | done | 新增 `internal/app/gateway_channels.go`（共享 external channel spec：Telegram/Webhook 校验、adapter、Authorizer、附件 inbox/fetcher、workspace/artifacts `MediaMount`）与 `internal/app/gateway_control_plane.go`（外部渠道组合根：principal/binding resolver、启动前 inbox recovery、`PlatformChannel`、单 `InboxWorker`、Runtime 事件订阅/去重、最终回复与审批写 outbox、`ChannelHealth`）；`serve.go` 按 recovery → local plane → external channels → outbox → cron internal origin 装配，开关关闭时 legacy 路径不变；`local_control_plane.go` 用 context 传递本调用 principal，审批门禁被 local/external 共用也不串身份；新增审批 `gateway.approval.requested/resolved` 投影（不含命令正文）。`internal/gateway` 新增 `SendPlain`、`MediaMounts`、共享 `PrepareInboundAttachments`、`PrincipalFromRecord`/`BindingFromRecord`；`Store.GatewayBinding`/`RecordGatewayEvent` 支撑执行时重读权限与审批事件。`gateway.control_plane.enabled` 默认改 `true`，配置样例/文档注明 `false` 回滚保留队列行。`m5_12_test.go` 覆盖 Telegram fake、Webhook HMAC、审批投影、健康聚合、回滚/备份、未授权零状态、重复 stop；`make check`、`go test -race ./...`、15s soak（60 turns/0 失败/WAL 0）、kill -9 持久性、安全语料与 Markdown 检查通过。文档新增 v1.1 发布说明/检查清单并更新 gateways §1.1/configuration/automation/limitations/CHANGELOG/README。边界（2026-12-03 用户确认）：CLI/attach/Local API 保留 v1.0 同步请求/响应，产生 Envelope 并走 CommandService，但不写 `gateway_inbox`/`gateway_outbox`；design.md §26.18.9 已记录理由与影响，§26.15 第 2 条据此限定为外部渠道与 internal origin。剩余仅为发布日人工门禁。 |
| 2026-12-03 | — | v1.1.0 发布 | done | 首次 tag `v1.1.0` 指向 `a00b20a`，release workflow run 46996392837 因 UTC 时区依赖测试失败；修复为显式非 UTC 时区（`956f6ef`）并重建 tag。最终 tag `v1.1.0` → `956f6ef`；run 46997791785 verify/publish/Docker 全部成功；GitHub Release 含五平台归档、`SHA256SUMS` 与 `install.sh`，下载后 5/5 校验通过，Linux 二进制报告 v1.1.0/956f6ef；`DEPLOY_SMOKE_VERSION=v1.1.0 make deploy-smoke` PASS；`UPGRADE_SMOKE_OLD_VERSION=v1.0.0 UPGRADE_SMOKE_NEW_VERSION=v1.1.0 make upgrade-smoke` PASS，另以真实 v1.0.0 归档手工升级验证 config/.env/MEMORY.md/USER.md 逐字节不变、cron 保留、schema 4→5、doctor 通过；仍未执行：真实 Telegram/Webhook、Docker/SSH、macOS/Windows/WSL、干净 VM、真实 systemd reboot、72h soak、离机加密备份。 |
| 2026-12-03 | M6 | M6-00 v1.2 设计冻结与任务切分 | done | 用户确认 v1.2 范围：ACP v1 瘦客户端、Web chat shell、本地 gateway 事件游标、session actor LRU、Windows 配置 smoke 修复、v1.2 门禁。`design.md` 新增 §27：ACP 只附着已有 `serve`（不打开 SQLite/profile 锁、不内嵌第二 runtime），仅文本 prompt、拒绝非空 `mcpServers` 与 client `fs/*`/`terminal/*`，`sessionId=acp_<hex>` ↔ `acp:local:<hex>`，workspace 必须等于 `/local/health.workspace`，`loadSession=false`，审批 `allow_always` 映射为 `session`；Web chat 走 Local API、默认 `web:local:default`、token 仅 `sessionStorage`、无 `innerHTML`、控制面关闭时可降级；`GET /local/gateway/events` 复用 `gateway.EventCursor` 只读 `gateway_events`，投影不含 principal/queue id/payload，不做 local ack/replay；LRU 默认 128/45m，仅驱逐 idle、无排队、无订阅、无审批、无未完成子 Agent 的 actor，软上限并从 SQLite 重开；schema 保持 v5（零迁移）；Windows `config.example.yaml` 改单引号 YAML。同步 §26.18.7 第 5 条、§26.18.8 旧路径删除评审、§26.18.9 的 v1.2 表述。`PLAN.md` 新增 M6-00..M6-06、里程碑、依赖与 v1.2 发布门禁；无代码/运行时/schema 变化。下一步 M6-01。 |
| 2026-12-03 | M6 | M6-02 ACP v1 瘦客户端 | done | 新增 `internal/acp` 按行 JSON-RPC 2.0 stdio 桥：`initialize` 仅接受 v1 且 loadSession/图片/音频/嵌入上下文/MCP 全 false；`session/new` 要求绝对 cwd 经符号链接解析后等于 `/local/health.workspace`，拒绝非空 `mcpServers`，生成 `acp_<32 hex>` 与 `acp:local:<32 hex>` 并返回 `_meta`；`session/prompt` 仅 text 块且 ≤64 KiB、idle-only、每 session 单 in-flight prompt，先订阅 SSE 再走 `/commands`，message/skill 由命令端点提交且 ACP 不再调 `/messages`；映射 agent_message_chunk/agent_thought_chunk/tool_call/tool_call_update、`turn.finished`→end_turn/cancelled/max_turn_requests/`-32603`；审批桥仅 allow_once/allow_always/reject_once → once/session/deny，`approval.resolved`、EOF、客户端取消与错误回复一律 deny 并忽略已解决 404/409；`session/cancel` best-effort `/stop`。`/local/health` 新增 `workspace` 加法字段，`cmd/shelton acp` 增加连接覆盖参数且不打开 SQLite/不取 profile 锁/不自动启动 serve。fake Local API 契约/安全测试与真实 `serve`+`acp` stdio e2e 通过；`go test -race ./internal/acp/ ./cmd/shelton/` 与 `make check` 通过；design §27.3.1/§27.3.4 更新并新增 `docs/acp.md`；限制：无 loadSession/ACP MCP/client fs/terminal，仅文本。下一步 M6-03。 |
| 2026-12-03 | M6 | M6-03 Web chat shell | done | Dashboard 嵌入资源新增 Chat 面板，只经 Local API 工作：token 仅 `sessionStorage`（表单提交，不落 cookie/localStorage/URL），`/local/health` 探测 control_plane/workspace，默认 key `web:local:default` 并按至少两段 `[A-Za-z0-9._-]+` 校验切换；加载 `/local/sessions/{key}` 与 `/messages?limit=100`，`fetch` + Authorization 读 `/local/events?session=` SSE，generation 防过期事件，1s→5s 重连并在重连/`turn.finished` 后重拉历史，`context.compressed` 跟随子段。控制面开启时发送走 `/commands`，`message`/`skill` 由命令端点提交、前端不再 POST `/messages`（单 turn），`handled`/`rejected` 只展示文本，审批 once/session/deny；关闭时纯文本降级 `/messages`、斜杠命令客户端拒绝并提示。渲染流式文本、thinking、工具活动、审批卡片、压缩提示、错误、Stop/New session，全部 `textContent`/`pre`，无 `innerHTML`/第三方脚本/`EventSource`。测试：dashboard 静态安全扫描、localapi feature/降级单次提交、opt-in 浏览器回环验收 `TestWebChatBrowserSmoke`（真实二进制 serve + fake OpenAI SSE provider + headless Chrome DevTools pipe；控制面：审批→工具→回复→New→Stop 取消，provider 3 请求/1 工具调用/canceled=1；降级：`/messages` 回复与 `/status` 拒绝；本机 PASS 4.29s）；`make check`、未缓存 `-race ./internal/dashboard ./internal/localapi ./cmd/shelton` 与 Markdown 链接/围栏检查通过。新增 `docs/web-chat.md` 并更新 README/docs 索引/CHANGELOG/limitations/ARCH/testing/CLAUDE。限制：纯文本、100 条历史、单 key、需回环 TCP、不写 gateway inbox/outbox、浏览器验收 opt-in 且仅 Chrome headless。下一步 M6-04。 |
| 2026-12-03 | M6 | M6-04 本地 gateway 事件游标 | done | `internal/localapi` 新增 consumer-side `GatewayEvent`/`GatewayEventPage`/`GatewayEventReader` 与 `GET /local/gateway/events`（bearer、`session` 必填并 `session.ValidateKey`、`cursor=evt_<seq>`、`limit` 1–1000 默认 100；无 reader → 结构化 404）。`internal/app/local_gateway_events.go` 适配 `gateway.EventCursor.Read`，仅投影 seq/event_id/type/channel/session_key/summary/created_at，并把 invalid-envelope 映射为 `invalid_input`；`serve.go` 仅在控制面开启时构造 cursor。`localapi.Client.GatewayEvents` 新增。测试覆盖分页/has_more、会话过滤、超前与裁剪 Reset、空投影、非法 cursor、认证、关闭 404、投影脱敏；真实 `serve`+curl 手工验证 200/401/400/404。文档更新 `docs/m2-observability.md` §6、`docs/testing.md` §3.10 与 README/CHANGELOG/limitations/ARCH/CLAUDE。`make check`、未缓存 `-race ./internal/gateway ./internal/localapi ./internal/app` 与 Markdown 检查通过。限制：仅观测投影、非聊天重放/ack，仅控制面开启时可用。下一步 M6-05。 |
| 2026-12-03 | M6 | M6-05 Windows 配置 smoke 修复 | done | `config.example.yaml` 的 `server.socket`、`security.protected_paths`、`logging.file`/`audit_file` 与 MCP `${HOME}` 注释示例改 YAML 单引号，文件头说明 Windows 反斜杠与 `\U` 转义；`cmd/shelton` 8 个 E2E/演示夹具同步。新增 `internal/config.TestExampleConfigLoadsWithWindowsStyleHome`：以 `C:\Users\runneradmin\AppData\Local\shelton` 为 home 加载真实样例，断言 socket/logging/protected_paths 插值保留反斜杠；在 Linux 上同样覆盖 `\U` 失败路径，作为回归守卫。CI smoke matrix 移除 `best_effort`/`continue-on-error`，Windows 冒烟恢复为必过项。文档更新 windows/release/configuration/security/README/design 附录/CHANGELOG/limitations/ARCH/testing/docs index 与 v1.1 记录注记。验证：config 测试、Linux `TestReleaseSmoke`、`make check`、Markdown 检查通过；限制：本机无法运行 Windows runner，实际通过需下一次 CI；Windows job 只覆盖构建/版本/最小对话。下一步 M6-06。 |
| 2026-12-03 | M6 | M6-06 v1.2 集成与门禁 | done | 新增 `cmd/shelton/m6_demo_test.go`：`TestM6GateDemo` 以真实二进制 `serve`（Unix socket、控制面开启、LRU 2）与脚本化 SSE provider 覆盖 Web chat `/commands`+SSE 单次提交、gateway 事件游标原始投影键、ACP initialize/workspace/mcpServers/非文本拒绝、多轮历史、LRU 驱逐与重开、`terminal` 工具 `allow_once` 审批、`session/cancel` 真实中断、SIGTERM 退出 0、stderr 无 prompt/密钥与零迁移 `doctor`/`backup`/`restore`；`TestM6VersionInterop` 用本地 `v1.1.0` tag 归档构建旧二进制并验证 `doctor`/`session search` 互开；新增 `scripts/m6-gate.sh`/`make m6-gate`，无 tag 时互开子项显式 SKIPPED。门禁期修复两处测试夹具（ACP fake Local API SSE 改为每连接独立 fan-out；demo 在后续 prompt 前轮询 idle，遵循 §27.3.4），未改生产代码。验证：`make check`、未缓存 `go test -race -count=1 ./...`（41 个有测试的包全部 ok）、`make m6-gate`（demo 1.27s/互开 1.06s）、15s soak（60 turns/0 失败/usage 60/WAL 0/DB 376 KiB）、M5 七类安全语料、v1.2 ACP/Web/游标/LRU/回滚测试与 Markdown 58 文件 0 错误；无 P0。文档新增 `docs/release-notes-v1.2.0.md`、`docs/v1.2-release-checklist.md`、`docs/m6-gate-report.md`，更新 CHANGELOG/README/ARCH/docs/acp/testing/limitations/README 索引与 CLAUDE。v1.2 为 release candidate；真实平台、tag/GitHub Release、systemd reboot、72h soak 与离机备份留发布日。 |
| 2026-12-03 | — | v1.2.0 发布 | done | tag `v1.2.0` → `de38e1e`；release workflow run 47124411486 的 verify/publish/Docker 全部成功，GitHub Release 含五平台归档、`SHA256SUMS` 与 `install.sh`；五平台资产 SHA256（GitHub API digest）与 `SHA256SUMS` 一致；`make release-smoke`、`DEPLOY_SMOKE_VERSION=v1.2.0 make deploy-smoke`（systemd SIGKILL 后新 PID 重启）与 `UPGRADE_SMOKE_NEW_VERSION=v1.2.0 make upgrade-smoke` PASS。发布后 CI run 47124411121 的 `Release smoke (windows-latest)` 失败：`store.open: invalid uri authority: C:`；v1.2.0 Windows 归档无法启动，其他平台不受影响。 |
| 2026-12-03 | — | v1.2.1 Windows 启动修复与发布 | done | 根因：`net/url` 将 `C:/...` 渲染为 `file:C:/...`，SQLite 将盘符解析为 URI authority。修复 `internal/store/sqlite/store.go` 新增 `fileURI`，盘符路径前置 `/`（`file:///C:/...`），读写 DSN 与 `OpenReadOnly` 共用；新增 `TestFileURIEscapesWindowsDrivePaths`/`TestDataSourceNameKeepsDrivePathOutOfAuthority`。发布 workflow 新增 `verify-windows`，`publish`/`docker` 依赖它。CI run 47129044774 全绿，Windows `TestReleaseSmoke` 58.42s、`reply-1`、state.db 315392 bytes。tag `v1.2.1` → `35ee2eb`；release workflow run 47130479558（verify、verify-windows、publish、Docker）全部成功，GitHub Release 5/5 归档摘要与 `SHA256SUMS` 一致；v1.2.0 Release 页面已加 Windows 升级提示。仍未执行：真实 Telegram/Webhook、Docker/SSH、macOS/Windows 手工/WSL、干净 VM、真实 systemd reboot、72h soak、离机加密备份与 v1.1 真实归档回滚。 |
| 2026-12-03 | M7 | M7-00 v1.3 可靠运营设计冻结与任务切分 | done | 用户确认 v1.3 范围与默认值：强制既有预算（token 按 turn、`max_cost_per_session_usd` 按 conversation 且压缩不重置、80% 警告、模型调用边界检查与 `budget_exceeded`）、conversation 级离线会话删除（`list/show` 只读、`delete` 需 `--yes`/支持 `--dry-run`）、手写 Prometheus 文本 `/local/metrics`（低基数、无新依赖）、gateway 限流/容量/健康阈值/保留期可配置且默认不变；P1 为 artifact/审计/cron 保留与 attach `/compact`/`/skills`/`/memory`；legacy 路径删除与 ACP `session/load` 仅评估。`design.md` 新增 §28（28.1 范围、28.2 预算、28.3 会话、28.4 指标、28.5 配置、28.6/28.7 P1、28.8 评估、28.9 验收、28.10 非目标、28.11 决策），同步 §24/§27.10 的 v1.3 指引；`PLAN.md` 新增 M7-00..M7-06、里程碑、依赖与 v1.3 门禁。零迁移，schema 保持 v5；无代码/运行时/schema 变化。下一步 M7-01。ACP `session/load` 原列评估项，2026-12-04 经确认提前实现，见 M7-07。 |
| 2026-12-04 | M7 | M7-07 ACP `session/load` 与有界历史重放 | done | 修复编辑器（Paseo）重启后 “does not support ACP session resume”：根因是 ACP session 只在进程内且未广告 `loadSession`。新增 `internal/acp/load.go`：`initialize` 广告 `loadSession: true`；`session/load` 要求 `sessionId` 匹配 `acp_<32 小写 hex>` 并映射 `acp:local:<hex>`，`cwd`/`mcpServers` 与 `session/new` 同校验，经只读 `GET /local/sessions/{key}/exists` 探测持久绑定（未知 id `-32602` 且不创建会话，旧 serve 404→`-32001`），用 `GET .../messages?limit=100&max_text_bytes=4096` 按序重放最近 100 条 user/assistant 展示消息（`user_message_chunk`/`agent_message_chunk`，每条 ≤4 KiB，工具/审批不重放）后返回 `{}`，注册 active runtime session 以继续 prompt，同进程重复 load 不二次重放，历史失败不注册。Local API 新增只读 exists 端点、`MessagesBounded` 与 `max_text_bytes`（先复制切片再截断，修复响应别名修改存储消息）；`Runtime.SessionExists` 只读 `Binding`。测试覆盖 initialize 能力、重放/续聊、未知不创建、非法 id、workspace/mcpServers/ssh、旧 runtime、不可达、重复 load、历史失败、截断、live session 与 app 只读探测；真实 `serve`+`acp` E2E 增加重启后 `session/load` 重放断言。`make check`（fmt/vet/test/全量 `-race`/build）、`make m6-gate` 与 Markdown 链接/围栏检查通过。`design.md` §27.3.1/§27.3.2/§27.3.3/§27.3.6/§27.3.7/§27.10/§27.11 与 §28.1/§28.8/§28.9/§28.10/§28.11 同步；docs/acp、limitations、README、CHANGELOG、CLAUDE 更新。零迁移；下一步 M7-01。 |
| 2026-12-05 | M7 | M7-08 per-session workspace | done | 借鉴 Hermes per-session cwd：新增 `agent.workspace_roots` 白名单（默认仅 `agent.workspace`，绝对路径校验；解析符号链接、要求已存在目录、允许根与子目录，Windows 大小写不敏感），`internal/app/workspace.go` 提供 policy/resolve/containment；`conversations.metadata["workspace"]` 零迁移保存 canonical 路径，`Runtime.OpenSession(key, workspace)` 创建/重开并在已绑定不同 workspace 时返回 conflict、保存值失效时 fail closed，`/new` 沿用 key 当前 workspace；Local API 新增 `POST /local/sessions/{key}/open` 与 `SessionStatus.workspace` 加法字段；`internal/app/workspace_stack.go` 按 canonical workspace 引用计数缓存独立执行环境/checkpoint/进程管理器/冻结工具集，默认栈共享、LRU 驱逐释放、并发构建去重，MCP 保持进程级共享；ACP `session/new` 经 open 端点绑定 editor cwd（旧 serve 404 且 cwd 等于 health workspace 才降级，否则 `-32001`），`session/load` 要求 cwd 等于保存 workspace（否则 `-32602`）；测试覆盖白名单/符号链接逃逸、双 session 不同目录执行 `pwd`、持久化与重启恢复、`/new` 保持目录、冲突/越界、栈共享与驱逐重建、ACP new/load 旧 runtime、Local API 路由与配置校验；`make check`（fmt/vet/test/全量 `-race`/build）通过；`design.md` 新增 §29 并同步 §27.2/§27.3.3/§27.3.6/§27.3.7/§27.8/§27.10/§27.11；零迁移，schema 仍 v5；限制：subagent/cron/standalone chat 仍用默认 workspace，不支持 session 内切换、每 session MCP 或 SSH workspace；下一步 M7-01。 |
| 2026-12-05 | M7 | M7-09 v1.2.2 补丁发布 | done | 发布范围 v1.2.1..v1.2.2：ACP per-session workspace（M7-08）、ACP `session/load` 与有界重放（M7-07）、provider 截断/累计工具调用参数修复（`3e9e046`）；更新 CHANGELOG、`docs/release-notes-v1.2.2.md`、`docs/v1.2.2-release-checklist.md`、README/ARCH/docs/acp/limitations/SECURITY/文档索引/PLAN/CLAUDE；零迁移，schema 仍 v5。本机门禁：`make check`（fmt/vet/test/全量 `-race`/build）、未缓存 `go test -race -count=1 ./...`、`make m6-gate`（demo 1.68s/v1.1 互开 1.46s）、15s soak（60 turns/0 失败/WAL 0）、Gateway 安全语料、ACP/localapi、Markdown 62 文件 0 错误、`make release VERSION=v1.2.2`（五平台归档 + `SHA256SUMS`，host smoke v1.2.2）与 `sha256sum -c` 5/5、`release-smoke`、`DEPLOY_SMOKE_VERSION=v1.2.2 make deploy-smoke`（systemd SIGKILL 重启与备份/恢复 PASS）、`UPGRADE_SMOKE_NEW_VERSION=v1.2.2 make upgrade-smoke`（v0.9.0-upgrade-smoke → v1.2.2 PASS）。发布日 tag/CI/Release/GHCR 结果见检查清单。 |
| 2026-12-05 | M7 | M7-09 v1.2.2 发布日 | done | 首次 tag `v1.2.2` → `3165b0f`，Release run `47494671707` 的 verify 在 `TestLocalCommandPlaneUsesSharedCommandService` 因 `/queue` 计数断言调度竞争失败（`queued (0 pending)`），verify-windows 通过、publish/docker 跳过。修复提交 `3253031` 将断言改为稳定响应形状（`go test -race -count=30` 与 `make check` 通过），远程 main 与 tag 移动到该提交（远程 tagged commit `3253031`；远程 tag object `6321f4f`，本地 `fa59f1e`，tagger 规范化差异）。Release run `47495303815` 的 verify、verify-windows、publish、docker 全部通过；GitHub Release 7 个资产（五平台归档、`SHA256SUMS`、`install.sh`），`SHA256SUMS` 自身 SHA256 与 API digest 一致、五个归档 digest 逐项匹配；GHCR `ghcr.io/victorllm/shelton:v1.2.2` OCI index 含 linux/amd64 与 attestation；Release 页面正文替换为中文发布说明。因 `github.com:443` 不可达，main/tag 经 GitHub Git Data API 更新；`objects.githubusercontent.com` 限速导致未完整下载归档复算。未执行：GHCR `docker run`/`chat -q`（本机无 Docker）、macOS/Windows 手工/WSL、真实 Docker/SSH、Telegram/Webhook、systemd reboot、72h soak 与离机加密备份。 |
| 2026-12-06 | M7 | M7-10 保护路径配置接线 | done | 安全前置补丁：`app.newExecutionEnvironment` 接收 `config.Paths`，local/docker 使用有效保护路径并集（profile/base home + `security.DefaultProtectedPaths()` + `security.protected_paths`，只增不减），修复配置项从未传到执行环境、以及 `--home` 未导出 `SHELTON_HOME` 时 profile home 不受保护的问题；SSH 保持远端固定列表。新增 `internal/app/environment_test.go` 覆盖自定义路径读写拒绝、profile home 保护与并集语义；`make check`（含全量 `-race`）通过；docs/configuration/security/tools/troubleshooting 与 config.example 更新；零迁移。 |
| 2026-12-06 | M7 | M7-01 预算硬保护 | done | `internal/agent/runner.go` 实现 §28.2：`turnBudget` 按 turn 累加 `Usage.Total()`（含 preflight 压缩摘要，压缩失败也计入），成本在 turn 开始时经 `ConversationUsage` 从 `usage_events` 按 `sessions.conversation_id` 读取（含压缩段，失败 fail-closed），`0` 关闭成本；每次模型调用前与压缩后检查，越界追加确定性英文摘要并以 `budget_exceeded` 结束，工具越界时不执行工具、先落盘 assistant tool-call 与全部 `CANCELED` 结果，最终回答越界仍 `completed`；80% 每 turn/维度一次 `budget.warning`，越界 `budget.exceeded`，未定价目标每次 turn 一次 `budget.cost_unknown`（token 上限仍生效），事件仅含 dimension/used/limit/percent，审计无正文；`BudgetCounters` 提供进程计数。`internal/store/sqlite/usage.go` 新增 `ConversationUsage` 与聚合测试。`Runtime`/chat 统一装配，cron 以预算摘要为 run 输出，subagent 加 `[budget reached]` 前缀并保持独立 conversation；gateway `budget_exceeded` 投递持久化摘要（无摘要回退通用提示）。`shelton doctor` 新增成本定价检查（warn 不阻断）。测试：`internal/agent/budget_test.go`（等于/超过边界、跨 turn/压缩累计、`0`、未知定价、读取失败、选项校验、无正文）与 `internal/app/budget_app_test.go`（chat、Local API/serve、cron、subagent、Telegram/Webhook 控制面；token 越界与下一 turn 成本基线均只发起 1 次模型调用）。文档更新 configuration/limitations/faq/README/config.example.yaml 与 PLAN。验证：`go test -race ./internal/agent/ ./internal/app/ ./internal/store/sqlite/ -count=1` 通过；零迁移，schema 仍 v5；下一步 M7-02。 |
| 2026-12-06 | M7 | M7-02 会话生命周期 CLI | done | `shelton session list/show` 只读（`OpenReadOnly`、不取 profile 锁、serve 运行时可执行；`list` 默认 20/上限 200、source 过滤；`show` 支持 session id 或 binding key，输出元数据/usage/绑定/压缩与子 Agent 血缘）。`shelton session delete` 持独占 profile 锁并要求 `--yes`（`--dry-run` 免 `--yes`），`--json` 输出计划/结果；`internal/store/sqlite/session_admin.go` 以共享 `buildSessionDeletionSelection` 支撑预览与执行，单事务按 §28.3.2 顺序级联：approvals、tool_audit、usage_events、`cron_runs.session_id` 置 NULL、session_bindings、gateway_bindings、gateway 终态 inbox/outbox、终态 subagent_jobs、messages（FTS 触发器）、sessions/conversations 最深优先；活跃 subagent job 或非终态 gateway 队列行整体拒绝，删除后 `verifySessionDeletion` 逐表验证零残留，失败回滚；`gateway_principals`/`gateway_events` 与 cron job/run 历史保留。`internal/app/session_admin.go` 负责锁/只读打开与提交后 `session.deleted` 审计（仅 ids 与计数，无正文）。测试：store 级联计数/顺序/拒绝/外键回滚/FTS/重复删除，app 锁冲突/只读 list-show/dry-run 零写入与审计脱敏，CLI 参数校验/JSON/退出码。文档新增 `docs/session-lifecycle.md` 并更新 README/ARCH/docs index/limitations/m2-session-search/CHANGELOG。验证：`make check`（fmt/vet/test/全量 `-race`/build）与 `make m6-gate` 通过；零迁移，schema 仍 v5；下一步 M7-03。 |
| 2026-12-06 | M7 | M7-03 Prometheus 指标与可配置限制 | done | Local API 新增 Bearer 认证的 `GET /local/metrics`（`text/plain; version=0.0.4; charset=utf-8`，手写 exposition，5s 总超时，只读、不建 session、不写库）；`internal/app/metrics.go` 采集 build/uptime、session active/over_cap/evictions、turn 状态、预算计数、gateway inbox/outbox 状态与最老待处理、渠道健康、限流拒绝与 cron active/paused；控制面关闭省略全部 gateway 指标、cron 关闭省略 cron，单源失败只跳过该分组并递增 `shelton_metrics_collect_errors_total{source}`，仍返回 200；标签只含固定枚举/渠道名/build 信息，无 session/principal/正文。`internal/localapi` 增加 `MetricsProvider`、路由与 404/401/405 语义。新增 `gateway.control_plane.limits`（13 字段：限流速率/key、inbox/outbox 容量、backlog/oldest 阈值、inbox/outbox/event 保留期与 event 行数上限；默认等于 v1.2 硬编码值，`0` 取默认，越界被 `config validate` 拒绝，回滚 v1.2 需删除该块），`internal/app/limits.go` 装配 limiter、队列容量、`/healthz` 阈值与 `RetentionPolicy`。测试：config 默认/越界/YAML 加载，localapi 认证/格式/方法/缺 provider，app 冻结指标集与真实 store 计数、单源失败、关闭降级、并发 scrape、limits 映射与 limiter 接线。文档更新 configuration/gateways/m2-observability/limitations/README/ARCH/CHANGELOG。验证：`make check` 与 `make m6-gate` 通过；零迁移，schema 仍 v5；下一步 M7-04。 |
| 2026-12-06 | M7 | M7-04 保留期与磁盘治理 | done | `context.artifact_ttl_days` 生效：`internal/app/retention.go` janitor 在 `serve`（gateway recovery 之后）与 standalone `chat` 启动后立即执行一次，之后 artifacts 每 6 小时、审计/cron 每 24 小时；`pruneArtifacts` 递归删除 mtime 超窗的普通文件，跳过符号链接/目录，0 关闭，失败 best-effort 并只记计数。新增 `logging.audit_retention_days`（默认 30）与 `cron.run_retention_days`（默认 90，0 取默认，0–3650 校验）。`observability.PruneAuditLogs` 只匹配 `<prefix>-YYYY-MM-DD.jsonl`，按 UTC 日历窗口删除，永不删除当天文件与目录中其他文件；`Store.PruneCronRuns` 仅删除终态且早于 cutoff 的 run，保留每个 job 最近一次终态结果与全部 `running`，1000 行批次和短事务。`doctor` 新增只读 `capacity`（DB+WAL、artifacts、审计、checkpoints、最大子目录，>2 GiB warn，200k 条目上限，从不删除）。清理结果写 `retention.prune` 审计（仅计数、无路径），不触碰 messages/usage/sessions/记忆/gateway 队列。测试覆盖 TTL/cutoff 边界、嵌套与符号链接跳过、0 关闭、janitor start/stop 首轮、审计当天文件与其他文件保护、cron 终态/最新结果/running 过滤与批量、doctor 报告/阈值/不删除，以及完整 runOnce 后消息/usage/MEMORY/USER 不变。文档更新 configuration/automation/limitations/m2-observability/tools/security/faq/m3-curator/docs index/README/ARCH/CHANGELOG。验证：`make check` 与 `make m6-gate` 通过；零迁移，schema 仍 v5；下一步 M7-05。 |
| 2026-12-06 | M7 | M7-05 attach 命令对齐 | done | `internal/app/local_control_plane.go` 在既有命令面注册 `handleCompact`/`handleSkills`/`handleMemory`：`/compact` 仅 idle，经 `runtime.session` 调 `Actor.Compact`，成功后更新 `effect.sessionID`、清理旧段审批并跟随子段；`/skills`/`/memory` 只读。新增 `internal/app/command_format.go` 抽出 `skillsListText`/`memorySummaryText`/`compactSummaryText`，standalone chat 与 attach 共用同一输出。`CommandServiceOptions.HelpSuffix` 在 `/help` 追加 standalone-only 说明，不改注册表；attach 客户端仅为 `/compact` 使用 5 分钟超时，控制面关闭时客户端拒绝 `/compact`/`/skills`/`/memory`。测试：`TestLocalCommandPlaneReadOnlyAndCompactCommands`（输出、空压缩、两轮后压缩、actor/binding 新段、审批清理、provider 调用数）、`TestAttachControlPlaneCompactSkillsMemory`（TCP e2e：两轮 → `/skills`/`/memory` → 运行中拒绝 → 空闲压缩 → 新段）、`TestAttachDegradedRejectsControlPlaneCommands`（降级提示、零 provider 调用）、gateway help suffix 测试。文档更新 m2-serve-attach/limitations/README/CLAUDE/CHANGELOG。验证：`go vet`、`go test ./internal/app`、`go test -race ./internal/app ./internal/gateway`、`make check`、`make m6-gate` 与 Markdown 检查通过；零迁移，schema 仍 v5；下一步 M7-06。 |
| 2026-12-06 | M7 | M7-06 v1.3 集成与门禁 | done | 新增 `cmd/shelton/m7_demo_test.go`：`TestM7GateDemo` 以真实 `serve` + fake provider + 回环 TCP 验证 `/local/metrics` 匿名/错误 token 401 与正确 token 的 200/内容类型/冻结分组/无密钥泄漏，80% `budget.warning`，预算越界 `budget.exceeded` 且工具文件未创建，子 Agent 与 cron 共享预算计数（子 Agent 通知带 `[budget reached]`、cron run success），SIGTERM 退出 0，serve 停止后 `session list --json`/`session search`/`delete --dry-run`（零写入）与真实级联删除（计数一致、FTS 归零、`session.deleted` 审计），审计含 budget/subagent/cron 事件且不含 prompt 正文，`doctor --json` 无 error 且 schema 5。`TestM7VersionInterop` 以 `SHELTON_M7_V12_BIN` 的 v1.2.2 二进制打开 v1.3 profile，验证 `doctor`/`session search`/`backup`，再由 v1.3 `restore` 并确认标记仍可检索。新增 `scripts/m7-gate.sh`（有 `v1.2.2` tag 时自动构建互开二进制，否则显式 skip）与 `make m7-gate`。验证：`make check` exit 0；`go test -race -count=1 ./...` 全包 exit 0（`cmd/shelton` 25.0s、`internal/app` 106.6s）；`make m7-gate`（demo 2.46s/互开 1.42s）；15s soak（60 turns/0 失败/WAL 0）；安全语料（`TestM1Security*` + `TestM5SecurityCorpus` 七类）；`make m6-gate`（demo 1.51s/互开 1.28s）；Markdown 64 文件检查。无 P0。文档新增 `docs/release-notes-v1.3.md`、`docs/v1.3-release-checklist.md`，更新 CHANGELOG/README/ARCH/docs index/limitations/security/faq/testing/PLAN/CLAUDE；明确预算边界、删除不可恢复、指标名称/标签与回滚需移除新配置键。零迁移，schema 仍 v5。发布：tag `v1.3.0` → `da46091`，Release run `47622668098` 的 verify/verify-windows/publish/docker 全部 success，GitHub Release 7 个资产（5 平台归档/`SHA256SUMS`/`install.sh`）与 GHCR `v1.3.0`/`latest` 已发布，Release 正文使用 `docs/release-notes-v1.3.md`；本机 `make release`、`sha256sum -c`（5/5）、`release-smoke`、`deploy-smoke`、`upgrade-smoke` 通过。剩余真实平台/72h soak 等发布后人工验收。 |
| 2026-12-06 | M8 | M8-06 v1.4 集成与门禁 | done | 新增 `cmd/shelton/m8_demo_test.go`：`TestM8GateDemo` 以真实 `serve` + fake provider + 回环 TCP/Webhook gateway 覆盖 serve 持锁只读 `session list/search/show`、attach `--resume` 与 `/model`/`/skills reload`/`/memory`、模型跨重启持久化、群聊命令拒绝矩阵、在线删除 dry-run/409/级联/新会话、gateway SSE 认证/回放/跟随/reset/脱敏、标题展示与 `doctor` schema 5；`TestM8VersionInterop` 以 v1.3.0 二进制验证 `doctor`/`search`/`list`/`backup` 与 v1.4 `restore`；新增 `scripts/m8-gate.sh`/`make m8-gate`（tag 缺失明确 SKIPPED）与 v1.4 发布说明/检查清单，同步 CHANGELOG/README/ARCH/SECURITY/docs/PLAN/CLAUDE。验证：`make check` exit 0、未缓存全量 `-race`（48 包 ok/0 失败）、`make m8-gate`（14.37s/1.41s）、`make m6-gate`（1.56s/1.28s）、15s soak（118 turns/0 失败/WAL 0）、安全语料、`internal/app -count=3`（117s）与 Markdown 67 文件检查通过；无 P0；零迁移，schema 仍 v5，零新增配置键；随后 v1.4.0 已发布（tag `v1.4.0` → `81da482`，Release run `47654673255`）。 |
| 2026-12-06 | — | v1.4.0 发布 | done | 提交 `81da482`（`feat(release): ship v1.4 session continuity`）推送 main；本地 `make release VERSION=v1.4.0` 生成五平台归档 + `SHA256SUMS`（`sha256sum -c` 5/5）、`release-smoke` 通过、`DEPLOY_SMOKE_VERSION=v1.4.0 make deploy-smoke` PASS（systemd SIGKILL 后重启）、`UPGRADE_SMOKE_NEW_VERSION=v1.4.0 make upgrade-smoke` PASS（v0.9.0-upgrade-smoke → v1.4.0）；tag `v1.4.0` 推送后 Release run `47654673255` 的 verify/verify-windows/publish/docker 全部 success；GitHub Release 7 资产（5 归档 + `SHA256SUMS` + `install.sh`），远程 `SHA256SUMS` 5 个 SHA-256 与 asset digest 逐一一致；GHCR `ghcr.io/victorllm/shelton:v1.4.0`/`latest` OCI index 匿名可拉取；Release body 使用 `docs/release-notes-v1.4.md`。真实平台与 72h soak 留发布后人工验收。 |
| 2026-12-07 | M9 | v1.5 规划 | done | 用户确认 v1.5 聚焦「联网与互操作」；新增 M9-00..M9-05（Web 读取/检索、SSRF 底线、MCP Streamable HTTP；P0 约 8 人日，含 P1 约 11 人日）。 |
| 2026-12-07 | M9 | M9-00 设计冻结 | done | `design.md` §31 定稿：Web 默认关闭、NetGuard 不可关闭、不新增 HTML 依赖、SearXNG/Brave、MCP HTTP `2025-06-18`（stdio `2024-11-05`）、TLS/header/审计规则；零迁移。 |
| 2026-12-07 | M9 | M9-01 网络访问安全底座 | done | `internal/security/netguard.go`：URL/DNS/IP 校验、固定解析 IP、重定向≤5、大小/超时、域名 allow/deny、无代理；`-race` 通过。 |
| 2026-12-07 | M9 | M9-02 web_extract | done | `internal/web` HTML/文本提取、charset/BOM、`untrusted`/注入警告；`internal/tool/builtin/web`、`web.*` 配置、工具级审计脱敏、app 接线；`make check` 通过。 |
| 2026-12-07 | M9 | M9-03 web_search | done | `internal/websearch` SearXNG/Brave、结果归一化/错误分类/密钥脱敏；`web_search` 工具与 app 接线；测试通过。 |
| 2026-12-07 | M9 | M9-04 MCP Streamable HTTP（P1） | done | `internal/mcp/http.go` JSON/SSE、session、初始化/列表/调用、超时/错误/header 校验；stdio 回归；`-race` 通过。 |
| 2026-12-07 | M9 | M9-05 v1.5 集成与门禁 | done | `m9_demo_test.go`/`TestM9VersionInterop`、`scripts/m9-gate.sh`、`make m9-gate`；`make check`、`make m9-gate`（0.84s/0.82s）、`make m8-gate`（13.81s/0.77s）、15s soak（6 turns/0 失败/WAL 0）、Markdown 68 文件通过；文档同步；无已知 P0；v1.5 尚未发布，真实公网/平台与 72h soak 待人工验收。 |
| 2026-12-07 | — | v1.5.0 发布 | done | 提交 `d05cc52`（`feat(release): ship v1.5 connectivity`）推送 main；本地 `make release VERSION=v1.5.0` 生成五平台归档 + `SHA256SUMS`（`sha256sum -c` 5/5）、`release-smoke` 通过、`DEPLOY_SMOKE_VERSION=v1.5.0 make deploy-smoke` PASS（systemd SIGKILL 后重启）、`UPGRADE_SMOKE_NEW_VERSION=v1.5.0 make upgrade-smoke` PASS（v0.9.0-upgrade-smoke → v1.5.0）；tag `v1.5.0` 推送后 Release run `47724063981` 的 verify/verify-windows/publish/docker 全部 success；GitHub Release 7 资产（5 归档 + `SHA256SUMS` + `install.sh`）；GHCR `ghcr.io/victorllm/shelton:v1.5.0`/`latest` OCI index 匿名可拉取；Release body 使用 `docs/release-notes-v1.5.md`。真实平台与 72h soak 留发布后人工验收。 |
| 2026-12-07 | M10 | v1.6 规划 | done | 用户确认 v1.6 聚焦「模型与上下文韧性」；新增 M10-00..M10-06（模型目录/元数据、Provider 超时/重试、doctor 诊断、上下文可见性与后台压缩、门禁；P0 约 7 人日，含 P1 约 9.5 人日）。 |
| 2026-12-07 | M10 | M10-00 设计冻结 | done | `design.md` §32 定稿：`model.metadata` 覆盖、Provider 总/空闲超时、默认 `max_attempts=1` 的可见输出前重试、doctor 256 token/30s thinking 探测、P1 上下文可见与 gateway 后台压缩；零迁移，schema v5；下一步 M10-01/M10-02。 |
| 2026-12-07 | M10 | M10-01..M10-06 实现与门禁 | done | 模型目录/元数据覆盖、Provider 总/空闲超时与可见输出前重试、doctor 模型检查与 thinking-only 探测、`session show` 上下文估算、gateway 轮次间后台压缩、`m10-gate`/v1.5 互开全部完成；`make check`（含全量 `-race`）与 `make m10-gate` 通过；零迁移，schema v5。 |
| 2026-12-07 | M11 | v1.7.0 发布 | done | tag `v1.7.0` → `2f5f8ee`；Release run `47847170939` 四个 job success；GitHub Release 7 资产与 GHCR `v1.7.0`/`latest`；`make release`/`release-smoke`/`deploy-smoke`/v1.6→v1.7 `upgrade-smoke` 通过；真实视觉平台/72h soak 留发布后验收。 |
| 2026-12-07 | M12 | durable queue / schema v6 / background compaction | done | `session_queue` 迁移 0006、Actor/Runtime durable queue、重启恢复（dispatched→interrupted）、queue list/clear API/CLI、Runtime CLI/ACP/Web 后台压缩、未决审批 interrupted；`make check`/`make m12-gate` 通过；M12-07 子 Agent 预算树待后续。 |
| 2026-12-07 | M12 | v1.8.0 发布 | done | tag `v1.8.0` → `bd3266d`；Release run `47860423606` 四个 job success；GitHub Release 7 资产与 GHCR `v1.8.0`/`latest`；`make release`/`release-smoke`/`deploy-smoke`/v1.7→v1.8 `upgrade-smoke` 通过；M12-04 Dashboard 与 M12-07 子 Agent 预算树待后续。 |
| 2026-12-08 | M13 | 安全治理 P0 实现与门禁 | done | `approvals.policy` allow/deny/require（硬黑名单优先）、`shelton audit query`/`GET /local/audit`、age keygen/加密备份/restore、`doctor security`；`make check`/`make m13-gate` 通过；P0 零迁移 schema v6；P1 M13-06..M13-08 待后续。 |
| 2026-12-08 | M13 | v1.9.0 发布 | done | tag `v1.9.0` → `c91ca1c`；Release run `47950928486` 四个 job success；GitHub Release 7 资产与 GHCR `v1.9.0`/`latest`；`make release`/`release-smoke`/`deploy-smoke`/v1.8→v1.9 `upgrade-smoke` 通过；历史 v1.1–v1.6 interop 在 schema v6 下 SKIPPED；P1 剩余项待后续。 |
| 2026-12-08 | M14 | v1.10.0 发布 | done | tag `v1.10.0` → `a700538`；Release run `47999265774` 四个 job success；GitHub Release 7 资产与 GHCR `v1.10.0`/`latest`；`make check`/`make m14-gate`/`make release`/`release-smoke`/`deploy-smoke`/v1.9→v1.10 `upgrade-smoke` 通过；M14 P0+P1 完成。 |
| 2026-12-09 | M15 | v1.11.0 发布 | done | tag `v1.11.0` → `2715bf7`；Release run `48196864483` 四个 job success；GitHub Release 7 资产与 GHCR `v1.11.0`/`latest`；`make check`/`make m15-gate`/`make release`/`release-smoke`/`deploy-smoke`/v1.10→v1.11 `upgrade-smoke` 通过；M15 P0+P1/P2 完成；发布日修复 delete-session stream-close flaky test。 |
| 2026-12-09 | M15 | v1.11.1 发布 | done | 修复 ACP v1 `available_commands_update`；tag `v1.11.1` → `624f9bc`；Release run `48296277053` 四个 job success；GitHub Release 7 资产与 GHCR `v1.11.1`/`latest`；`make check`/`make m15-gate`/`release-smoke`/`deploy-smoke`/v1.11.0→v1.11.1 `upgrade-smoke` 通过。 |
| 2026-12-12 | M15 | v1.11.2 发布 | done | 新增安全 `shelton update`（check/download/SHA256/atomic install/rollback/`--restart`）；tag `v1.11.2` → `6664b26`；Release run `48948119720` 四个 job success；GitHub Release 7 资产与 GHCR `v1.11.2`/`latest`；`make check`/`make m15-gate`/`make release`/`release-smoke`/`deploy-smoke`/v1.11.1→v1.11.2 `upgrade-smoke` 通过。 |
| 2026-12-12 | M15 | v1.11.3 发布 | done | Dashboard 单页导航、固定外壳、Sessions 分栏、Chat 固定输入区；tag `v1.11.3` → `ddac72e`；Release run `48955661843` 四个 job success；GitHub Release 7 资产与 GHCR `v1.11.3`/`latest`；`make check`/`make m3-gate`/`make release`/`release-smoke`/`deploy-smoke`/v1.11.2→v1.11.3 `upgrade-smoke` 通过。 |
| 2026-12-08 | M13 | 安全治理 P0 实现与门禁 | done | `approvals.policy`、`shelton audit query`/`GET /local/audit`、age keygen/加密备份/restore（含篡改/权限）、`doctor security`；`make check`/`make m13-gate`/15s soak/Markdown 通过；P0 零迁移 schema v6；P1 M13-06..M13-08 待后续。 |
| 2026-12-07 | M11 | P0 M11-00..M11-06 实现与门禁 | done | 附件库、TurnInput/Provider 能力、CLI/Telegram/Web/ACP、备份/诊断/审计与 `make m11-gate` 完成；15s soak 6 turns/0 失败/WAL 0，Markdown 72 文件检查通过；零迁移，schema v5；P1 M11-07 PDF 文本层（BSD 纯 Go 解析器）与 M11-08 手动 prune、自动 retention、JPEG/PNG EXIF/GPS 剥离已完成；`make check`/`make m11-gate` 通过。 |
| 2026-12-07 | M10 | v1.6.0 发布 | done | tag `v1.6.0` → `7c4cf69`；Release run `47823294043` 四个 job success；GitHub Release 7 资产与 GHCR `v1.6.0`/`latest`；`make release`/`release-smoke`/`deploy-smoke`/v1.5→v1.6 `upgrade-smoke` 通过；真实平台/72h soak 留发布后验收。 |

---

## 11. 设计到任务的追踪矩阵

| design.md 章节 | 对应任务 |
|---|---|
| §2 总体架构 / §20 目录 | M0-01、M2-01 |
| §3 技术选型 | M0-01、M0-02 |
| §4 运行时/并发 | M1-10、M2-01、M2-02 |
| §5 Agent 循环 | M0-09、M1-01、M1-10、M2-06 |
| §6 Provider | M0-07、M1-01、M3-03、M3-04 |
| §7 Prompt/缓存 | M0-08、M1-06 |
| §8 上下文压缩 | M1-09 |
| §9 会话/存储 | M0-06、M2-08、M5-03、M5-04、M5-07 |
| §10 记忆 | M1-07、M3-07 |
| §11 Skills | M1-08、M3-06、M3-07 |
| §12 工具/环境 | M1-02、M1-03、M1-04、M2-07、M3-01、M3-02 |
| §13 Gateway | M2-01、M2-03、M2-04、M5-01..M5-06 |
| §14 Cron | M2-05 |
| §15 子 Agent | M2-06 |
| §16 MCP/扩展 | M2-07、M3-06 |
| §17 安全 | M1-05、M1-07、M3-01、M3-02、M3-08 |
| §18 配置/Profile | M0-03、M2-02 |
| §19 可观测性 | M0-04、M2-09、M3-05、M5-11 |
| §22 测试 | 所有门禁 |
| §23 性能 | M4-04 |
| §24 路线图 | M0–M10（M5 为 v1.1，M6 为 v1.2，M7 为 v1.3，M8 为 v1.4，M9 为 v1.5，M10 为 v1.6） |
| §25 风险 | 第 7 节 |
| §26 Gateway-centric / §26.11 迁移 | M5-00..M5-12 |
| §27 v1.2 多入口/本地连续性 | M6-00..M6-06 |
| §28 v1.3 可靠运营 | M7-00..M7-06 |
| §29 per-session workspace | M7-08 |
| §30 v1.4 会话连续性与统一入口 | M8-00..M8-06 |
| §31 v1.5 联网与互操作 | M9-00..M9-05 |
| §32 v1.6 模型与上下文韧性 | M10-00..M10-06 |