# 已知限制

> 本页对应当前代码（M8-00..M8-06 已完成，v1.4.0 已发布，tag `v1.4.0` →
> `81da482`，Release run `47654673255`；v1.3.0 已发布，tag `v1.3.0` →
> `da46091`，Release run `47622668098`）。v1.5/M9 已完成：新增默认关闭的
> `web_extract`/`web_search`、NetGuard SSRF 底线与 MCP Streamable HTTP；
> v1.5.0 已发布（tag `v1.5.0` → `d05cc52`，Release run `47724063981`）；真实公网/平台与 72h soak 待发布后人工验收。v1.2.0 的 Windows 归档存在 SQLite URI 启动缺陷，已由
> v1.2.1 修复；v1.2.2 加入 ACP per-session workspace 与 `session/load`。
> v1.3 加入预算硬保护、会话生命周期 CLI、指标、保留治理与 attach 命令对齐；
> v1.4 加入只读在线检索、统一命令面、在线安全删除、gateway 事件 SSE 与
> 自动会话标题；真实平台与长稳人工门禁仍未执行。
> 这里列的是**已实现但有限制**或**明确未实现**的行为；不要按设计文档中的未来
> 能力使用。

## 1. 范围与平台

- 单用户、单 profile、单运行时。不支持多租户、RBAC、多实例共享数据库。
- 同一 profile 同时只能有一个 `serve`/standalone Runtime；第二个进程报 profile
  锁冲突，用 `shelton attach` 连接已有运行时。
- 不使用向量数据库、ORM、Redis/Postgres/Kafka、cgo、Go plugin。
- v1 以 Linux/macOS 为主；Windows 为 best-effort：
  - 没有 Unix socket，`serve` 使用回环 TCP；
  - 没有命名管道；
  - `terminal`/`process` 只终止直接子进程，不清理整个进程树；
  - 原生 Windows 服务安装器未提供；
  - Docker 后端拒绝 Windows 宿主；
  - `Release smoke (windows-latest)` 已是 CI 必过项，但只覆盖构建/版本/最小
    对话；完整单元与安全路径语料仍只在 Linux 运行。
- 入口限于 CLI、attach、Serve Local API、ACP、Dashboard Chat、Telegram 与
  Webhook；没有 Electron/GUI 客户端；TUI 仍是纯 REPL，未接 Bubble Tea。
- 仓库当前没有 LICENSE 文件。

## 2. Agent 与会话

- 同一 session key 串行 turn；运行中普通消息默认取消当前 turn 或排队，取决于
  `agent.interrupt_behavior` 和 queue 模式。
- 运行时对访问过的 session key 常驻 actor、事件总线与 watch goroutine，并用
  LRU 软上限（`server.session_cache_size`，默认 128）与空闲超时
  （`server.session_idle_timeout_seconds`，默认 45 分钟）回收。只有空闲、无
  排队消息、无事件订阅者、无待审批且无未完成子 Agent 批次的会话会被淘汰；
  这些条件同时成立时可能短暂超过软上限（`/healthz` 报 `over_cap=true`）。
  淘汰后再次访问会从 SQLite 恢复同一 conversation/session 与历史。M4 实测的
  每 key 约 3 个 goroutine、100 key 约 +9 MiB 仍可作为容量规划参考。详见
  [m4-perf-report.md](./archive/reports/m4-perf-report.md)。
- v1.8 起 Runtime CLI/attach、Web chat、ACP 的本地 actor 排队消息写入
  `session_queue`；正常关闭保留 `queued`，崩溃后恢复。`dispatched` 不重放，
  标记 `interrupted`。standalone `shelton chat` 的 actorless 顺序模式、cron
  与 subagent 仍只在内存/各自机制中排队。
- 退出或 `/new` 不写 session 结束标记；只有压缩把旧段标记为 `ended`
  （`end_reason=compressed`）；异常退出时运行中的段标记 `interrupted`，下次访问
  以原 id 重开。
- 崩溃恢复只恢复已落盘历史，不重放崩溃前未完成的模型/工具调用；半完成序列由
  `model.Repair` 修复，可能丢失未落盘的 assistant 文本或工具结果。
- `--resume` 只接受 session id（可用 `shelton session list/show` 查找）；
  `attach --resume <session-id>` 在连上 serve 后经只读 resolve 端点解析 key，
  并跟随压缩后的 active 子段；attach 自身仍不打开 SQLite。
