# Changelog

本项目的主要变更记录在此文件。格式参考
[Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循
[Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [Unreleased]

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