- `attach` 在控制面开启（默认）时支持 `/compact`（仅 idle）、`/skills`、
  `/skills reload`（仅 idle）、`/memory` 与 `/model [name]`（切换仅 idle）；
  `/resume` 仅作为启动参数，不在 attach 命令面。控制面关闭时 attach 只支持
  v1.0 命令子集。外部渠道私聊同样提供上述内容型命令，群聊则拒绝
  `/skills`、`/skills reload`、`/memory` 与 `/model`（private-only）。
- 系统 prompt 在会话内冻结；修改 `SOUL.md`/项目上下文需 `/new`。`/skills reload`
  只刷新技能索引；独立的 `/reload` 未实现。
- 项目上下文只加载最近的 `.git` 根（或 workspace）下的**一个**根级文件；子目录
  上下文不进入 system prompt；不支持 `@path` 导入；上限 20k rune。
- 内置目录已收录 Claude 5 家族；仍未收录的模型使用保守的 32k 上下文/8k
  输出元数据，可能过早触发压缩或低估可用窗口，需用 `model.metadata` 覆盖。
- 压缩在每次模型调用前同步执行，会额外调用一次摘要模型，增加首 token 延迟；
  v1.8 起 Runtime CLI/ACP/Web 也使用 `context.gateway_threshold` 后台压缩
  （默认 0.85，`0` 关闭）；standalone chat、cron/subagent 仍走 preflight 或
  手动 `/compact`。
- 短会话或单个超长 turn 没有可压缩中间段时不会创建新 session。
- artifacts 仅按 mtime 自动清理普通文件；没有手动清理 CLI，也不按总大小触发
  清理。`context.artifact_ttl_days=0` 时完全不清理。
- 成本预算是估算值：未配置 `model.pricing` 的模型成本记为 0，预算对它们不会
  因成本触发（token 上限仍生效，且每次 turn 记一次 `budget.cost_unknown`）。
  定价不可用时 `shelton doctor` 只告警，不阻止启动。
- 预算检查以模型调用为边界，正在流式生成的单次回答不会被中途截断；该回答
  越限时仍会完成，下一次模型调用前才终止。
- `agent.interrupt_behavior` 只影响默认提交行为；`/queue <msg>` 始终显式排队。

### 2.1 ACP 编辑器桥

- 仅 ACP v1 与文本 prompt（每轮 ≤64 KiB）；无图片/音频/嵌入上下文。
- `acp --ensure-serve` 只检查运行中的 serve；未实现自动启动。`/session`/
  `/budget` 只输出计数/状态，不输出 prompt 或命令原文。
- `session/load` 只重放最近 100 条展示消息（每条 ≤4 KiB），不含工具调用/
  审批；更早或已压缩历史需用 `shelton attach --session acp:local:<id>` 或
  `session_search` 查看。
- 不接管 ACP 的 `mcpServers`、client `fs/*` 或 `terminal/*`；MCP 仍由
  `config.yaml` 配置并由 Shelton 执行。MCP server 是进程级共享，不随 ACP
  session 的 workspace 变化。
- 每个 ACP session 绑定一个固定 workspace；`cwd` 必须解析为已存在目录，且
  等于或位于 `agent.workspace`/`agent.workspace_roots` 允许根内（子目录
  允许）。创建后不支持 session 内切换；`session/load` 要求 `cwd` 等于保存
  的 workspace。`terminal.backend=ssh` 时 health 不暴露 workspace，ACP 返回
  `-32001`。
- 不同 workspace 的 session 各自拥有执行环境、checkpoint、进程管理器与工具
  栈；默认 workspace 的栈共享，非默认栈在最后一个使用它的 session 关闭或
  被 LRU 驱逐时释放。Docker 后端因此可能同时存在多个容器。
- cron、subagent 与 standalone chat 仍固定在默认 `agent.workspace`，不会
  继承 ACP session 的目录。
- 单个 ACP session 同时只允许一个 prompt；多个 session 可并行，但共享同一
  runtime 的模型/工具资源。`turn.finished` 可能先于 actor 回到 idle 到达，
  紧随 end_turn 的下一条 prompt 可能收到 `-32000`；客户端应轮询 session 状态
  到 idle 再发送。
- 审批安全网等待 5 分 30 秒；正常情况下 Broker 的 `approval.resolved` 更早
  释放。ACP 只暴露 once/session/deny，不暴露两步 `always`/`confirm`。
- 只能连接本机 Unix socket 或回环 TCP，不支持远端 Local API。

### 2.2 Web chat shell

- 纯文本渲染；不渲染 Markdown，不支持图片/附件上传或富文本。
- 历史固定最多 100 条；同一页面只跟随一个 session key，没有多会话标签。
- 审批只提供 once/session/deny；不提供两步 `always`/`confirm`。
- 仍属 v1.0 本地同步边界：不写 `gateway_inbox`/`gateway_outbox`，不参与外部
  渠道的持久重试；见 design.md §26.18.9。
- SSE 帧只作实时提示；断线重连或 turn 结束后重拉历史，中间帧不逐条补齐。
- 需要回环 TCP（浏览器无法使用 Unix socket）；没有浏览器视觉回归测试。

## 3. Provider

- 已实现 `openai_chat`、`openai_responses`、`anthropic_messages`，均支持 SSE 与
  JSON 降级。
- Responses adapter 不实现 server-side tools、remote MCP、files API、
  background mode、stored responses；`prompt_cache_key` 由调用方提供，Runner
  未自动生成。
- Anthropic adapter 不实现 server tools、citations、files API、message batches。
- fallback 不改变会话默认模型；下一轮仍从主模型开始。熔断（3 次/60 秒）与 key
  冷却只在进程内，重启复位。
- 同目标重试默认关闭（`retry.max_attempts=1`），显式开启后只重试可见输出前的
  可恢复错误；fallback 链本身仍立即尝试下一个目标，不做额外退避。
- Provider 已有总超时与 SSE 空闲 watchdog（默认各 120s，可配置）；连接/首字节
  的分层超时仍使用 HTTP client 的固定值，未单独暴露配置键。
- 多 key pool 只在 401/403/429 轮换；5xx/超时不换 key。
- 辅助路由已接入压缩与 v1.4 自动会话标题（`auxiliary.title`）；`curator`
  用于显式审查。
- 自动会话标题是 best-effort：首次成功 turn 后异步执行一次，模型失败时回退
  到首条用户消息的确定性标题，已有标题永不覆盖；若持久化失败或首条消息为空，
  后续 turn 可能重试。cron 与 subagent 会话不生成，`budget_exceeded` 的 turn
  跳过；标题最多 40 rune。
- 成本依赖 `model.pricing`；未配置价格的模型记 0 成本；修改价格只影响后续调用。
- 真实 provider 的缓存命中率、限流行为和模型质量不在自动化测试范围内。

## 4. 工具与执行环境

- 同批工具并行上限固定为 8（`ToolParallelism` 默认且最大 8），CLI 未暴露配置。
  interactive 工具整批串行，不是只串行单个调用。
- 后台进程只保存在内存，重启后不能恢复；PTY 与 `process write` 未实现。
- `search_files` 使用 Go 遍历/正则回退，未接 ripgrep。
- `read_file`/`patch` 拒绝超过 2 MiB 的文件，不支持只读大文件片段。
- 大输出落 artifacts + 头尾预览；artifact 不自动清理。
- v1.9 审批策略只匹配可见的 tool 名称、command prefix/glob 与 cwd；
  文件工具的具体路径仍由 PathGuard 决定。`allow` 不能绕过硬黑名单，`require`
  在无交互前端（headless/off）时 fail-closed。
- 审计查询只覆盖已脱敏的 `tool_audit`/`approvals`，不返回 prompt/回复/参数原文。
- age 加密只保护备份归档；本地 SQLite、附件与运行中内存仍是明文。身份文件
  必须 0600，丢失 identity 将无法恢复该备份。
- session 级授权持久化已实现；`approvals.persist_always=true` 时 shell
  `always` 授权带 TTL 跨重启，tool `always` 仍不持久化。`profile erase`
  默认 dry-run，真实擦除需要备份与二次确认；保留 `config.yaml`、`.env`、
  `backups` 与 `run`，因此不是“安全擦除”，也不会清理运行期 token。
- 附件文本/PDF 提取文本已做 finding 扫描，图片/二进制不扫描，且扫描不阻断
  导入。
- 审批是纵深防御，不是安全边界；静态匹配可被编码、别名、脚本绕过。
- `smart` 模式当前等同 `manual`；`always` 只保留在 Broker 内存，不写回
  `config.yaml`。
- 无审批前端时危险命令 fail-closed；硬黑名单永远不可绕过。
- 父会话进程 Registry 尚未按会话划分所有权；子 Agent 使用独立 process manager
  并在结束时清理。

### 4.1 Docker

- 需要 `docker` CLI、可达 daemon 和已拉取镜像；镜像必须含 `/bin/sh`。
- 只支持 Linux/macOS 宿主；Windows 宿主路径不能直接作为 Linux 容器挂载目标。
- 每个 runtime/cron run/子 Agent 各自启动一个容器。
- 容器内根文件系统只读，`/tmp` 为 tmpfs，workspace 是唯一可写持久目录；需要
  网络时必须显式配置 `terminal.docker.network` 并自担 egress 风险。
- 文件工具在 bind mount 宿主侧读写，不是容器内 `exec`；`PathGuard`/原子写与 local
  一致。
- 容器后端跳过宿主审批但保留硬黑名单；镜像必须可信。
- 强杀 `docker exec` 客户端不保证立即向容器内进程发信号；PTY/`process write`
  未实现。
- 本机无 Docker daemon 时真实容器集成测试 skip；fake docker 只验证参数与命令
  路径，不提供内核隔离。

### 4.2 SSH

- 需要系统 OpenSSH、严格 `known_hosts`、`BatchMode=yes`；不能交互输入密码/口令。
- 私钥路径可配置，但 Shelton 不读取/记录私钥内容。
- 远端 workspace 必须是绝对、已存在目录；拒绝 `/`、系统目录、`$HOME/.ssh`、
  `$HOME/.shelton`、`/etc` 等路径。
- 远端需要 POSIX 工具（`realpath`、`find`、`head`、`tail`、`stat`、`mktemp` 等）。
- 文件操作不是 SFTP；Glob/Grep 候选按 `find` 前 5000 文件截断，Grep 逐文件往返。
- 不转发环境变量；`terminal.env_passthrough` 被忽略并警告。
- 远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离；cron workdir 仍本地
  解析。
- 保留宿主审批与硬黑名单；SSH 不是一次性沙箱。
- 本机无 sshd 时真实集成测试未执行。

### 4.3 Web 工具（v1.5）

- 默认 `web.enabled=false`；启用是显式 egress 授权。关闭时不注册工具、不读
  搜索密钥、不发起网络请求。
- 不执行 JavaScript、不登录、不带 Cookie、不下载文件、不处理 PDF/OCR/
  图片/音频；动态页面可能只得到很少正文。
- `web_extract` 只接受 text-like 响应；其他 content-type 返回
  `UNSUPPORTED_CONTENT`。
- 搜索 provider 只支持 SearXNG 与 Brave；不抓取 Google/DuckDuckGo HTML。
  Brave 需要 `search.api_key_env`，缺失时启动失败。
- NetGuard 拒绝私网/metadata/DNS rebinding 等；但模型仍可能把数据放进公开
  URL 的 query/path 造成外带，敏感环境应配置 `allowed_domains`。
- Web 工具不触发审批；默认关闭、域名策略、NetGuard 与 `untrusted` 包装
  是控制边界。
- 审计只记录 host+path、状态与字符数，不记录 query/正文/snippet；错误与
  日志不含密钥。
- 自动化测试使用 loopback fake 搜索/MCP 服务并验证 SSRF 拒绝；真实公网抓取
  属于发布前手工验收。

### 4.4 MCP Streamable HTTP（v1.5）

- `transport: http` 使用 Streamable HTTP；不实现 2024-11-05 的旧 HTTP+SSE
  双端点 transport、GET SSE 或服务端主动通知。
- 非 loopback 必须 HTTPS；loopback 允许 HTTP。拒绝 userinfo/fragment，
  不跟随重定向。
- 不支持 OAuth；认证只能通过配置 header（建议来自 `.env`），header 值不写
  日志/错误。
- `Mcp-Session-Id` 由客户端管理；会话失效只对 initialize/list 重试一次，
  `tools/call` 不自动重放。
- 协议版本 HTTP 为 `2025-06-18`，stdio 为 `2024-11-05`；server 返回其他
  版本时记录日志后继续，未做版本相关分支。
- 不实现 prompts/resources/sampling/roots、`tools/list_changed` 热刷新；
  新增/删除工具需重启。

## 5. Gateway

- 仅支持 Telegram 与 Webhook；没有 Slack/Discord/Matrix/邮件等 adapter。
- Telegram 不支持语音发送、消息编辑；轮次间后台压缩未接入。
- Telegram 当前不提供 `/skills`、`/memory`、`/compact`、`/resume`。
- Webhook 只接受文本 JSON；不接收/发送媒体，不支持 Markdown；每个 route 一个
  session。
- Webhook HMAC 即凭证，绕过用户 allowlist/配对；设计上只监听回环地址，公网
  必须经反向代理 TLS。
- gateway 默认拒绝未知用户/群组；未知群组静默丢弃。
- 配对码 1h TTL、限流/锁定；`pairing list` 不显示码。
- `gateway.control_plane.enabled` 自 v1.1.0 起默认 `true`；Telegram/Webhook
  入站写持久 inbox、回复写持久 outbox。设为 `false` 可回滚到 v1.0 路径：
  投递失败只有有界重试，进程退出后未投递结果不恢复；0005 表和已持久化队列
  行保留但不再被处理，重新开启后继续恢复。
- CLI/attach/Local API 是同步命令通道：输入会规范化为 Envelope 并经过统一
  Command Service，但回复作为 HTTP/REPL 返回值内联返回，不写异步 outbox；
  本地消息也不创建持久 inbox 行。崩溃恢复的“不丢入站/最终回复”保证适用于
  外部渠道与 cron/subagent，不适用于本地请求/响应。该边界已于 2026-12-03
  由维护者确认，记录在 design.md §26.18.9；§26.15 第 2 条据此限定为外部
  渠道与 internal origin。
- 控制面开启时，启动恢复会把崩溃遗留的 `dispatched`/`running`/`sending` 行
  标记为 `unknown`；inbox `unknown` 只在子 Agent 批次已投递（`delivered_at`
  全部置位）时自动关闭，其他行保持 `unknown` 等待人工/策略处理；outbox
  `unknown` 只对普通消息以 `replay_<id>` 幂等键自动重放一次（可能重复发送），
  非消息、损坏 payload 和已重放行保持 `unknown`。cron 结果启动恢复窗口为最近
  24 小时、单次最多 500 条。
- 单个 inbox worker 串行处理入站事件；高吞吐部署需要关注队列深度与单 worker
  的模型调用延迟。队列容量默认 10,000，可用
  `gateway.control_plane.limits.inbox_capacity`/`outbox_capacity` 调整（上限
  200,000）。
- `gateway_events` 只是有界观测投影（默认保留 7 天、最多 100,000 行），事件
  游标 `evt_<seq>` 在历史被裁剪或数据库被替换后返回 `Reset`；REST
  `GET /local/gateway/events` 与 SSE
  `GET /local/gateway/events/stream` 都只输出该投影，不能替代会话消息历史。
  SSE 是轮询实现（每 500ms 一页、每页最多 100 条），实时延迟上限约 500ms；
  单进程并发连接上限 16，超出返回 429，不跨进程共享。outbox 事件按设计命名为
  `gateway.delivery.*`；外部渠道的控制面审批投影为
  `gateway.approval.requested`/`gateway.approval.resolved`（只含 id/工具名/
  决定），Runtime 事件总线与审计 JSONL 仍是主要审批事实。
- 入站限流是进程内 token bucket（重启后计数清零），默认每 principal 60 条/
  分钟、每 channel 120 条/分钟，突发额度为 1/4；可用
  `gateway.control_plane.limits` 调整，`0` 保持默认。Local API/attach/chat 与
  Telegram/Webhook 控制面共用同一限流器；回滚到旧 Router 时旧路径不受限流
  影响。
- `/healthz` 的队列健康阈值默认深度 8,000、最老待处理 5 分钟，可用
  `gateway.control_plane.limits.backlog_warn` 与
  `oldest_pending_warn_seconds` 调整；只提供聚合计数和时长，不输出
  principal/session/正文。重试压力以 `retry_wait` 计数呈现，当前不按时间窗口
  计算重试率。渠道健康来自 `PlatformChannel` 的运行状态，不做主动平台探测。
- `GET /local/metrics` 是聚合快照，没有 histogram/summary、没有按 session/
  model 的维度，且计数器重启后清零；它不能替代审计 JSONL 或 `shelton usage`
  的明细查询。
- 出站附件引用需要 Channel 配置 media root 才能解析；未配置时发送失败。控制面
  已为 Telegram/Webhook 装配 workspace/artifacts media root；解析后的宿主路径
  只存在于当次发送调用，不写回 outbox、事件或日志。
- 子 Agent 外部投递尚无配置入口：通知只回父会话，`EnqueueResult` 的 outbox
  路径仅在 gateway 层可用。
- Web chat 已支持浏览器对话，但仍只通过 Local API 工作，不写 gateway 队列；
  Slack/Discord/Matrix 等新的消息平台仍未实现。Dashboard 其余页面的写边界
  不变（仅 cron pause/resume/run）。
- 真实 Telegram 端到端和真实网络故障需发布前手工验收。

## 6. Cron 与子 Agent

### 6.1 Cron

- 默认“回原会话投递”未实现：未显式 delivery 的任务只写 `cron_runs`。
- 失败不自动重试，避免重复副作用。
- 一次性任务触发后保持 active 且 `next_run_at` 为空，不会自动 paused。
- 脚本只能由 CLI 创建；`cronjob` 工具不接受 script/workdir。
- 投递依赖对应 gateway 在启动时可用；不可用只记录警告。
- 跨 profile 调度、webhook/事件触发未实现。
- CLI 持有 profile 锁，必须停止 `serve`；运行时内用 `cronjob`/attach。
- 同 job 重叠记 `skipped_overlap`；停机超过 catch-up 窗口记 `missed`。
- 脚本模式绕过模型，只应运行可信脚本。

### 6.2 子 Agent

- 固定深度 1，不能继续委派；`delegation.max_spawn_depth` 预留。
- 不加载父历史、不写共享记忆、不创建全局技能、不加载 `SOUL.md`。
- 结果通知只在父会话下一轮投递；用户不继续对话时结果停在 `subagent_jobs`。
- 没有子 Agent 列表 UI/CLI；子 session 保持 active 供审计。
- worker pool 是进程级上限；队列满返回 `DELEGATION_BUSY`。
- 单批最多 10 任务；goal 4000/context 20000 rune。
- 子 Agent 继承父冻结工具名中的 MCP 工具，但使用独立无头审批：默认拒绝 MCP
  调用，`allow_safe` 只放行 read-only 注解工具。
- 子 Agent 使用独立 local environment/process manager，结束时清理。
- 控制面开启时通知文本按 Envelope 上限截断到 64 KiB（旧路径为 20000 rune）；
  无 gateway binding 的会话（standalone chat）仍走直接写入，不产生 inbox 行。
- 子 Agent 的外部结果投递（`SubagentOriginRouter.EnqueueResult`）尚无配置
  入口，app 只接线了父会话通知。
- `subagent` internal origin 的 system principal 没有 scope，不进入任何审批
  路径；子 session 审计与取消语义与旧路径一致。

## 7. MCP

- 支持 stdio 与 Streamable HTTP；旧 HTTP+SSE、GET SSE、resources、prompts、
  sampling、roots、`tools/list_changed` 热刷新未实现。
- 只导入 tools 能力。
- stdio 协议版本固定 `2024-11-05`；HTTP 使用 `2025-06-18`；server 返回其他
  版本只记日志。
- HTTP 不支持 OAuth；认证只能通过配置 header。`tools/call` 不自动重试会话
  失效。
- 新增/删除工具需重启。
- 环境隔离只传安全基线 + 显式 `env` + `PWD`，不是沙箱。
- MCP server 是任意可执行程序，必须保证来源可信。
- 非法/超长名称、未闭合 schema、命中注入扫描的工具被跳过。
- headless 默认拒绝所有 MCP 调用；readOnly/destructive 注解仅作参考。
- Windows 只终止直接 server 进程，不保证清理子进程树。
- 结果文本 100k/结构化 32k rune 上限；image/audio/resource blob 只返回 MIME
  与长度。

## 8. 记忆、技能与 Curator

- 记忆是明文 Markdown；注入扫描只拦明显模式和常见凭据格式，不能替代“不写
  密钥”的约定。
- `security.scan_*` 目前始终开启；关闭配置不会禁用扫描。
- 记忆在会话开始时冻结；同一会话内写入不改变当前 system prompt；`--resume`
  复用旧快照。
- `memory` 工具在 cron/subagent 预设中被排除。
- 外部技能目录只读；不展开 `~` 或 `${VAR}`，必须绝对路径。
- 技能索引在会话开始时冻结；当前会话新建/修改技能会立即反映在
  `skills_list`/`skill_view`，但 L0 system prompt 需 `/skills reload` 或新会话。
- `requires_tools`/`requires_toolsets` 按会话冻结前工具快照判断；依赖需审批命令
  的技能在无头环境可能失败。
- Skills Hub URL 导入只支持单个 `SKILL.md`；GitHub 只支持 codeload tar.gz；
  不支持私有仓库认证、LFS、submodule；只复制正文显式引用的支持文件；官方目录
  当前只有 `skill-authoring`；不自动更新，重装需 `--force`；没有签名元数据，
  lock 只保证内容未变。
- 技能脚本不会自动执行；需 `terminal` + 审批。
- `shelton skills` CLI 不取 profile 锁，但不要与 `serve` 同时写同一技能目录。
- Curator 只修改 `MEMORY.md`/`USER.md`；模型审查只读最近 40 条消息（单条 2000/
  总计 30k rune），需要 `auxiliary.curator` 与显式 session；技能建议仅供人工
  处理。
- `memory.auto_curate` 只自动应用 ≤500 rune 的 `memory_add`，不合并/重排已有
  记忆。
- Curator 审计只读尾部 8 MiB。

## 9. Checkpoint

- 默认 `checkpoint.enabled: false`。
- 只覆盖内置 `write_file`/`patch` 与**前台** `terminal`；后台命令、MCP、cron
  脚本、手工修改不覆盖。
- 崩溃遗留开放式记录只能显式 `--path` 回滚。
- 空目录、完整权限位、mtime、xattr 不记录；超过 `max_file_bytes` 或被排除的
  文件无法恢复。
- 内置排除 `.env*`、密钥/证书/凭据、`.ssh`/`.gnupg`、VCS 元数据、依赖/构建/
  缓存目录。
- 配额可能删除旧 session 的最早记录；此时该 session 的会话级回滚 fail-closed
  （`CONFLICT`）。
- 压缩产生的新 session 段需分别按 id 回滚。
- 依赖系统 `git`；SSH 后端不能启用。
- 单 blob 64 MiB、单次 5000 路径。

## 10. 存储、观测与 Dashboard

- SQLite 明文保存消息、prompt 快照、usage、审批摘要；不是加密数据库。
- WAL 正常退出会 checkpoint；`kill -9` 后 WAL 可能非空。
- 审计 JSONL 按 `logging.audit_retention_days`（默认 30）清理历史每日文件；
  只认 `<prefix>-YYYY-MM-DD.jsonl`，当天文件与目录中其他文件永不删除。
- 审计写入与清理都是 best-effort；磁盘满/数据库不可写时可能丢失或延后。
- `shelton doctor` 的容量报告只读：数据库+WAL、artifacts、审计与 checkpoints
  超过 2 GiB 只告警，不自动删除；usage/session/messages 从不参与自动清理。
- `doctor` 磁盘检查在 Windows skip；未单独验证 gateway token 有效性。
- Dashboard 数据 API 只有 cron pause/resume/run 可写；记忆/技能/配置/会话
  历史只读。Chat 面板通过 Local API 的会话端点产生对话 turn，这是原有的
  本地同步边界，不是 Dashboard 数据 API 的写扩展。
- Dashboard 只读最新一份每日审计文件；没有多用户/RBAC、分页、全文搜索 UI。
- Dashboard（含 Chat）需要回环 TCP；Unix socket 模式仅供 CLI/curl。
- `shelton session list/show` 只输出元数据与血缘，不打印 transcript；检索结果
  没有高亮/正则/布尔查询。
- `shelton session delete` 一次只删除一个 conversation，没有批量/按时间清理；
  删除不可恢复，执行前需自行 `shelton backup`。在线模式（`--online`，v1.4）
  要求会话完全 idle 且没有在线订阅者/排队消息/pending 审批/未完成子 Agent；
  它不等价于强制删除，长期运行 turn 需要先 `/stop`。
- FTS `content` 是消息 JSON；按 `<`/`>`/`&` 等被 JSON 转义的标点检索可能不
  匹配；短 CJK 词走 LIKE 扫描。
- 会话检索每页最多 50 条；`search`/`list`/`show` 使用只读连接，可在 serve
  运行时执行；离线 `session delete` 持有 profile 锁，`--online` 则需要 serve
  可达且会话 idle。
- `server.auto_start` 未实现。

## 11. 备份、发布与部署

- 备份需要停止 `serve`（持有 profile 锁）；不包含 `.env`、checkpoint、
  artifacts、logs、gateway、run、curator。
- 备份归档仍包含对话、记忆和配置；离机保存前应加密。
- 恢复要求 `--yes`；会校验 archive/manifest/schema/SQLite；现有数据移到
  `backups/pre-restore-<UTC>/`。
- `install.sh` 只接受 HTTPS/`file://`，默认强制 `SHA256SUMS`；`--skip-verify`
  是显式 opt-out。
- v1.0.0 升级已用 `make upgrade-smoke` 验证配置、`.env` 与记忆保留；跨大版本
  升级和降级仍需先备份，未做自动化兼容性保证。
- v1.2 零迁移（schema 仍 v5），`TestM6VersionInterop` 已验证 v1.1 二进制可读
  v1.2 profile；但 v1.1 使用严格 YAML 解码，应用回滚前必须移除 v1.2 专属键
  `server.session_cache_size` / `server.session_idle_timeout_seconds`。
- v1.5 零迁移（schema 仍 v5），但新增 `web.*` 与 `mcp.servers.<name>` 的
  `transport/url/headers` 键；v1.4 二进制使用严格 YAML 解码，回滚前必须
  删除这些键（或使用不含新键的配置）。v1.5 数据本身可被 v1.4 读取。
- v1.6 零迁移（schema 仍 v5），但新增 `model.metadata`、Provider
  `timeout_seconds/stream_idle_timeout_seconds/retry`，且
  `context.gateway_threshold=0` 变为合法；v1.5 严格 YAML 回滚前必须删除/
  恢复这些键。上下文估算不是精确 tokenizer，`session show` 的百分比只用于
  趋势判断。
- v1.12 引入迁移 0007，schema 升至 v7；v1.11.3 及更早二进制不能直接读取
  v1.12 数据库（回滚需 v1.11.3 备份）。Dashboard 尚未提供 archived filter/
  Unarchive 按钮，需用 `shelton session list --include-archived` 与
  `session unarchive`。ACP/Paseo 仍只支持 `acp:local:<hex>`，不能直接加载
  任意 Shelton session key；Fork 复制 transcript，不复制 usage/审批/队列。
- v1.8 首次引入迁移 0006，schema 升至 v6；v1.7 二进制不能直接读取 v1.8
  数据库（回滚需 v1.7 备份）。durable queue 的 `queued` 可恢复，`dispatched`
  不重放；重启时未决审批标记 interrupted，不自动批准。standalone chat、
  cron/subagent 未接入 durable queue，子 Agent 预算树仍未实现。
- v1.7 附件（M11）：附件库仍为文件目录、schema v5；支持 PNG/JPEG/GIF、
  UTF-8 文本与可选中文本层 PDF；OCR、图片型 PDF、音频/视频、远程 URL 不在
  范围；自动 retention 与 EXIF/GPS 剥离已实现（JPEG/PNG 重编码，可能改变
  压缩质量；retention 只清理未被消息引用的 blob）。含 image `ref` 的消息在
  v1.6 二进制严格消息校验下可能不可读；回滚前需导出历史。
- v1.2.0 的 windows/amd64 归档无法打开 SQLite（`invalid uri authority: C:`）；
  v1.2.1 已修复。Release workflow 现在以 `windows-latest` 的
  `TestReleaseSmoke` 作为 `publish` 与 `docker` 的前置门禁。
- v1.0.0 经维护者确认**不添加 LICENSE**，项目默认保留所有权利；发布归档也
  不包含 LICENSE。
- M4-01 的 Linux/amd64 已本机构建、校验并完成最小对话；Linux/arm64、macOS、
  Windows 运行时验证依赖 CI/真机。
- Docker 镜像未在本机构建（无 Docker daemon）。
- M4-02 的 `make deploy-smoke` 已在 Linux/amd64 + systemd user manager 通过；
  macOS launchd、真实 Docker Compose、干净 VM/容器、Windows/WSL2 和真实
  systemd reboot 仍需在对应主机验收。
- Windows 原生服务安装器未包含。
- M3-09 的自动化门禁使用 fake docker CLI；真实 Docker 集成测试在无 daemon 时
  skip。发布前必须在带 Docker 的主机复跑并人工确认隔离。
- 72h soak 与真实 Telegram 端到端未在仓库记录中执行；发布前必须按
  [testing.md](./testing.md) 复跑。

## 12. 不在范围内

按 `design.md` 的非目标：

- 多租户；
- 20+ 平台；
- 云沙箱；
- Python 插件；
- Electron；
- 语音唤醒；
- RL 训练；
- 向量数据库；
- 远程 MCP / MCP resources/prompts。
