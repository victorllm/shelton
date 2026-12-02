# Shelton

Shelton 是一个仿 Hermes Agent 架构的**本地优先、自托管、单二进制 personal agent**，使用 Go 实现。

> 当前状态：**M0 至 M3-09 已完成，M4-01 发布构建与 M4-02 安装部署已完成，M2 MVP 功能与自动化验证达成**（2026-12-02）。`shelton chat` 已能与 OpenAI-compatible 模型连续对话，assistant 文本实时流式显示，消息写入 SQLite，退出后可用 `--resume` 恢复。系统 prompt 已按 8 层固定顺序组装，支持 `SOUL.md`、项目根上下文文件、真实 `MEMORY.md`/`USER.md` 与技能索引冻结快照、注入扫描、截断与快照持久化；`/<skill>` 斜杠命令可把 `SKILL.md` 作为 user 消息注入而不改变 system prompt。上下文预检会在接近窗口上限时把中间历史压缩为结构化摘要并创建子 session 段，保留最后 N 条与工具调用对，摘要失败使用确定性兜底；大工具结果可落 artifacts 并仅发送头尾预览；`/compact` 支持手动压缩，旧消息保留且可全文检索。工具循环已接入 Agent：`terminal`/`process`、`read_file`/`write_file`/`patch`/`search_files`、`memory` 与 `skills_list`/`skill_view`/`skill_manage` 可直接从 chat 调用；同一 assistant 消息的多个工具调用并行执行（上限 8，interactive 工具整批串行），结果按原始顺序落盘，取消时不产生部分 assistant。集中命令注册表统一解析别名与唯一前缀，支持 `/new`、`/stop`、`/status`、`/model`、`/queue`、`/approve`、`/deny`、`/skills reload`、`/memory`、`/compact`、`/resume` 等；交互式 TTY 会显示待审批命令，`/approve`/`/deny` 由 REPL 直连审批 Broker，不阻塞运行中的 Actor。M2-01 新增常驻运行时与本地 API：`shelton serve` 在单个 profile 内装配 SQLite、provider、审批 Broker 与每个 session key 的 SessionActor，通过 Unix Socket 或回环 TCP 提供 HTTP/JSON + SSE；`shelton attach` 是无 DB 的瘦客户端，流式接收事件、发送消息与审批响应，运行时重启或连接中断后自动重连并保持会话。M2-02 补齐崩溃恢复与退出语义：进程在同一 profile 上串行持有 flock（Windows 独占句柄），冲突时报告 PID 并提示 `shelton attach`；每个 turn 在现有 `state_meta` 写入运行标记（不新增表/列），启动时先 TRUNCATE checkpoint WAL、执行 `quick_check`，再把崩溃时仍在运行的会话段标记为 `interrupted` 并清理标记；`serve`/`chat --resume` 会原 session id 重开该段并保留历史。优雅退出按“停止入口 → 取消并落盘 turn → checkpoint → 释放锁”执行；真实二进制 kill -9 测试验证崩溃后历史可读、无 WAL/锁残留。cron 状态恢复由 M2-05 完成。M2-03 接入 Telegram gateway：`shelton serve` 可长轮询 Telegram、规范化私聊/群组/forum topic 消息，按“平台全放行 → DM 配对 → 平台 allowlist → 全局 allowlist → 全局全放行”授权并默认拒绝；未知私聊用户收到一次性 8 位配对码，管理员用 `shelton pairing approve|list|revoke` 管理（1 小时过期、每用户 10 分钟限流、每平台 3 个 pending、5 次错误锁定 1 小时，配对文件 `0600`）。Telegram 命令支持 `/new`、`/stop`、`/status`、`/queue`、`/approve`、`/deny`、`/help` 与 `/<skill>`；运行中普通消息默认中断、queue 模式排队，审批命令旁路 Broker。投递按 UTF-16 安全上限分片、Markdown 失败降级纯文本、识别 workspace/artifacts 媒体路径、保留 reply/topic、429 遵循 Retry-After；入站附件写入 workspace 内 `0600` inbox 并明确标注为不可信。token 只从 `.env` 读取，API/传输/下载错误脱敏，日志与配对 CLI 不输出 token/配对码。M2-04 接入通用 Webhook gateway：`gateway.webhook` 在回环地址监听 `POST` 路由，用共享密钥对 `timestamp\nrequest-uri\nbody` 做 HMAC-SHA256 签名校验（±5 分钟时间窗）、64 KiB 请求上限、按 route+message_id 幂等去重；配置化 route 固定映射到 `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`，助手回复签名 POST 到路由 `callback_url`，不跟随重定向，429/408/5xx 由 `Delivery` 有界重试（默认 3 次）。HMAC 通过即视为受信任集成，因此 webhook 路由绕过用户 allowlist/配对；共享密钥只从 `.env` 读取，错误与日志不输出密钥或回调 URL。M2-05 实现本地 Cron：新增 `cron_jobs`/`cron_runs` 表与 cron（五段）/`every`/`at` 解析器；`shelton serve` 内每秒 tick 原子抢占任务并推进 `next_run_at`，同一任务重叠记 `skipped_overlap`，全局并发受 `cron.max_parallel_jobs` 限制，单次默认 30 分钟超时，启动/延迟超过 1 小时 grace 的任务记 `missed`；Agent 任务创建独立 `cron` 会话、按序注入技能、固定 workdir，并在排除 `cronjob`/`memory` 的无头工具集中运行（需要审批的命令默认拒绝，`approvals.cron_mode=allow_safe` 可放行 `command_allowlist`，硬黑名单始终生效）；脚本任务绕过模型直接执行并以 stdout 作为结果；run 写入历史并可按 job 投递 Telegram/Webhook；`cronjob` 工具与 `shelton cron list/show/add/pause/resume/run/runs/delete` 提供管理；启动恢复把遗留 `running` run 标为 `interrupted`，清理暂停任务并重算缺失的 `next_run_at`。M2-06 实现后台子 Agent：`delegate_task` 支持单任务或最多 10 个任务的批量调用，立即返回 batch/job handle；进程级固定 worker pool 默认并发 3，子 Agent 在新建 `subagent` conversation/session 中运行，没有父对话历史，只继承父 Agent 当轮冻结工具并扣除 `delegate_task`/`clarify`/`send_message`/`cronjob`/`code_execution`/`memory`/`skill_manage`，迭代预算默认 50，模型可由 `delegation.model` 指定。子 Agent 使用独立 local environment/process manager，结束或取消时清理自己的后台进程；无交互前端，审批沿用 cron 的无头策略（默认 deny，`allow_safe` 放行 allowlist，硬黑名单优先）。完成后整批按 `task_index` 汇总为一条完成通知，在父会话下一轮开始时原子写入（`delivered_at` 标记），父上下文只看到摘要，不包含子 Agent 的工具输出；`/stop`、`/new`、`/resume`、Runtime 中断/关闭均取消对应子批次。M2-07 接入 stdio MCP Client：`mcp.servers` 配置的 server 在启动时完成 initialize/分页 tools/list，工具注册为 `mcp__<server>__<tool>`（toolset `mcp:<server>`），支持 include/exclude、非法名称/schema/注入描述过滤；子进程只接收 PATH/HOME/temp/locale 基线与显式 `env`，不继承父环境；每次调用独立超时，崩溃或启动失败后按 250ms→30s 指数退避按需重启；结果以 `untrusted:true` JSON envelope 返回，文本 100k/结构化 32k rune 上限，二进制只保留 MIME 与长度摘要。MCP 调用新增非 shell 审批路径：交互模式每次询问，`approvals.mode=off` 放行，无前端 fail-closed；cron/subagent 的 headless 模式默认拒绝，`allow_safe` 仅放行 server 标注 read-only 的工具，注解不替代审批策略。M2-08 完成会话检索：新增 `session_search` 工具与 `shelton session search` 离线 CLI，跨会话搜索原始消息；ASCII 查询走 `messages_fts`，CJK/子串走 `messages_fts_trigram`，短 CJK 词回退有界 `LIKE`；用户输入全部按字面量加引号，支持短语、英文前缀、时间/来源/会话过滤、前后文窗口与基于消息 id 的不透明双向 scroll 游标；结果固定最新优先、返回真实消息不摘要，每个 profile 独立数据库因此不会跨 profile 泄漏。M2-09 完成可观测性：每次模型调用（含压缩摘要）写入 `usage_events` 并原子更新会话聚合，`model.pricing` 按百万 token 估算成本（扣除 cache read/write），`shelton usage` 可按 today/session/model/since/until 聚合且支持 `--json`，只读数据库因此可在 `serve` 运行时执行；工具调用与审批写入 `tool_audit`/`approvals`（`tool_audit` 含 turn/tool call，审批按 `tool_call_id` 关联，只存脱敏截断摘要）并追加到按 `logging.audit_file` 前缀分日的 JSONL；`GET /healthz` 无需认证，报告 DB/迁移、profile 锁、gateway 与 cron 状态；`shelton doctor` 检查配置、权限、DB 完整性、迁移、锁、磁盘和可选 provider 连通性，支持 `--json` 与 0/1/2 退出码。M2-10 完成 M2 集成、Soak 与 MVP 门禁：新增真实二进制的自动化 MVP demo（`make mvp-demo`：serve + local API + `write_file` + 一次性 cron + Webhook 签名入站/回调 + `/healthz` + 优雅退出，再离线校验 usage/cron/audit/doctor）；新增可重复 soak harness（`make soak`，默认 10m，`SOAK_DURATION=72h` 为发布门禁），用多个 local API 会话持续对话并采样 RSS、线程、goroutine、文件描述符、DB/WAL 与 `/healthz`，断言资源趋势、SIGTERM 退出码与 WAL checkpoint；`/healthz` 增加不含用户数据的 runtime goroutine gauge；新增 provider 429/连接中断恢复、并行子 Agent 隔离、审计写失败 best-effort 与 doctor 磁盘阈值注入测试；修复 provider 传输错误在 request context cancel 后被误判为调用方取消的 bug；新增 `scripts/mvp-demo.sh`、`scripts/soak.sh`、`docs/m2-mvp-demo.md` 与 `docs/m2-soak-report.md`。限制：本次执行 10 分钟缩放 soak（3 workers/1s，1783 turns、0 失败、10 次 cron run，退出后 WAL 0），72 小时长稳与真实 Telegram 手工清单列为发布前门禁。M3-01 新增 Docker 执行后端：每个 Runtime/cron run/子 Agent 使用单个长生命周期加固容器（只读根文件系统、cap-drop、no-new-privileges、pids 限制、默认无网络），工具经 `docker exec` 执行，文件工具复用 bind mount 宿主侧实现以保持路径守卫一致；M3-02 新增 SSH 执行后端：基于 OpenSSH ControlMaster 多路复用，严格 known_hosts/批处理模式，远端 workspace 必须为已存在绝对目录并复用保护路径规则，文件工具通过远端 POSIX 脚本完成有界读写、Stat、Glob 与 Grep；M3-03 新增 Anthropic Messages adapter：system blocks、`tool_use`/`tool_result` 分组回传、thinking/redacted_thinking 块与签名按原始顺序存入 `Message.Extras` 并在后续轮次重放、每个请求最多 3 个显式 `cache_control` 断点（API 上限 4，`cache_ttl` 支持 5m/1h）、cache usage 归一化、SSE 流式解析（text/thinking/signature/input_json delta）、HTTP/SSE 错误分类、流在可见输出前失败时单次非流式回退，并通过 golden 请求与契约 fixture 测试。M3-04 新增 OpenAI Responses adapter、fallback 与 credential pool：Responses input items/`function_call`/item id 保留、SSE 与 JSON 响应共用组装路径；`model.fallbacks` 按配置顺序切换并对 429/5xx/auth/超时等可回退错误生效，连续 3 次失败熔断 60 秒，成功事件标注实际 provider/model/Info 供 usage 计费；`providers.<name>.api_key_env` 支持 key 列表，多 key 采用 least-recently-failed + round-robin，401/403/429 触发轮换并冷却 60 秒，密钥不出现在日志或错误中；`auxiliary.compression` 可配置独立 provider/model 与 fallback 链，压缩摘要、成本与 usage 记录均使用辅助目标。详见 [docs/m3-responses-fallback.md](./docs/m3-responses-fallback.md)。M3-05 新增本地 Web Dashboard：静态资源 `go:embed` 进单二进制，与 local API 共用监听器；`/dashboard/` 提供会话/transcript、记忆、技能、cron、配置安全视图、审计日志、用量与健康页面，数据 API 在 `/local/dashboard/` 下继承 bearer token。浏览器 token 只存 `sessionStorage`；配置响应不含任何密钥；变更操作要求 `X-Shelton-Dashboard`、同源检查和 `{"confirm":true}`，cron 暂停/恢复/运行会写入 `dashboard.action` 审计。详见 [docs/m3-dashboard.md](./docs/m3-dashboard.md)。M3-06 新增 Skills Hub 与 Bundles：`shelton skills install` 可从 HTTPS `SKILL.md`、GitHub 仓库子目录或内嵌官方目录导入技能，所有内容先进入 `skills/.hub/quarantine`，经 UTF-8/注入/凭据/隐藏字符扫描后才原子安装；`skills/.hub/lock.json` 记录文件与确定性 tree SHA256，`shelton skills verify` 可检测安装后漂移，`skills/.hub/audit.log` 记录 started/completed/rejected；默认 HTTP client 拒绝 loopback/私网地址并限制重定向。`skill-bundles/*.yaml` 可把多个技能组合成斜杠命令，缺失技能跳过，展开只改 user 消息、不改变 system prompt 缓存。详见 [docs/m3-skills-hub.md](./docs/m3-skills-hub.md)。M3-07 新增 Memory/Skill Curator：`skill_view`、`/<skill>` 与 bundle 加载会记录成功/失败与估算 token，`shelton curator status` 查看使用统计。`shelton curator review` 运行确定性检查（记忆 ≥85% 容量、30 天未使用本地技能、高失败率技能），配置 `auxiliary.curator` 后可用 `--session` 追加一次模型审查；建议默认只进入 pending 列表，`apply`/`dismiss`/`rollback` 显式控制，`memory.auto_curate` 只自动应用 ≤500 rune 的新增记忆条目。每次应用保存完整记忆快照并可回滚，所有操作写入 `<home>/curator/audit.jsonl`。`serve` 在成功 turn 后 2 分钟空闲时自动审查最近活跃会话。详见 [docs/m3-curator.md](./docs/m3-curator.md)。M3-08 新增 Checkpoint / Rollback：`checkpoint.enabled` 启用后，`write_file`、`patch` 与前台 `terminal` 在实际修改前把 workspace 快照写入 `<home>/checkpoints/<key>/repo.git`；内置排除 `.env*`、私钥/证书/凭据、VCS 元数据与构建缓存，超过 `max_file_bytes` 的文件不记录。`shelton checkpoint list|rollback|rollback-session|audit` 可按 checkpoint 或 session 恢复/删除改动路径，使用符号链接 containment 与原子写，不取 profile 锁，`serve` 运行时也可执行；配额按数量和仓库大小剪枝最旧已关闭记录。详见 [docs/m3-checkpoint.md](./docs/m3-checkpoint.md)。M3-09 完成 M3 集成门禁：`make m3-gate` 构建真实二进制，以回环 TCP `serve` 与 fake docker CLI 演练容器内不可信任务、429 fallback、缓存成本、Dashboard 认证/密钥脱敏、技能导入审计与 SSRF 拒绝、checkpoint 回滚与 SIGINT 退出；压缩估算记录 20040→7887 token（-60.6%）。真实 Docker 集成测试在 CLI/daemon 缺失时 skip，发布前须在带 Docker 的主机复跑；方法与结果见 [docs/m3-gate-report.md](./docs/m3-gate-report.md)。
>
> 架构见 [design.md](./design.md)，执行计划见 [PLAN.md](./PLAN.md)，Claude Code 工作约定见 [CLAUDE.md](./CLAUDE.md)，M1 演示与测试报告见 [docs/m1-demo.md](./docs/m1-demo.md)，M2 serve/attach 用法见 [docs/m2-serve-attach.md](./docs/m2-serve-attach.md)，Telegram gateway 配置、配对与验收见 [docs/m2-telegram-gateway.md](./docs/m2-telegram-gateway.md)，通用 Webhook 配置、签名与回调见 [docs/m2-webhook-gateway.md](./docs/m2-webhook-gateway.md)，Cron 配置、调度语义、CLI/工具与限制见 [docs/m2-cron.md](./docs/m2-cron.md)，子 Agent 工具、隔离、结果回传与取消见 [docs/m2-subagent.md](./docs/m2-subagent.md)，MCP server 配置、环境隔离、审批与限制见 [docs/m2-mcp.md](./docs/m2-mcp.md)，会话检索语法、过滤、游标与限制见 [docs/m2-session-search.md](./docs/m2-session-search.md)，用量/定价/审计/healthz/doctor 见 [docs/m2-observability.md](./docs/m2-observability.md)，MVP demo 与手工验收见 [docs/m2-mvp-demo.md](./docs/m2-mvp-demo.md)，soak 方法、结果与已知问题见 [docs/m2-soak-report.md](./docs/m2-soak-report.md)，Docker 后端配置、加固与限制见 [docs/m3-docker-backend.md](./docs/m3-docker-backend.md)，SSH 后端配置、错误分类与限制见 [docs/m3-ssh-backend.md](./docs/m3-ssh-backend.md)，Anthropic Messages 配置、重放、缓存断点与限制见 [docs/m3-anthropic-adapter.md](./docs/m3-anthropic-adapter.md)，Responses adapter、fallback、熔断、credential pool 与辅助模型路由见 [docs/m3-responses-fallback.md](./docs/m3-responses-fallback.md)。M3-01 新增 Docker 执行后端：`terminal.backend: docker` 为每个运行时（standalone chat/Runtime、每个 cron run、每个子 Agent）创建单个长生命周期加固容器——只读根文件系统、`cap-drop=ALL`、`no-new-privileges`、PID 限制、默认 `--network=none`、workspace bind mount；terminal/process 命令经 `docker exec` 进入容器，文件工具经同一 bind mount 的宿主侧执行并继续使用 `PathGuard` 与原子写。容器后端跳过宿主审批（容器即边界），但硬黑名单仍然生效；退出/取消时 `docker rm -f` 清理容器。真实 Docker 集成测试在 CLI、daemon 或镜像缺失时自动 skip，fake Docker CLI 单元/装配测试始终运行。M3-02 新增 SSH 执行后端：`terminal.backend: ssh` 使用系统 OpenSSH 的 multiplex master 连接远端主机，严格校验主机密钥、固定 BatchMode、支持可选 `known_hosts` 与私钥路径（从不读取或记录私钥内容）；terminal/process 命令经 master 执行，文件工具由远端 POSIX 辅助脚本完成 realpath containment、保护路径检查、有界读取与 `mktemp`+`chmod`+`mv` 原子写，固定退出码映射 `FILE_NOT_FOUND`/`FILE_TOO_LARGE`/`SECURITY`/`TOOL_ERROR`/`UNAVAILABLE`。SSH 后端保留宿主审批与硬黑名单，不转发环境变量；远程主机与本地 prompt/记忆/技能/gateway inbox 分离。真实 SSH 集成测试通过 `SHELTON_SSH_TEST_*` opt-in，缺省 skip。M3 集成门禁的方法、测量结果、验收映射与发布前门禁见 [docs/m3-gate-report.md](./docs/m3-gate-report.md)。M4-01 的跨平台归档、校验和、可选签名、Docker 镜像与 CI 发布流水线见 [docs/release.md](./docs/release.md)，Windows 原生限制与 WSL2 验收见 [docs/windows.md](./docs/windows.md)。M4-02 新增 release 下载/校验安装（`install.sh --version`/`--archive`，严格成员白名单与首次 `doctor`）、`shelton backup`/`shelton restore`（SQLite `VACUUM INTO` 一致性快照、排除 `.env`、恢复前保留 `pre-restore-*`、`--yes` 确认）、systemd/launchd/Docker Compose 部署示例与升级/备份/恢复文档，以及 `make deploy-smoke`（干净 profile 安装、systemd SIGKILL 自动重启、备份恢复）；完整步骤与发布前门禁见 [docs/deploy.md](./docs/deploy.md)。

## 当前能做什么（M0–M4-02）

- `shelton serve`：常驻运行时，持有 profile 锁、SQLite、provider、审批 Broker 与各 session key 的 Actor；默认监听 `<profile>/run/shelton.sock`（目录 `0700`、socket `0600`），也可 `--listen tcp://127.0.0.1:PORT`（仅回环，随机 bearer token 写入 `0600` token 文件）。
- `shelton attach`：只通过本地 API 工作的瘦客户端；支持流式回复、`/help`、`/stop`、`/status`、`/queue [msg]`、`/new`、`/approve`、`/deny`、`/exit` 与 `/<skill> [args]`；断线后指数退避重连，同一 session key 的会话与历史保持。
- 本地 API：`GET /local/health`、`GET /local/events?session=`（SSE）、`POST/GET /local/sessions/{key}/messages`、`GET /local/sessions/{key}`、`POST /local/sessions/{key}/stop|new`、`POST /local/approvals/{id}`；严格 JSON、1 MiB 请求体上限，错误按结构化错误码映射 HTTP 状态。
- Web Dashboard：`shelton serve --listen tcp://127.0.0.1:PORT` 后打开 `http://127.0.0.1:PORT/dashboard/`，粘贴 `<profile>/run/api.token`；支持会话列表/详情与活跃会话 SSE 实时跟随、记忆、技能、cron（确认后暂停/恢复/运行）、用量、审计日志、secret-free 配置视图与健康检查。静态外壳公开但无数据，`/local/dashboard/` 继承 bearer token；token 只存 `sessionStorage`，变更需同源校验与 `confirm=true`，cron 操作写 `dashboard.action` 审计。完整说明见 [docs/m3-dashboard.md](./docs/m3-dashboard.md)。
- Telegram gateway：`gateway.enabled` + `gateway.telegram.enabled` 后由 `serve` 启动长轮询，支持私聊、群组、forum topic、文本与图片/文档/音频/视频；默认拒绝并支持 allowlist 与 DM 配对码。`shelton pairing list|approve|revoke` 在本机管理配对（状态 `<profile>/gateway/pairings.json`，`0600`）。Telegram 命令：`/new`、`/stop`、`/status`、`/queue [msg]`、`/approve`、`/deny`、`/help`、`/<skill> [args]`；`/model`、`/compact`、`/resume` 等仍提示使用 standalone chat。
- Webhook gateway：`gateway.webhook.enabled` 后由 `serve` 在 `listen`（默认 `127.0.0.1:8787`）提供 HMAC-SHA256 签名的 `POST` 路由；`routes` 把路径固定映射到 session key，入站校验时间窗/大小/严格 JSON 并按 `message_id` 幂等去重，出站回复签名 POST 到 `callback_url`（不跟随重定向、失败有界重试）。共享密钥只从 `.env` 读取且至少 16 字节；HMAC 即凭证，webhook 路由绕过用户 allowlist/配对，应仅通过反向代理暴露。
- Cron：`shelton serve` 从 SQLite 调度 cron（五段）/`every`/`at` 任务，原子抢占并推进 next run；同一任务运行中再次到期记 `skipped_overlap`，全局并发默认 2，单次默认超时 30 分钟，错过超过 grace 默认 1 小时记 `missed`。Agent 任务在新 `cron` 会话中运行（无历史），按顺序注入技能并固定 workdir；cron 会话的工具集排除 `cronjob` 与 `memory`，需要审批的命令无头 fail-closed（`approvals.cron_mode=deny` 默认；`allow_safe` 额外放行 `command_allowlist`，硬黑名单始终生效）。脚本任务直接执行且不调用模型。结果写入 run 历史，可按 job 投递 Telegram/Webhook。`cronjob` 工具支持 create/list/show/pause/resume/run/delete/runs；CLI 为 `shelton cron list|show|add|pause|resume|run|runs|delete`（离线管理需先停止 `serve`）。完整用法见 [docs/m2-cron.md](./docs/m2-cron.md)。
- 子 Agent（Delegation）：`delegate_task` 支持 `goal`/`context` 单任务或 `tasks` 批量（≤10），调用立即返回 `batch_id` 与 job handle，不阻塞父对话。进程级 worker pool 默认并发 3；子 Agent 在独立 `subagent` conversation/session 中运行，系统 prompt 含项目上下文但不含 `SOUL.md`，只继承父当轮冻结工具并排除 `delegate_task`、`clarify`、`send_message`、`cronjob`、`code_execution`、`memory`、`skill_manage`；迭代上限默认 50，`delegation.model` 可指定更便宜的模型。子 Agent 拥有独立 local environment/process manager，结束或取消时清理自己的后台进程；审批使用无头策略（默认拒绝需审批命令，`approvals.cron_mode=allow_safe` 可放行 allowlist）。整批完成后按 `task_index` 生成一条完成通知，写入 `subagent_jobs` 并在父会话下一轮开始时原子投递（`delivered_at`）；父上下文只看到摘要，子 Agent 的工具输出不会进入父历史。`/stop`、`/new`、`/resume`、Runtime 中断/关闭会取消对应子批次。完整用法见 [docs/m2-subagent.md](./docs/m2-subagent.md)。
- MCP Client（stdio）：`mcp.servers` 中启用的 server 在启动时执行 `initialize` 与分页 `tools/list`，工具注册为 `mcp__<server>__<tool>`、toolset `mcp:<server>`；`tools.include`/`exclude` 按远程工具名精确过滤，非法名称、未闭合 schema 与命中注入扫描的描述会被跳过。子进程只接收安全基线 + 显式 `env` + `PWD`，不继承 Shelton 的完整环境。每次 `tools/call` 独立超时（默认 60s），崩溃/启动失败按指数退避重启；结果包装为不可信 JSON envelope，二进制不返回模型。交互模式每次调用都需审批；无前端 fail-closed；cron/subagent 默认拒绝，`allow_safe` 只放行 read-only 注解工具。完整用法见 [docs/m2-mcp.md](./docs/m2-mcp.md)。
- 会话检索：`session_search` 工具与 `shelton session search` 可跨会话搜索当前 profile 的原始消息。英文走 FTS5 unicode61，CJK/子串走 trigram，短 CJK 词回退有界 LIKE；输入按字面量加引号（`"短语"`、英文前缀 `term*`），支持 `before`/`after`、`source`、`session_id` 过滤、前后文窗口和 `next_scroll`/`prev_scroll` 双向翻页。结果固定最新优先且不摘要；CLI 离线执行需先停止 `serve` 并持有 profile 锁。完整用法见 [docs/m2-session-search.md](./docs/m2-session-search.md)。
- 用量与成本：每次模型调用（包括压缩摘要）写一行 `usage_events`，同事务更新 `sessions` 聚合。`model.pricing` 可按 model spec 配置每百万 token 的 input/output/cache read/cache write 价格；可计费 input 会扣除缓存 token，成本按 micro-dollar 估算。`shelton usage` 支持 `--today`、`--session`、`--model`、`--since`、`--until` 与 `--json`，以只读方式访问数据库，可在 `serve` 运行时执行。完整用法见 [docs/m2-observability.md](./docs/m2-observability.md)。
- 审计：工具调用与审批写入 `tool_audit`/`approvals`（`tool_audit` 含 `turn_id`/`tool_call_id`，审批至少带 `tool_call_id` 可关联；`approval_id` 为预留字段），同时按 `logging.audit_file` 的目录与文件名前缀追加每日 JSONL（默认 `logs/audit-YYYY-MM-DD.jsonl`，`0600`）。事件覆盖 session/turn、工具、审批、压缩、错误、cron、子 Agent 完成与 gateway 授权拒绝；Detail 再脱敏并截断，写入 best-effort 不阻塞 turn。
- 健康检查与诊断：`GET /healthz` 无需认证，返回 `{status,version,checks[]}`（DB/迁移、profile 锁、gateway、cron、runtime goroutine gauge），仅总体 `error` 返回 503；`shelton doctor` 离线检查 profile 目录、config、`.env` 权限、DB 完整性/schema、迁移、profile 锁、磁盘与可选 `--connectivity` provider 探测，支持 `--json`，退出码 0/1/2，可在 `serve` 运行时执行。
- MVP demo 与 soak：`make mvp-demo` 构建真实二进制，在回环 fake provider/webhook 上跑通 serve、工具、cron、gateway、优雅退出与离线 usage/cron/audit/doctor 校验；`make soak` 运行可配置的常驻 soak（默认 10m；发布门禁用 `SOAK_DURATION=72h`），采样 RSS/goroutine/线程/FD/DB/WAL 与 `/healthz` 并生成 JSON 报告。用法见 [docs/m2-mvp-demo.md](./docs/m2-mvp-demo.md) 与 [docs/m2-soak-report.md](./docs/m2-soak-report.md)。
- M3 集成门禁：`make m3-gate` 用真实二进制、回环 TCP `serve`、fake docker CLI 与脚本化 provider 验证容器内不可信任务、429 fallback、缓存 cost、Dashboard 认证与密钥脱敏、官方技能导入的 lock/verify/审计与回环导入拒绝、checkpoint 回滚和压缩 token 对比；有 Docker CLI/daemon 时额外运行真实容器集成测试，否则打印 SKIP。详见 [docs/m3-gate-report.md](./docs/m3-gate-report.md)。
- `shelton chat`：standalone REPL，读取 stdin，每轮调用模型并落盘。
- `shelton chat -q`：从 stdin 读取全部输入，执行单轮对话后退出，适合脚本/管道。
- `shelton chat --resume <session-id>`：恢复已有会话及其历史。
- 上下文压缩：每次模型调用前按估算/校准 token 预检（默认 50%，输入+输出预计超过 80% 也触发），把中间历史交给辅助模型生成结构化摘要，最后 N 条（默认 20）与工具调用对原样保留；摘要失败使用确定性兜底。压缩原子创建带 `parent_session_id` 的子 session 段、更新 binding、保留旧消息与 FTS，prompt 在 skills 之后注入 `<context_summary>` 背景块。`/compact` 可手动触发；`--resume` 已结束的压缩段会自动跟随到当前 active 子段。
- 微压缩：超过 `context.micro_compact_chars`（默认 50k）或 8k token 的 tool 结果写入 `artifacts/<conversation>/<turn>/<tool_call_id>.txt`，请求中只发送前 2k + 后 2k 与 artifact 路径；持久化历史保持完整。
- 流式输出：assistant 文本增量实时写到 stdout，工具进度与错误写到 stderr；端点不支持 SSE 时按普通 JSON 处理，流在输出文本前失败时自动回退一次非流式请求。
- 交互命令：`/help`、`/new`（别名 `/reset`）、`/stop`、`/status`、`/model [name]`、`/queue [msg]`、`/approve [id] [once|session|always|confirm]`、`/deny [id]`、`/skills [reload]`、`/memory`、`/compact`、`/resume <id>`、`/exit`（别名 `/quit`）、`/<skill> [args]`。命令注册表集中定义别名、唯一前缀与运行策略：`/status`、`/stop`、审批响应等在运行中可用；`/model`、`/compact`、`/resume` 仅在空闲时可用；`/new` 会取消当前 turn 并新建会话。未知命令先尝试同名技能，仍无匹配则只提示、不调用模型。Ctrl-C 取消当前 turn 并以退出码 130 退出。TTY 输入下 REPL 基于 SessionActor 异步运行；管道/脚本输入保持顺序执行，避免改变脚本输出。
- 工具调用：Agent 每轮携带冻结的工具 schema（`terminal`/`process`/`read_file`/`write_file`/`patch`/`search_files`/`memory`/`skills_list`/`skill_view`/`skill_manage`），执行 assistant `tool_calls` 后把结果回传模型继续推理，直到得到最终回答。同一 assistant 消息的多个调用并行执行（默认及上限 8），批内含 interactive 工具时整批串行；tool result 按原始调用顺序分配 id 与落盘。assistant tool-call 消息先持久化，取消时已完成结果和未完成调用的结构化 `CANCELED` 结果仍会落盘，不会写入部分 assistant 文本。
- 工具结果统一处理：所有结果经脱敏；超过结果上限（默认 50k rune）的输出按 turn scope 原子写入 `artifacts/<conversation>/<turn>/<tool_call_id>.txt`（`0600`，路径组件净化并限制在 artifacts 根内），模型只看到头尾预览与 artifact 路径；artifact 写失败时退化为确定性截断；空错误结果结构化为 `is_error`。
- `shelton config check`：校验配置、home/profile 解析与 provider 配置（不联网，不校验密钥有效性）。
- 每个 profile 持有运行时锁，防止同一 profile 同时启动两个 runtime；崩溃退出后锁由内核自动释放，死 Unix socket 会在下次启动时清理。
- 崩溃恢复：turn 开始时在 `state_meta` 写运行标记，结束时清除；启动时 checkpoint WAL、`quick_check`，把上次异常退出时仍在运行的会话段标记 `interrupted`，再次访问或 `--resume` 时以原 session id 重开并保留历史。正常运行退出/重启保持 active 会话不变。
- 工具基础设施：本地 `Environment` 带进程组清理、超时、cwd 与 env 白名单；`terminal` 支持前台/后台命令；`process` 支持 list/poll/wait/log/kill 与有界后台输出；`read_file`/`write_file`/`patch`/`search_files` 通过 workspace 路径守卫限制越界、符号链接逃逸与敏感路径，写入使用临时文件 + rename。workspace 由 `agent.workspace` 指定。`terminal.backend` 支持 `local`（默认）、`docker` 与 `ssh`：Docker 后端复用同一套文件工具与 `PathGuard`，命令经加固容器的 `docker exec` 执行；SSH 后端通过系统 OpenSSH multiplex 在远端执行命令，并用远端脚本实现有界文件读写、路径 containment 与原子写。
- 审批引擎：硬黑名单在 `off` 模式、allowlist 和容器后端下仍拒绝；`terminal` 在启动前台或后台进程前执行分类与授权。Broker 支持 `once`/`session`/`always`/`deny`，超时或取消默认拒绝，`session` 授权只在当前会话、当前命令+cwd 生效，`always` 需要第二次显式确认。交互式非 one-shot CLI 会注入审批前端：危险命令在 stderr 显示审批 id 与命令，`/approve`/`/deny` 直接调用 Broker，等待审批期间 REPL 仍可执行 `/status` 等旁路命令；`/approve <id> always` 后还需 `/approve <id> confirm`。管道/`-q` 模式没有交互前端，需要审批的命令保持 fail-closed 返回 `APPROVAL_REQUIRED`；硬黑名单始终拒绝。
- 分层系统 prompt：identity/SOUL、operating rules、memory snapshot、skills 占位、project context、tool guidance、model guidance、transient，按固定顺序渲染；profile 的 `SOUL.md` 只在 home 内加载；项目上下文从 workspace 向上定位 git 根，按 `.shelton.md` > `.hermes.md` > `AGENTS.md` > `CLAUDE.md` > `.cursorrules` > `.cursor/rules/*.mdc` 只加载根级文件。
- 有界文件记忆：`memories/MEMORY.md`（默认 2,200 字符）与 `memories/USER.md`（默认 1,375 字符）按 Unicode code point 计数，条目以单独一行 `§` 分隔，支持多行条目；`add` 拒绝完全重复，`replace`/`remove` 要求唯一子串匹配，超限错误返回当前条目与实时用量。写入使用按目录共享的进程内锁、临时文件 + fsync + rename 和 `0600` 权限；新会话注入带百分比用量的冻结快照，会话中修改立即落盘但当前 prompt 不更新。
- 记忆安全：加载和写入前都经过注入扫描（中英文指令覆盖、系统 prompt 泄漏、隐藏/隐瞒、凭据访问/外传、隐藏 HTML、不可见/双向 Unicode），并额外拒绝私钥、常见 API key、凭据赋值、`authorized_keys`/cron 持久化等内容；命中即拒绝且错误不返回原文。
- `memory` 工具：toolset 为 `memory`，支持 `add`/`replace`/`remove`，没有 `read` 操作；每个成功或可恢复错误响应都包含 `usage` 与当前 `entries`。cron、subagent 与 readonly 预设排除该工具，避免后台任务/只读场景写共享记忆。
- Skills 渐进披露：从 `skills/` 与 `skills.external_dirs` 递归扫描 `SKILL.md`（深度 4，跳过隐藏/符号链接目录，主目录覆盖同名外部技能），解析 YAML frontmatter 的 name/description/version/platforms/tags/category/requires/fallback/config；按平台和当前工具可用性过滤后，以类别+名称排序生成受 `skills.index_token_budget`（默认 3000 token）约束的 L0 索引，超出时截断并提示调用 `skills_list`。技能正文只在 `skill_view` 或斜杠命令时进入对话。
- Skills 查看与自建：`skills_list`（实时 L1 列表）、`skill_view(name[,path])`（L2 正文或 `references/`/`templates/`/`scripts/`/`examples/`/`assets/` 下的 L3 文件）、`skill_manage`（create/patch/edit/delete/write_file/remove_file，toolset 均为 `skills`）均可从 chat 调用。patch 要求 `old_string` 唯一匹配；写入校验名称、类别、UTF-8/二进制、路径与符号链接逃逸，使用 `0600` 原子写；外部目录只读；subagent 与 readonly 预设排除 `skill_manage`。
- Skills Hub 导入：`shelton skills install <source>` 支持 `https://…/SKILL.md`、`github:owner/repo/path[@ref]`、`owner/repo/path[@ref]`、GitHub `tree`/`blob` URL 与 `official/<name>`。导入先写审计并进入 `skills/.hub/quarantine`，下载/解包受大小与条目上限约束；只复制正文显式引用的支持文件，拒绝穿越/符号链接/绝对路径；每个文件经过注入/凭据/隐藏字符扫描，失败保留 quarantine 供检查。成功安装后写入 `skills/.hub/lock.json`（每文件 SHA256 + 确定性 tree hash + 扫描器版本），`shelton skills verify` 检测 missing/extra/modified，`shelton skills lock` 查看当前记录，审计为 append-only JSONL。`--force` 只能替换本地同名技能；外部只读目录冲突始终拒绝。
- Bundles：`skill-bundles/<slug>.yaml` 用 `skills:` 列出多个技能，可选 `instruction`/`description`；`/<bundle> [args]` 展开为一条包含 bundle 指令、各技能正文、缺失技能提示与用户参数的 user 消息。bundle 优先于同名技能，缺失技能跳过；展开不改变 system prompt，因此不会破坏 prompt cache。`shelton skills bundle list|show|create|delete` 管理（create 使用 `--skill`、`--description`、`--instruction`、`--force`）。
- 技能使用与 Curator：`skill_view`、`/<skill>` 与 bundle 加载记录调用次数、失败数与估算 token；`shelton curator status` 展示统计，`review` 生成记忆容量/过期技能/高失败率建议，可选 `auxiliary.curator` 审查最近会话。建议默认只生成 pending：`apply` 才修改 `MEMORY.md`/`USER.md`，`dismiss` 忽略，`rollback` 用应用前快照恢复；`memory.auto_curate` 仅自动应用 ≤500 rune 的 `memory_add`，从不替换/删除用户内容。`serve` 在成功 turn 后 2 分钟空闲审查，`audit.jsonl` 可追溯。
- Checkpoint / Rollback：`checkpoint.enabled` 启用后，`write_file`、`patch` 与前台 `terminal` 在审批通过、实际执行前把 workspace 快照写入独立 bare shadow git（`<home>/checkpoints/<workspace-key>/`，不触碰项目 `.git`）。内置排除 `.env*`、私钥/证书/凭据、`.ssh`/`.gnupg`、VCS 元数据、依赖/构建/缓存目录与 `.shelton-*` 临时文件；超过 `max_file_bytes` 的文件跳过且永不成为回滚目标。`shelton checkpoint list` 查看记录，`rollback <id>` 恢复一次操作改动的路径（新建文件会被删除），`rollback-session <session-id>` 恢复到该 session 最早快照，`--path` 可限定文件；开放式记录（进程中断）必须显式 `--path`。回滚使用符号链接 containment、拒绝目录替换、原子写并保留权限位；配额按 `max_checkpoints` 与 `max_repo_bytes` 剪枝最旧已关闭记录并 `git gc`。CLI 不取 profile 锁，`serve` 运行时可用；审计写入 `audit.jsonl`。`terminal.backend=ssh` 时不可启用。详见 [docs/m3-checkpoint.md](./docs/m3-checkpoint.md)。
- 斜杠技能：`/<skill> [args]` 在交互与 `-q` 模式下把技能正文包在 `<skill>` 块中作为 user 消息发送，并附用户参数；system prompt 字节不变，因此不破坏前缀缓存。新建技能在下一个新会话的索引中可见；当前会话的 L0 快照保持不变。
- Prompt 安全与稳定性：上下文文件经路径守卫限制在项目根内并拒绝敏感路径/非普通文件；2 MiB 上限、UTF-8/BOM/CRLF 规范化、20k 字符截断（头 70% + 尾 20%）；注入扫描命中即拒绝；`PromptSnapshot` 记录 block 顺序、内容哈希、工具 schema 哈希与模型元数据，每会话冻结并持久化到现有 `sessions.prompt_snapshot` 列，`--resume` 在模型兼容时复用。

目前实现三个 provider adapter：`openai_chat`（OpenAI Chat Completions 兼容）、`openai_responses`（OpenAI Responses API）与 `anthropic_messages`（Anthropic Messages API），都支持 SSE 流式、端点返回普通 JSON 时降级，以及流式失败且尚无可见输出时重试非流式请求。`anthropic_messages` 支持 system blocks、`tool_use`/`tool_result`、thinking/redacted_thinking 签名重放、最多 3 个显式 `cache_control` 断点（API 上限 4；`cache_ttl` 可选 `5m`/`1h`）与 Anthropic cache usage 归一化。`openai_responses` 支持 input items、`function_call`/`function_call_output`、message/function_call item id 保留与 `prompt_cache_key`。`model.fallbacks` 提供带熔断的 fallback 链，`providers.<name>.api_key_env` 列表提供多 key 轮换与冷却，`auxiliary.<task>` 可把压缩摘要路由到独立模型。

## 要求

- Go 1.25+
- 构建不要求 CGO（`CGO_ENABLED=0`）
- `go test -race` 需要可用的 C 工具链
- `make release` 需要 GNU tar、gzip、sha256sum，以及 `zip` 或 `python3`（Windows 归档）；Docker 镜像需要 `docker`

## 安装与常驻部署

从 release 下载并校验安装（无需源码 checkout）：

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version v1.0.0
```

或从本地 checkout/归档安装：

```bash
bash install.sh
bash install.sh --archive dist/shelton_v1.0.0_linux_amd64.tar.gz
bash install.sh --home /srv/shelton --bin-dir /usr/local/bin
```

脚本行为：

- 下载模式从 release 获取归档与 `SHA256SUMS`，校验 SHA-256 后用严格成员白名单解包；
- 默认执行 `make build`，也可以 `--no-build` 使用已有的 `bin/shelton`，或 `--binary` 安装预构建二进制；
- 创建 profile、`logs`、`run`、`memories`、`skills`、`artifacts`、`checkpoints` 等目录（`0700`），并写入 `config.yaml`、`.env`（`0600`）；
- **不覆盖**已有的 `config.yaml` 或 `.env`，重复执行是安全的；
- 安装后运行 `shelton version`、`config check` 和首次 `doctor`；不会自动启动常驻服务。

常驻部署提供：

- `deploy/systemd/shelton.service`（Linux 用户服务，崩溃自动重启，配合 linger 开机启动）；
- `deploy/launchd/com.shelton.agent.plist`（macOS LaunchAgent）；
- `deploy/docker-compose.yml`（distroless 镜像、只读根文件系统、tmpfs、非 root）；
- `shelton backup` / `shelton restore` 与升级/恢复步骤。

完整安装、升级、备份、恢复和故障处理见 [docs/deploy.md](./docs/deploy.md)；部署冒烟：

```bash
make deploy-smoke   # 干净 profile 安装 + doctor + systemd SIGKILL 重启 + 备份/恢复
```

## 跨平台发布构建

```bash
make release          # 或 bash scripts/release.sh
cd dist && sha256sum -c SHA256SUMS
```

产物覆盖 Linux/macOS amd64+arm64 与 Windows amd64，`CGO_ENABLED=0`，归档内二进制
通过 `-ldflags` 注入 version/commit/date；`shelton version` 可查看。可选
`make release-sign`（GPG 分离签名）与 `make docker`（distroless 镜像）。
`.github/workflows/release.yml` 在 `v*` tag 上构建五个归档、上传 GitHub Release
并推送 GHCR 镜像；CI 另有 Ubuntu/macOS/Windows 三平台的版本与最小对话冒烟。

完整说明见 [docs/release.md](./docs/release.md)；Windows 原生限制、WSL2 推荐用法
与验收步骤见 [docs/windows.md](./docs/windows.md)。

## 快速开始（约 5 分钟）

### 1. 构建

```bash
make build
./bin/shelton version

# 或安装到 $(go env GOBIN)/shelton
go install ./cmd/shelton
```

### 2. 创建 home 与配置

```bash
export SHELTON_HOME=~/.shelton
mkdir -p "$SHELTON_HOME"
cp config.example.yaml "$SHELTON_HOME/config.yaml"
cp .env.example "$SHELTON_HOME/.env"
chmod 600 "$SHELTON_HOME/.env"
```

`config.example.yaml` 默认使用 OpenRouter。编辑 `$SHELTON_HOME/.env` 填入：

```bash
OPENROUTER_API_KEY=你的密钥
```

也可以直接使用任意 OpenAI-compatible 端点。例如把 `config.yaml` 的 `model` 和 `providers` 替换为：

```yaml
config_version: 1
model:
  default: local/gpt-4o-mini
  max_output_tokens: 4096
providers:
  local:
    type: openai_chat
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
logging:
  level: info
  format: text
  file: "${SHELTON_HOME}/logs/shelton.log"
```

并在 `.env` 中写入 `OPENAI_API_KEY=...`。本地端点如果不需要密钥，可以省略 `api_key_env`。

Anthropic 原生 Messages API（流式 SSE、工具调用与 thinking 签名重放）：

```yaml
config_version: 1
model:
  default: anthropic/claude-sonnet-5-5
  max_output_tokens: 8192
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
    # 可选：显式 prompt cache 生命周期，默认 5m
    # cache_ttl: 1h
```

在 `.env` 中写入 `ANTHROPIC_API_KEY=...`。`base_url` 可以指向 `https://api.anthropic.com`、以 `/v1` 结尾的代理地址，或已经包含 `/v1/messages` 的完整端点。

OpenAI Responses API（item id 保留、fallback 与多 key 池）：

```yaml
config_version: 1
model:
  default: openai/gpt-5.1
  max_output_tokens: 8192
  fallbacks:
    - openrouter/anthropic/claude-sonnet-4.6
providers:
  openai:
    type: openai_responses
    base_url: https://api.openai.com/v1
    api_key_env: [OPENAI_API_KEY, OPENAI_API_KEY_BACKUP]
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
```

多 key 仅在 401/403/429 时轮换并冷却 60 秒；5xx/超时交给 fallback 链。配置 `auxiliary.compression.model` 可让压缩摘要使用独立模型与 fallback，详见 [docs/m3-responses-fallback.md](./docs/m3-responses-fallback.md)。

检查配置：

```bash
./bin/shelton config check
```

### 3. 首次对话

```bash
./bin/shelton chat
```

启动后会显示 profile、home、model 和 session id。直接输入内容即可对话：

```text
Shelton dev (standalone)
profile: default
home:    /home/you/.shelton
model:   openrouter/anthropic/claude-sonnet-4.6
session: sess-...
Type /help for commands, /exit to quit.
> 你好，请用三句话介绍你自己。
...
```

`/exit` 退出。记下 session id，之后恢复会话：

```bash
./bin/shelton chat --resume sess-...
```

单轮模式：

```bash
printf '用一句话解释 goroutine。\n' | ./bin/shelton chat -q
```

`-q` 模式下 assistant 文本写到 stdout，session id 和 usage 提示写到 stderr，方便脚本使用。

### 4. 添加技能

在 `$SHELTON_HOME/skills/` 下创建 `<category>/<name>/SKILL.md`：

```bash
mkdir -p "$SHELTON_HOME/skills/review/check"
cat > "$SHELTON_HOME/skills/review/check/SKILL.md" <<'EOF'
---
name: check
description: Review a change for correctness
metadata:
  shelton:
    category: review
---
# Check
## When to Use
Use when reviewing a diff.
## Procedure
1. Read the diff.
2. Run the tests.
EOF
```

下一个新会话会在 system prompt 索引中看到 `check`，也可以直接调用：

```bash
printf '/check auth changes\n' | ./bin/shelton chat -q
```

技能正文作为 user 消息进入对话，system prompt 不变。

也可以从 Hub 安装（官方 starter、GitHub 子目录或单个 HTTPS `SKILL.md`）：

```bash
./bin/shelton skills install official/skill-authoring
./bin/shelton skills install github:owner/repo/skills/check@v1
./bin/shelton skills list
./bin/shelton skills verify
```

再把多个技能组合成 bundle，用一条命令调用：

```bash
./bin/shelton skills bundle create review --skill check --skill skill-authoring \
  --instruction "Review the change for correctness and minimal scope."
printf '/review auth changes\n' | ./bin/shelton chat -q
```

导入的来源、扫描、lock 与审计语义见 [docs/m3-skills-hub.md](./docs/m3-skills-hub.md)。

审查技能用量与记忆容量，按需确认建议：

```bash
./bin/shelton curator status
./bin/shelton curator review                 # 确定性建议
./bin/shelton curator review --session <id>  # 配置 auxiliary.curator 后追加模型审查
./bin/shelton curator suggestions
./bin/shelton curator apply cur_<id>
./bin/shelton curator rollback cur_<id>
./bin/shelton curator audit --limit 20
```

Curator 状态在 `<home>/curator/`，建议默认不自动应用；完整语义见 [docs/m3-curator.md](./docs/m3-curator.md)。

查看并回滚工作区快照（需配置 `checkpoint.enabled: true`）：

```bash
./bin/shelton checkpoint list --limit 20
./bin/shelton checkpoint rollback <checkpoint-id>
./bin/shelton checkpoint rollback <checkpoint-id> --path src/main.go
./bin/shelton checkpoint rollback-session <session-id>
./bin/shelton checkpoint audit --limit 50
```

Checkpoint 状态在 `<home>/checkpoints/`，不取 profile 锁；完整语义见 [docs/m3-checkpoint.md](./docs/m3-checkpoint.md)。

### 5. 常驻运行时与 attach

先在一个终端启动运行时（前台运行，Ctrl-C 优雅退出）：

```bash
./bin/shelton serve
```

默认使用 `<profile>/run/shelton.sock`；同名 profile 只能有一个 serve。然后另开一个终端附着：

```bash
./bin/shelton attach
```

`attach` 默认 session key 为 `cli:local:default`，可用 `--session cli:local:<user>` 区分不同本地用户；退出 attach 不会结束运行时，再次 attach 会回到同一会话。需要让其他本地进程按 URL 访问时，可改用仅回环的 TCP：

```bash
# 终端 1：监听 127.0.0.1，token 默认写到 <profile>/run/api.token（0600）
./bin/shelton serve --listen tcp://127.0.0.1:7788

# 终端 2：默认读取同一个 token 文件
./bin/shelton attach --server http://127.0.0.1:7788
```

TCP 只接受 `127.0.0.1`/`::1`/`localhost`；token 不会打印到日志或终端，请通过 `0600` 文件共享。`shelton chat` 仍是 standalone 模式（自己的进程内 runtime），不需要 serve；本地 API 只由 `serve` 提供。

浏览器打开 `http://127.0.0.1:7788/dashboard/`，在 Token 对话框粘贴 `<profile>/run/api.token` 的内容即可进入 Dashboard。token 只保存在当前标签页的 `sessionStorage`，关闭标签页后清除；页面不会显示或回写 token。Unix socket 模式也挂载 Dashboard，但浏览器不能直接连接 Unix socket，需要浏览器访问时请使用回环 TCP。详见 [docs/m3-dashboard.md](./docs/m3-dashboard.md)。

### 6. Telegram gateway

在 profile 的 `.env` 中设置 `TELEGRAM_BOT_TOKEN`，然后在 `config.yaml` 启用：

```yaml
gateway:
  enabled: true
  default_deny: true
  pairing:
    enabled: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users: []
    group_require_mention: true
```

启动 `./bin/shelton serve` 后，Telegram 私聊/群组消息会进入同一常驻运行时。未授权私聊会返回配对码，管理员在本机执行：

```bash
./bin/shelton pairing list
./bin/shelton pairing approve telegram <code>
./bin/shelton pairing revoke telegram <user-id>
```

配对码 1 小时过期、每用户 10 分钟限流、每平台最多 3 个 pending、5 次错误锁定 1 小时；配对状态文件为 `0600`，`pairing list` 不显示码。群组默认只响应 @bot 和斜杠命令；未知群组消息静默丢弃。完整配置、命令、投递与安全说明见 [docs/m2-telegram-gateway.md](./docs/m2-telegram-gateway.md)。

### 7. Webhook gateway

在 profile 的 `.env` 中设置至少 16 字节的 `WEBHOOK_SECRET`，然后在 `config.yaml` 启用：

```yaml
gateway:
  enabled: true
  webhook:
    enabled: true
    listen: 127.0.0.1:8787
    shared_secret_env: WEBHOOK_SECRET
    routes:
      - path: /hooks/ci
        chat_id: ci
        chat_type: group
        callback_url: https://ci.example.com/shelton/callback
```

启动 `./bin/shelton serve` 后，外部系统用以下签名发送消息：

```bash
TS=$(date +%s)
BODY='{"message_id":"evt-1","text":"build failed"}'
SIG=$(printf '%s\n%s\n%s' "$TS" "/hooks/ci" "$BODY" \
  | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" -hex | awk '{print $NF}')
curl -sS http://127.0.0.1:8787/hooks/ci \
  -H 'Content-Type: application/json' \
  -H "X-Shelton-Timestamp: $TS" \
  -H "X-Shelton-Signature: sha256=$SIG" \
  --data-binary "$BODY"
```

- 时间戳必须落在 ±5 分钟内；请求体上限 64 KiB；严格 JSON；同一 route 的同一 `message_id` 在 10 分钟内只投递一次。
- 回复会签名 POST 到 `callback_url`，签名算法相同（`timestamp\nrequest-uri\nbody`）；不跟随重定向，429/408/5xx 由 `Delivery` 有界重试（默认 3 次）。
- HMAC 通过即视为受信任集成，webhook 路由**不使用**用户 allowlist/配对；共享密钥只从 `.env` 读取，应只监听回环地址并通过反向代理提供 TLS。
- 不支持附件、编辑、typing 或 Markdown。完整配置、签名算法、状态码与安全说明见 [docs/m2-webhook-gateway.md](./docs/m2-webhook-gateway.md)。

## 演示与验收（M0–M2-10）

自动化的可重复演示（不需要真实密钥）：

```bash
# M0：真实 CLI 子进程 + 临时 home + fake OpenAI endpoint 的 chat/exit/resume E2E
go test ./cmd/shelton -run TestChatCLIEndToEndWithTemporaryHome -v

# M1：读取项目 → 运行检查 → 修复 → 写记忆 → 建技能 → 重启复用 + 安全回归
go test ./internal/app -run 'TestM1' -count=1 -v

# M2-01：真实 serve + attach 走 Unix socket 对话、/status、/new、断线重连与运行时重启恢复
go test ./internal/app -run 'TestServeAttach|TestAttachReconnects|TestRuntime|TestTCPEndpoint|TestWriteTokenFile|TestSocketPath' -count=1 -v

# M2-01：local API 路由、认证、错误映射、SSE 与客户端
go test ./internal/localapi ./internal/session -count=1 -v

# M2-02：真实二进制 kill -9 崩溃恢复、并发启动拒绝、WAL/死 socket 清理
go test ./cmd/shelton -run TestServeCrashRecoveryAfterKill9 -count=1 -v

# M2-02：store 启动恢复/WAL、Chat 与 Runtime 的 interrupted 重开、turn 标记
go test ./internal/store/sqlite ./internal/app -run 'TestMarkAndClearTurnRunning|TestRecover|TestReactivate|TestCheckpoint|TestChatRecoversInterruptedResume|TestRuntimeStartupRecovery|TestTurnStateSink' -count=1 -v

# M2-03：Telegram 规范化/授权/配对/命令/分片/媒体/重试与 token 脱敏
go test ./internal/gateway/... -count=1 -v
go test -race ./internal/gateway/... -count=1

# M2-03：pairing CLI（临时 home，不接触真实 ~/.shelton）
go test ./cmd/shelton -run TestRunPairing -count=1 -v

# M2-04：webhook 签名/时间窗/重放/大小限制/回调签名与有界重试
go test ./internal/gateway/platform/webhook -count=1 -v
go test -race ./internal/gateway/platform/webhook ./internal/app ./internal/config -count=1

# M2-04：应用装配（缺密钥只报环境变量名、router 启动/停止）
go test ./internal/app -run 'TestStartGateway|TestStartWebhook|TestWebhookRoutes' -count=1 -v

# M2-05：schedule/engine/service、store claim/恢复、headless 审批、cronjob 工具、执行器与 CLI
go test ./internal/cron -count=1 -v
go test ./internal/store/sqlite -run 'Cron|RecoverMarksInterruptedCron' -count=1 -v
go test ./internal/tool/builtin/cronjob ./internal/approval -count=1 -v
go test ./internal/app ./cmd/shelton -run 'Cron' -count=1 -v
go test -race ./internal/cron ./internal/app ./internal/store/sqlite -count=1

# M2-06：manager 并发/顺序/取消、store 原子生命周期、delegate 工具、Chat 隔离投递与 /stop 无孤儿进程
go test ./internal/subagent ./internal/tool/builtin/delegate -count=1 -v
go test ./internal/store/sqlite -run 'Subagent|Recover' -count=1 -v
go test ./internal/app -run 'Subagent|Delegat|Child' -count=1 -v
go test -race ./internal/subagent ./internal/tool/builtin/delegate ./internal/app -count=1

# M2-07：stdio MCP 发现/分页/过滤、崩溃恢复、超时、env 隔离、审批与结果截断
go test ./internal/mcp/... -count=1 -v
go test ./internal/approval -run RequestTool -count=1 -v
go test ./internal/app -run MCP -count=1 -v
go test -race ./internal/mcp ./internal/approval ./internal/app -count=1

# M2-08：FTS/trigram/LIKE 路由、CJK 与特殊字符、过滤、上下文、双向游标、工具与 CLI/profile 隔离
go test ./internal/store/sqlite -run SearchSessionMessages -count=1 -v
go test ./internal/tool/builtin/sessionsearch -count=1 -v
go test ./cmd/shelton -run Session -count=1 -v
go test ./internal/app -run 'CronExecutorBuildTools|InheritedSubagentTools' -count=1 -v
go test -race ./internal/store/sqlite ./internal/tool/builtin/sessionsearch ./cmd/shelton -count=1

# M2-09：usage 聚合/过滤、审计 JSONL/审批 upsert、Runner 用量与工具审计、pricing、doctor、healthz、CLI
go test ./internal/store/sqlite -run 'Usage|ToolAudit|Approval|Inspect' -count=1 -v
go test ./internal/agent -run 'Usage|Audit' -count=1 -v
go test ./internal/app -run 'Audit|Usage|Doctor|Health' -count=1 -v
go test ./cmd/shelton -run 'Usage|Doctor' -count=1 -v
go test ./internal/provider -run Pricing -count=1 -v
go test -race ./internal/store/sqlite ./internal/agent ./internal/app ./cmd/shelton -count=1

# M2-10：真实二进制 MVP demo（serve + 工具 + cron + 签名 webhook + usage/audit/doctor）
make mvp-demo

# M3-09：M3 集成门禁（容器内任务、fallback、缓存成本、Dashboard、技能导入、checkpoint、压缩估算）
make m3-gate

# M2-10：opt-in soak（真实 serve + 多会话 + cron；脚本默认 72h，make 默认 10m）
SHELTON_SOAK_DURATION=15s SHELTON_SOAK_INTERVAL=1s SHELTON_SOAK_WORKERS=2 \
  SHELTON_SOAK_REPORT=/tmp/shelton-soak-15s.json \
  go test ./cmd/shelton -run '^TestM2ServeSoak$' -count=1 -v -timeout 5m

# 发布门禁（需要很长的机器时间；报告写入 SOAK_REPORT）
make soak SOAK_DURATION=72h SOAK_INTERVAL=5s SOAK_WORKERS=2 \
  SOAK_REPORT=/var/tmp/shelton-soak-72h.json
```

M1 演示与测试报告见 [docs/m1-demo.md](./docs/m1-demo.md)，M2 serve/attach 用法、本地 API、崩溃恢复与安全说明见 [docs/m2-serve-attach.md](./docs/m2-serve-attach.md)，Telegram gateway 见 [docs/m2-telegram-gateway.md](./docs/m2-telegram-gateway.md)，Webhook gateway 见 [docs/m2-webhook-gateway.md](./docs/m2-webhook-gateway.md)，Cron 见 [docs/m2-cron.md](./docs/m2-cron.md)，子 Agent 见 [docs/m2-subagent.md](./docs/m2-subagent.md)，MCP 见 [docs/m2-mcp.md](./docs/m2-mcp.md)，会话检索见 [docs/m2-session-search.md](./docs/m2-session-search.md)，用量/价格/审计/healthz/doctor 见 [docs/m2-observability.md](./docs/m2-observability.md)，MVP demo 与 Telegram 手工清单见 [docs/m2-mvp-demo.md](./docs/m2-mvp-demo.md)，soak 方法、结果与已知问题见 [docs/m2-soak-report.md](./docs/m2-soak-report.md)，M3 集成门禁的方法、测量结果与发布前门禁见 [docs/m3-gate-report.md](./docs/m3-gate-report.md)。

M1-03 至 M1-12 的执行环境、文件工具、路径安全、审批引擎、prompt 组装、文件记忆、技能系统、上下文压缩、SessionActor、工具循环与命令系统由包内测试覆盖（使用真实本地 shell、临时 workspace 与临时 home，不访问真实模型或用户目录）：

```bash
go test ./internal/prompt ./internal/security ./internal/memory ./internal/skill ./internal/ctxmgr ./internal/store/sqlite ./internal/session ./internal/agent ./internal/env/... ./internal/tool/... ./internal/approval -v
```

Prompt 测试覆盖基础/完整分层 golden、字节稳定性、上下文文件优先级与 git 根发现、SOUL 加载、截断标记与 rune 边界、符号链接逃逸/敏感路径/超限文件拒绝、注入内容拒绝且不泄漏原文，以及 snapshot 编解码和 runner 的会话冻结/resume 复用。注入测试覆盖中英文指令覆盖、系统 prompt 泄漏、隐藏指令、凭据读取/外传、隐藏 HTML 与不可见/双向 Unicode。记忆测试额外覆盖 rune 上限、重复/多匹配/超限错误携带状态、多行与 BOM/CRLF、原子覆盖与 `0600`、跨 Manager 并发、恶意内容拒绝、快照格式、重启可见性与新会话注入/resume 冻结。

文件与路径安全测试覆盖 `../`、绝对越界、符号链接目录逃逸、悬空链接、受保护路径、FIFO、二进制/非 UTF-8 文件、输出预算，以及并发读者下的写入原子性。审批测试覆盖 `rm -rf /` 变体、fork 炸弹、块设备写入、嵌套解释器、`curl|sh`、`off` 模式下的硬黑名单、审批超时、`session` 隔离、`always` 二次确认，以及 `terminal` 拒绝后不启动前台/后台进程。

Anthropic adapter 测试覆盖 golden 多轮请求（thinking/redacted 顺序、tool_result 合并、system/tool/历史尾部 3 个缓存断点与 `1h` TTL）、工具结果 `is_error`、base64/URL 图片与本地路径拒绝、响应解析（thinking 签名持久化、redacted payload、cache usage 明细）、SSE 契约 fixture（签名/文本/工具参数增量、usage 合并、`message_stop`）、未知/错位事件与截断流的契约错误、错误事件可重试分类、HTTP 状态/上下文超限/密钥回显脱敏、端点/请求头/非流式降级/可见输出后不重试/取消，以及 factory 注册与 `cache_ttl` 配置校验。Responses/fallback 测试覆盖 input item 与 function_call 映射、item id 持久化与回放、图片 URL/data URI/本地路径拒绝、SSE 增量与终态组装、非流式降级、可回退错误表、流中失败前后可见输出、熔断跳过、MaxTokens 收敛、多 key 轮换与冷却、密钥不泄漏、`SetFallbacks`/`ResolveChain` 校验，以及辅助压缩目标的主 provider 零调用与 usage/成本归属。

技能测试覆盖 frontmatter 解析与非法名称/类别/条件/恶意内容拒绝、平台与工具条件过滤、索引预算截断、本地/外部目录优先级、正文与支持文件读取、`../`/绝对路径/符号链接逃逸拒绝、全部 manage 动作与外部只读、原子写权限、跨 Manager 并发写、工具结构化错误，以及 Runner 快照冻结和 `app.Chat` 的索引注入/斜杠命令/system prompt 不变/新技能下一会话可见。

上下文压缩测试覆盖 token 估算与 usage 校准限幅、preflight 50%/80% 触发、保护尾部从 user 边界开始且不拆 tool 对、单一超长 turn 空计划、摘要请求结构与注入/失败降级、确定性兜底内容与敏感片段替换、`CompactSession` 原子血缘/binding/计数/回滚、trigram 与短查询 FTS 检索旧消息、微压缩 artifact 内容/`0600`/路径净化/头尾预览/持久化全文不变、压缩后继续对话、子段 prompt 快照 resume、`/compact` 手动压缩与 no-op、`--resume` 跟随 active 子段，以及 `context.compressed` 事件。

SessionActor 与工具循环测试覆盖状态机（idle/running/compressing/closing）、有界 mailbox、中断取消当前 turn 并把新消息排队、queue 模式不取消、`SubmitQueued` 显式排队、仅 idle 可 compact、关闭取消并拒绝新消息、并发 submit/interrupt 的 race 检查；工具定义下发与 assistant tool-call 持久化、同批并行上限、interactive 整批串行、逆序完成后仍按原始调用顺序落盘、取消后无部分 assistant 且完成/未完成 tool result 均完整、大输出 artifact（内容、`0600`、路径净化、头尾预览、写失败退化截断）、结果脱敏与空错误结构化；CLI 覆盖 `/stop` 不产生迟到的 assistant、`/queue <msg>` 在当前 turn 之后运行，以及真实 chat 工具调用 E2E（`read_file` 结果回传模型）。命令系统测试覆盖精确名/别名/大小写/唯一前缀/歧义/未知/参数保留，审批等待期间 `/status` 可见待审批且 `/model` 被拒，`/approve` 后命令执行与 `/deny` 后命令不执行，异步 `/new` 取消运行中 turn 并切换 session，`/model` 切换后的请求模型，`/skills reload` 前后 system prompt 的技能索引变化，`/resume` 后继续同一 session 历史，以及顺序 REPL 的 `/status`、`/memory`、`/skills` 输出。

常驻运行时与本地 API 测试覆盖 health、SSE 帧格式与心跳、严格 JSON/未知字段与超限请求拒绝、结构化错误码到 HTTP 状态映射、Unix socket 与 TCP bearer token 认证（错误 token 返回 401）、token 文件与 socket 权限、第二进程 profile 锁冲突、同一 runtime 内不同 session key 隔离、Runtime 重启后 binding 复用、审批 `approval.requested`/`approval.resolved` 往返与 `/approve once` 后的执行；`TestServeAttachConversationOverUnixSocket` 启动真实 `Serve` 并用 `Attach` 完成两轮对话、`/status` 与 `/new`；`TestAttachReconnectsAfterRuntimeRestart` 在首轮后停掉 serve、重启并验证 attach 自动重连、session id 与历史保持。M2-02 的 store 测试覆盖运行标记写入/清除、启动恢复幂等、压缩子段命中、缺失 session 标记清理、`ReactivateSession` 与 WAL checkpoint 零残留；app 测试覆盖 Chat 启动恢复后 resume interrupted、正常 turn 不留下标记、Runtime 启动先在 DB 标记 interrupted 再由状态访问以原 id 重开；`TestServeCrashRecoveryAfterKill9` 构建真实 CLI、用阻塞 fake provider 在 turn 中 kill -9，验证并发启动被拒（提示 `shelton attach`）、崩溃后 WAL 非空、重启替换死 socket、同 session id 与崩溃前消息可读，以及 SIGTERM 优雅退出后 WAL 为 0、socket 移除。

Telegram gateway 测试覆盖长轮询 offset/timeout、`getMe`/轮询/下载错误的 token 脱敏、私聊/群组/超级群组/forum topic 与 caption 附件规范化、群组 mention 与 `@otherbot` 命令过滤、授权顺序与默认拒绝、未授权私聊提示/群组静默、配对码回复与限流/过期/锁定/pending 上限、跨进程配对文件与 `0600`、命令路由与运行中 idle-only 拒绝、`/stop`/`/status`/`/queue`/`/new`/`/approve`/`/deny`、技能展开、分片/代码围栏/Markdown 降级/Retry-After/指数退避、媒体路径识别与敏感文件名阻断、入站附件 inbox 含符号链接逃逸测试、Telegram multipart 文本/图片/文档与图片降级文档，以及 `shelton pairing list|approve|revoke` 的退出码与码不回显。测试使用 `httptest`、临时 `SHELTON_HOME` 与临时 workspace，不访问真实 Telegram。

Webhook gateway 测试覆盖固定签名向量、错误密钥/篡改 body/缺失或畸形签名、过去与未来时间戳、`Content-Length` 与流式读取两种超限路径、严格 JSON（未知字段/尾部对象/缺失字段/超长 `message_id`）、未知路径/方法/Content-Type 状态码、按 route+message_id 幂等与跨 route 隔离、sink panic 捕获、Start/Stop/重启生命周期；出站覆盖回调签名与 query 绑定、`message_id` 回执、附件拒绝、无回调路由、不跟随重定向、4xx 不重试、429 的 `Retry-After`、5xx/网络错误可重试，以及 `Delivery` 三次尝试上界。config 测试覆盖 webhook route 解析与重复路径/chat/非法回调校验；app 测试覆盖密钥缺失/过短只报告环境变量名与 router 启动/优雅停止。全部使用 `httptest` 与回环临时端口。

Cron 测试覆盖五段 cron 的列表/范围/步长/月份与星期名称、`every` 最小/最大边界与 `every 1d at HH:MM`、RFC3339 一次性任务、时区、Vixie 的日/周 OR 语义与闰日；engine 的原子抢占重置、同 job 重叠跳过、全局并发上限、超时、输出截断、grace 内补跑一次、grace 外 `missed`、无效 schedule 清理、Start/Stop 取消与重复启动；service 的名称/提示词/脚本/技能/workdir/delivery 校验、重复名称冲突、暂停/恢复/run-now/删除保留 run、一次性任务边界与上下文取消；store 的 CRUD/JSON 损坏、due 过滤与排序、原子 claim（旧 next/暂停/错误 job）、finish 幂等与状态、删除保留历史、启动恢复把 `running` run 标为 `interrupted`；headless 审批的默认拒绝、`allow_safe` allowlist、安全命令与硬黑名单优先级；`cronjob` 工具的 schema/错误码/列表/run 历史/脚本正文隐藏；app 的脚本 stdout/workdir/非零退出/取消、Agent cron 会话与 conversation kind、技能包装注入、缺失技能不建会话、工具集排除 `cronjob`/`memory`、非 local 后端拒绝、真实 `startCron` 脚本运行与 gateway 投递、禁用时不启动；CLI 的 list/show/add/pause/resume/run/runs/delete、flag 前后顺序、prompt/script 文件、互斥校验与退出码。测试使用临时 home/workspace、fake provider 与本地 shell，不访问真实模型或用户目录。

`cmd/shelton` 的端到端测试会：

1. 在 `t.TempDir()` 中创建全新的 `SHELTON_HOME`、`config.yaml` 和 `.env`。
2. 构建真实 CLI 二进制，并启动一个本地 OpenAI-compatible fake endpoint（SSE 流式响应）。
3. 启动 CLI 完成第一轮流式对话，然后 `/exit`；断言请求使用 `stream:true`、文本只输出一次。
4. 以新进程运行 `shelton chat --resume <session> -q`，验证历史消息进入第二次请求。
5. 检查消息已持久化到 SQLite，并确认模拟 API key 没有出现在日志、数据库或 CLI 输出中。

使用真实端点的验收步骤：

```bash
export SHELTON_HOME=$(mktemp -d)
mkdir -p "$SHELTON_HOME"
cp config.example.yaml "$SHELTON_HOME/config.yaml"
cp .env.example "$SHELTON_HOME/.env"
chmod 600 "$SHELTON_HOME/.env"
# 编辑 config.yaml / .env，填入真实 OpenAI-compatible 端点和密钥
./bin/shelton config check
printf '记住数字 42。\n' | ./bin/shelton chat -q
# 记录 stderr 中的 session id
printf '我刚才让你记住什么？\n' | ./bin/shelton chat --resume <session-id> -q
```

最后一条命令应能基于历史回答“42”。

## 已知限制（M0–M3-09）

- `openai_chat`、`openai_responses` 与 `anthropic_messages` 已实现（均支持 SSE 与 JSON 降级）。Responses adapter 不实现 server-side tools、remote MCP、files API、background mode 与 stored responses；`prompt_cache_key` 完全由调用方提供，Runner 尚未自动生成。
- fallback 不改变会话默认模型（下一轮仍从主模型开始）；熔断（3 次/60 秒）与 key 冷却只在进程内，重启后复位；fallback 链本身不做指数退避重试。
- 流式请求由单一 120s 超时覆盖整个响应；连接/首字节/流空闲的分层超时尚未实现。
- 审批前端在交互式非 one-shot CLI 与 `shelton attach` 中启用：安全命令直接执行；需要审批的命令等待 `/approve`/`/deny`，超时或取消默认拒绝；attach 通过 SSE 接收 `approval.requested` 并直接调用本地 API 响应。管道/`-q` 模式没有审批前端，需要审批的命令返回 `APPROVAL_REQUIRED` 而不执行，硬黑名单命令始终返回 `COMMAND_BLOCKED`。审批请求与决定已写入 `approvals` 表与 JSONL 审计（M2-09）。
- `terminal.backend` 支持 `local`、`docker` 与 `ssh`。Docker 后端要求镜像含 `/bin/sh`，只支持 Linux/macOS 宿主（Windows 宿主路径不能直接作为 Linux 容器挂载目标），每个 runtime/cron run/子 Agent 各自启动一个容器；容器启动失败按 `UNAVAILABLE` 返回并清理。workspace 必须是项目目录，`/`、`/proc`、`/sys`、`/etc`、`/run`、`/var/lib/docker` 等系统路径会被拒绝；容器内根文件系统只读，`/tmp` 为 tmpfs，workspace 为唯一可写持久目录；默认不允许网络，需要联网时必须显式配置 `terminal.docker.network` 并自担 egress 风险。SSH 后端要求系统 OpenSSH、严格的主机密钥配置（`known_hosts`）和远端 POSIX 工具（`realpath`/`find`/`head`/`tail`/`stat`/`mktemp` 等）；workspace 必须是远端已存在的绝对项目目录，`/`、`/etc`、`/usr`、`/proc` 等系统路径以及 `$HOME/.ssh`、`$HOME/.shelton` 会被拒绝。SSH 保留宿主审批与硬黑名单，不转发环境变量；远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离，cron workdir 仍按本地解析。Glob/Grep 候选按 `find` 前 5000 个文件截断，Grep 逐文件 SSH 往返。
- 同批工具并行上限固定为 8（`ToolParallelism` 默认且最大 8），CLI 暂未暴露配置项；interactive 工具按整批串行，而不是只把 interactive 调用单独串行。
- 上下文压缩在每次模型调用前同步执行，会额外调用一次摘要模型；极长历史可能增加首 token 延迟。gateway 轮次间的 85% 后台压缩尚未接入。压缩摘要可通过 `auxiliary.compression` 路由到独立 provider/model 与 fallback 链；标题、vision、审批评估等辅助任务尚未接入。
- 压缩仍保护最后 N 条消息；短会话或单个超长 turn 没有可压缩的中间段时不会创建新 session。artifact TTL 清理（`context.artifact_ttl_days`）尚未实现，微压缩产物会持续累积。
- 会话检索已可用（`session_search` 工具 + `shelton session search`）：固定最新优先，CLI 与工具每页最多 50 条；CLI 持有 profile 锁，需先停止 `serve`。短 CJK 词回退 `LIKE` 扫描，数据量大时可能变慢；FTS 的 `content` 列是消息 JSON，按 `<`/`>`/`&` 等会被 JSON 转义的标点检索可能不匹配。不提供 `session list/show/delete`、结果高亮或正则/布尔查询。详见 [docs/m2-session-search.md](./docs/m2-session-search.md)。
- 可观测性：`/metrics`（Prometheus）与预算预警/硬停止尚未实现；成本依赖 `model.pricing`，未配置价格的模型记 0 成本，修改价格只影响后续调用；JSONL 审计不自动轮转/清理，长期运行需外部日志轮转；审计写入 best-effort，磁盘满或数据库不可写时可能丢失；doctor 的磁盘检查在 Windows 返回 skip，尚未单独验证 gateway token 有效性。详见 [docs/m2-observability.md](./docs/m2-observability.md)。
- 系统 prompt 的 memory 与 skills 层均已接入真实快照；`anthropic_messages` 会在最后一个 cacheable system block、最后一个 tool definition 与历史尾部打最多 3 个显式 `cache_control` 断点（API 上限 4），OpenAI-compatible 依赖服务端自动前缀缓存。内置模型目录尚未收录 Claude 模型，未收录的模型使用保守的 32k 上下文/8k 输出元数据，可通过 `model.max_output_tokens` 等配置调整。
- 项目上下文只加载 git 根级最高优先级文件；子目录 `AGENTS.md` 的 `SubdirectoryHintTracker` 工具结果提示尚未实现。会话期间修改 `SOUL.md`/上下文文件不会改变当前会话的冻结 prompt；`/new` 会创建新会话并重建快照。独立的 `/reload` 尚未实现；技能索引可用 `/skills reload` 显式刷新，SOUL/项目上下文需新会话。
- Prompt 快照会写入 `sessions.prompt_snapshot`（SQLite 明文），用于恢复与审计；其中可能包含项目指令与记忆原文，不要在其中写入密钥。
- 记忆快照在会话开始时冻结：同一会话内 `memory` 写入或人工编辑只落盘，不改变当前 system prompt；`--resume` 复用已持久化的旧快照。需要看到新记忆时请新建会话。
- 记忆是明文 Markdown；注入扫描只拦截明显模式和常见凭据格式，不能替代“不要写入密钥”的约定。`security.scan_memory` 目前与 `scan_context_files` 一样保留为配置/告警项，扫描始终开启。
- Curator 已可用，但建议只修改 `MEMORY.md`/`USER.md`：模型审查仅读取最近 40 条消息、单条 2000/总计 30k rune，且需要 `auxiliary.curator` 与显式 session；确定性检查只覆盖容量、本地技能 staleness 与失败率，技能建议仅供人工处理。`memory.auto_curate` 只自动应用 ≤500 rune 的 `memory_add`，不会合并/重排既有记忆；超出上限仍需用户手动合并、删除。审计 JSONL 不轮转，`curator audit` 只读尾部 8 MiB。
- Checkpoint 已可用，但只覆盖内置 `write_file`/`patch` 与**前台** `terminal`：后台命令、MCP 工具、cron 脚本和手工修改不在快照范围。进程在 `Begin` 后崩溃会留下开放式记录，只能显式 `--path` 回滚；空目录、权限位（除可执行位）、mtime/xattr 不记录；超过 `max_file_bytes` 或被排除的文件无法恢复。配额可能删除旧 session 的 checkpoint，此时该 session 的会话级回滚会 fail-closed（`CONFLICT`），压缩产生的新 session 段也需分别按 id 回滚；SSH 后端不能启用，且依赖系统 `git`。`checkpoint.enabled` 默认关闭。
- M3-09 的自动化门禁在无 Docker daemon 的机器上使用 fake docker CLI：它验证 Shelton 发出的加固参数、容器生命周期与 `docker exec` 路径，但不提供内核级容器隔离；真实 Docker 集成测试会 skip。发布前必须在带 Docker 的主机执行 `make m3-gate` 并人工确认容器无网络、根文件系统只读、无法读取宿主文件。缓存/fallback 与压缩数据来自脚本化 provider 与确定性 token 估算，不代表真实供应商缓存命中率或模型摘要质量；完整限制见 [docs/m3-gate-report.md](./docs/m3-gate-report.md)。
- 技能索引在会话开始时冻结：当前会话新建/修改/删除技能会立即反映在 `skills_list`/`skill_view` 和后续斜杠命令中，但 L0 system prompt 要等 `/skills reload`（仅空闲时可用）或下个新会话才更新。
- 技能条件中的 `requires_tools`/`requires_toolsets` 按 chat 实际冻结前的工具快照判断；`terminal` 虽已注册，但管道/`-q` 模式下需要审批的命令不可执行，技能若依赖这类命令仍可能运行失败。技能索引仍在会话开始时冻结，`/skills reload` 或新会话才更新 L0。
- Skills Hub 已可用，但 URL 导入只支持单个 `SKILL.md`（不解析 HTML 或仓库网页），GitHub 仅支持 codeload tar.gz（不支持私有仓库认证、Git LFS、submodule），只复制正文中显式出现的支持文件引用，官方目录当前仅内嵌 `skill-authoring` 一个 starter skill；不自动更新/升级已安装技能（重新安装需 `--force`），没有 Hub 搜索/评分/远程 registry 客户端，也没有签名元数据校验（依赖 HTTPS）。`shelton skills` CLI 不获取 profile 锁，但不要与正在运行的 `serve` 同时写同一技能目录。技能使用统计与 curator 只在 standalone chat、attach、gateway 的技能加载路径记录，子 Agent/cron 使用各自技能管理器时不写父用量文件；写入与读取使用同一套基础注入/凭据扫描，扫描始终开启，`security.scan_skills` 暂为配置/告警项。bundle 只在 standalone chat、attach、gateway 的斜杠命令路径生效，它们是 user 消息，不改变 L0 索引或工具集。技能脚本不会自动执行；Agent 可通过 `terminal` 显式运行，交互式 TTY 中需审批的命令可由用户 `/approve`，非交互模式则 fail-closed。
- 外部技能目录通过 `skills.external_dirs` 配置为只读；不展开 `~` 或 `${VAR}`，请填写绝对路径。同名技能以本地 `skills/` 为准，扫描按目录名排序、先到先得。
- `search_files` 目前只使用 Go 遍历/正则回退，未接 ripgrep；超过 2 MiB 的文件由 `read_file`/`patch` 直接拒绝（`FILE_TOO_LARGE`），尚不支持只读大文件片段；修改前保护由可选 Checkpoint 覆盖（默认关闭），没有独立的逐文件备份格式。
- 工具执行器现在会把超过结果上限（默认 50k rune）的输出直接落 artifact 并返回头尾预览；Runner 的微压缩仍保留，用于已持久化/非标准 provider 返回的 tool 结果。后台进程仅保存在内存，重启后不能恢复；PTY 与 `process write` 尚未实现。
- Docker 后端的文件工具在 bind mount 的宿主侧读写（不是 `docker exec cat/tee`），因此 `PathGuard`、`0600` 原子写、Go 正则与错误分类与 local 完全一致；容器内其他进程看到的同一 workspace 字节相同。终端命令通过 `docker exec` 运行，`Start` 返回的是 docker CLI 进程句柄：取消/关闭会终止客户端并在环境关闭时移除整个容器，但被强杀的客户端不保证立即向容器内进程发送信号。Docker 后端与容器内 PTY、`process write` 未实现。Windows 上符号链接相关测试可能跳过，v1 以 Linux/macOS 为主。
- SSH 后端的文件工具真正在远端执行（不是本地 bind mount），因此要求远端有 POSIX shell 与 `realpath`/`find`/`head`/`tail`/`stat`/`mktemp`/`dirname`/`basename` 等工具；无 SFTP、端口转发、远端 PTY 或 `process write`。`Start`/`process kill` 操作的是本地 ssh 客户端进程组，远端命令可能稍后才收到 HUP。SSH 使用系统 `~/.ssh/config`，可通过其配置 `ProxyJump` 等选项。本机无可用 sshd，真实集成测试尚未执行。
- 父会话的进程 Registry 尚未按会话划分所有权（子 Agent 已使用独立 process manager 并在结束时清理）；Telegram gateway 已接入审批命令（`/approve`/`/deny` 直连 Broker），standalone chat 与 attach 各自提供同类命令。审批是纵深防御，不是安全边界：shell 静态匹配可被编码、别名或脚本绕过，必须配合路径守卫、最小权限和容器/远程沙箱。
- `always` 审批目前只保留在进程内（或注入的 `AllowlistStore`），尚未写回 `config.yaml`；审批请求/决定会写入 `approvals` 与 JSONL 审计。`smart` 模式暂按 `manual` 处理。
- Windows 上 `terminal`/`process` 只能终止直接子进程，尚不能清理整个进程树（后续使用 job object）；原生 Windows 没有 PTY/Unix socket，`serve` 需用回环 TCP，Docker 后端不支持宿主 Windows。完整限制、WSL2 安装与验收步骤见 [docs/windows.md](./docs/windows.md)；v1 以 Linux/macOS 为主，Windows 为 best-effort。
- Web Dashboard 已可用，但只有 cron 的暂停/恢复/立即运行可写；记忆、技能、配置与会话内容只读，日志页只读最新一份每日审计文件，没有多用户/RBAC、分页或全文搜索 UI。浏览器访问需要 `--listen` 回环 TCP；Unix socket 模式仅供 CLI/curl 使用。子 Agent 已可用（见下方限制与 [docs/m2-subagent.md](./docs/m2-subagent.md)）；Cron 已可用（见下方限制）；Telegram 与 Webhook gateway 已可用，但 gateway 的 `/skills`、`/memory`、`/compact`、`/resume` 仍需 standalone chat，轮次间后台压缩、语音发送与消息编辑未实现。Webhook 不接收/发送媒体、不支持 Markdown，监听端口需自行用反向代理提供 TLS。`serve`/`attach` 目前只提供本地 API 与纯文本 REPL，不是 Bubble Tea TUI。Windows 未实现命名管道：Unix socket 在 Windows 构建返回明确错误，请使用 `--listen tcp://127.0.0.1:PORT`；`server.auto_start` 尚未实现。
- `attach` 与 Telegram 只实现 chat 命令子集：`/compact`、`/model`、`/resume`、`/skills`、`/memory` 仍请使用 standalone `shelton chat`；attach 的会话恢复依赖固定 `--session` key 与 serve 的 binding，没有按 session id 的 `/resume`。本地 API 也没有列举 session 的端点。
- 不支持 `shelton session list/show`；`--resume` 只接受显式 session id。
- 退出或 `/new` 不写入 session 结束标记；只有压缩会把旧段标记为 `ended`（`end_reason=compressed`），异常退出时仍在运行的段会标记为 `interrupted` 并在下次访问时重开。排队消息只保存在当前进程内存中，退出/重启后不会恢复；`agent.interrupt_behavior` 只影响默认提交行为，`/queue <msg>` 始终显式排队。
- 崩溃恢复只恢复落盘历史，不自动重放崩溃前未完成的模型或工具调用；半完成的 tool-call 序列在加载时会按 `model.Repair` 修复，可能丢失未落盘的 assistant 文本或工具结果。
- Cron 默认“回原会话投递”未实现：`design.md` §14.1 要求未配置 delivery 时回任务创建来源，但当前 schema/工具调用没有 origin 信息；未显式配置 delivery 的任务只写 `cron_runs`。失败自动重试（可配置最多 1 次）也未实现，当前失败不重试以避免重复副作用。
- Cron 管理 CLI 直接打开 profile 数据库并持有 profile 锁，必须先在运行中的 `serve` 停止后使用，或改用 agent 的 `cronjob` 工具/`attach`。`run` 会把暂停任务恢复为 active；一次性任务触发后保持 active 且 `next_run_at` 为空，不会自动转为 paused。
- Cron 脚本只能由用户在 CLI 创建（`cronjob` 工具不接受 script/workdir）；cron 投递依赖对应 gateway 在启动时可用，未启用时只记录警告。跨 profile 调度、webhook/事件触发任务仍未实现。
- 子 Agent 当前固定深度 1，不能继续委派；`delegation.max_spawn_depth` 预留给 P2 编排型子 Agent，暂不改变行为。子 Agent 会继承父 turn 冻结工具名中的 MCP 工具，但使用自己的无头审批 Broker：默认拒绝 MCP 调用，`allow_safe` 仅放行 read-only 注解工具。完成通知只在父会话下一次 turn 开始时投递，用户不继续对话时结果停在 `subagent_jobs`；没有子 Agent 列表 UI/CLI，可用 SQLite 或后续 Dashboard 查看。一次 batch 最多 10 个任务；worker pool 是进程级全局上限，worker 忙时任务先排队，只有队列满或 manager 关闭时 `delegate_task` 才返回 `DELEGATION_BUSY`。子 session 保留为 active 以便审计。
- MCP Client 目前只支持 stdio；Streamable HTTP/SSE、prompts/resources、sampling/roots 与 `tools/list_changed` 热刷新均未实现，新增/删除工具需重启。协议版本固定为 `2024-11-05`，server 返回其他版本时只记录日志。MCP server 是任意可执行程序，必须自行保证来源可信；环境隔离只传递 PATH/HOME/temp/locale 基线与显式 `env`，不是沙箱。headless 场景默认拒绝所有 MCP 调用；readOnly/destructive 注解仅作参考。Windows 只终止直接 server 进程，不保证清理其子进程树。
- 同一 profile 同时只能运行一个 runtime；第二个进程会报锁冲突并提示使用 `shelton attach`。锁文件本身会保留在 `run/`，这是 flock 的正常行为，不代表锁仍被持有。
- CI 与自动化测试只使用本地 fake endpoint，不访问真实模型；真实端点需要自备密钥手动验证。
- M4-01 的发布产物中，Linux/amd64 已在本机构建、校验并完成最小对话；Linux/arm64、macOS amd64/arm64 与 Windows 的运行时验证依赖 GitHub Actions 的 macOS/Windows runner 和人工 WSL 验收，本地 Linux 开发机只能交叉编译。Docker 镜像未在本机构建（无 Docker daemon）。详见 [docs/release.md](./docs/release.md)。
- M4-02 的下载安装使用 GitHub Release 或 HTTPS 镜像，脚本只接受 HTTPS/`file://`，并强制校验 `SHA256SUMS`（`--skip-verify` 显式关闭）。`make deploy-smoke` 已在 Linux/amd64 + systemd user manager 上通过干净 profile 安装、doctor、SIGKILL 自动重启和备份恢复；macOS launchd、真实 Docker Compose、干净 VM/容器安装与 Windows/WSL2 仍需在对应主机按 [docs/deploy.md](./docs/deploy.md) 第 8 节验收；Windows 原生服务安装器未包含在本任务中。备份需要停止 `serve` 获取 profile 锁，且不包含 `.env`、checkpoint、artifacts 与日志；恢复会保留 `<home>/backups/pre-restore-*` 以便回退。
- M2-10 的 MVP demo 与 soak harness 可在无外部依赖的机器上重复运行；仓库只记录 10 分钟缩放 soak 结果，72 小时长稳和真实 Telegram 端到端必须在发布前按 [docs/m2-soak-report.md](./docs/m2-soak-report.md) 与 [docs/m2-mvp-demo.md](./docs/m2-mvp-demo.md) 手工执行。
- 数据库以明文保存消息内容（这是 local-first 设计的一部分）；密钥、token 不应出现在消息中。日志会脱敏，但不能替代“不记录密钥”的约定。

## 开发命令

```bash
make fmt        # go fmt ./...
make fmt-check  # 检查 gofmt
make vet        # go vet ./...
make test       # go test ./...
make test-race  # go test -race ./...
make lint       # staticcheck（若已安装）
make check      # fmt-check + vet + test + test-race + build
make release    # 五平台归档 + SHA256SUMS（dist/）
make release-sign # 额外生成 GPG 分离签名 SHA256SUMS.asc
make release-smoke # 当前平台版本注入 + 最小对话冒烟
make docker     # 构建 distroless 镜像
```

如果 Go 不在 `PATH` 中，可以覆盖变量：

```bash
make GO=/path/to/go GOFMT=/path/to/gofmt check
```

## 项目结构

当前实现：

```text
install.sh            # CLI 安装：release 下载/校验或本地构建（不自动启动服务）
deploy/               # systemd/launchd/Docker Compose 常驻部署示例
cmd/shelton/          # 单二进制入口、chat/serve/attach/config/pairing/cron/session CLI
internal/app/         # composition root、standalone chat、常驻 Runtime、serve/attach、gateway 装配、工具注册、profile 锁
internal/agent/       # turn 循环、工具循环与并行执行、事件发射与持久化
internal/agent/event/ # 进程内事件总线（有界 fan-out）
internal/approval/    # 审批分类器、硬黑名单、Broker、审计边界
internal/command/     # 斜杠命令注册表、别名/前缀解析、运行策略
internal/config/      # 配置、home、profile、.env
internal/cron/        # schedule parser、调度引擎、service、启动恢复
internal/ctxmgr/      # token 估算、usage 校准、压缩计划、摘要与微压缩
internal/dashboard/   # 嵌入式 Web Dashboard 静态外壳与只读数据 API（cron 操作需确认）
internal/env/         # 执行环境契约；local 实现进程组/超时/env 白名单/有界输出
internal/gateway/     # 平台适配接口、路由/授权/配对/投递/分片/媒体
internal/gateway/pairing/          # DM 配对码、限流、锁定与跨进程状态文件
internal/gateway/platform/telegram # Telegram 长轮询、规范化与发送
internal/gateway/platform/webhook # HMAC 入站路由与签名回调
internal/localapi/    # Unix socket/TCP HTTP+JSON API、SSE 事件流、客户端
internal/memory/      # MEMORY.md/USER.md、rune 上限、原子写、快照与安全扫描
internal/model/       # Message/Session/Usage/Event 等纯类型与不变量
internal/observability/ # slog、脱敏、panic 边界
internal/prompt/      # 分层 system prompt、上下文文件、截断与快照
internal/provider/    # provider 接口、router、fake
internal/provider/openai_chat/ # OpenAI Chat Completions adapter（SSE/JSON）
internal/provider/anthropic/   # Anthropic Messages adapter（SSE/JSON、thinking、cache_control）
internal/provider/openai_responses/ # OpenAI Responses adapter（input items、item id、SSE/JSON）
internal/provider/factory/     # 从配置构建 router、fallback 链与 credential pool
internal/security/             # 路径守卫、受保护路径、注入扫描
internal/session/              # SessionActor 状态机、中断/排队、turn 串行、session key
internal/skill/                # SKILL.md 解析、发现、索引、查看、manage 与只读外部目录
internal/store/sqlite/         # SQLite、迁移、repository
internal/tool/                 # Tool 接口、schema 校验、Registry/Toolset、结果脱敏/artifact
internal/tool/builtin/terminal # terminal 工具
internal/tool/builtin/process  # process 工具与内存进程 Registry
internal/tool/builtin/file     # read_file/write_file/patch/search_files
internal/tool/builtin/memory   # memory 工具（add/replace/remove）
internal/tool/builtin/sessionsearch # session_search 工具（FTS/trigram/LIKE、过滤、上下文与游标）
internal/tool/builtin/skills   # skills_list/skill_view/skill_manage
internal/tool/builtin/cronjob  # cronjob 工具（create/list/show/pause/resume/run/delete/runs）
web/                  # Dashboard 静态资源（go:embed：index.html/app.js/style.css）
config.example.yaml   # 配置样例
.env.example          # 环境变量样例（不含真实密钥）
docs/                 # M1 demo、M2 serve/attach、Telegram/Webhook gateway、Cron、Dashboard 说明与测试报告
Makefile
design.md
PLAN.md
CLAUDE.md
```

## 配置与 Profile

默认目录：

- Linux/macOS：`~/.shelton`
- Windows：`%LOCALAPPDATA%\shelton`
- 覆盖：`SHELTON_HOME`、`--home`、`--profile`

命名 profile 位于 `<home>/profiles/<name>/`，拥有独立的 config、SQLite、日志和运行目录；`--profile default` 使用根目录。命名 profile 会加载 base `.env` 作为共享密钥，再由自己的 `.env` 覆盖；进程环境变量优先级最高。

配置规则：

- 优先级：CLI flags > 环境变量 > `.env` > `config.yaml` > 内置默认值。
- `config_version: 1`；未知字段会导致解析失败（严格校验）。
- 支持 `${VAR}` 环境变量插值；密钥建议只放在 `.env`，使用 `api_key_env` 引用。
- `.env` 建议权限 `0600`；权限过宽会在 `config check` 中给出警告。
- `config check` 退出码：`0` 表示无错误（警告不失败），`1` 表示配置错误，`2` 表示参数错误。

`chat` 会按需创建 home 下的目录、SQLite 数据库和日志文件；它不会自动创建 `config.yaml` 或 `.env`。

## 数据与安全

- 会话、消息、usage 保存在 `$SHELTON_HOME/state.db`（SQLite，WAL + FTS5）。
- 日志写在 `logging.file` 指定的文件，文件权限 `0600`，目录 `0700`；所有日志 message/attrs 经过脱敏 handler。
- API key 通过 `api_key_env` 从 `.env` 或进程环境读取，不写入数据库；`config check` 会警告直接写在 `config.yaml` 中的密钥。
- 工具输出、网页、技能与记忆一律视为不可信数据；SOUL/项目上下文/记忆在注入 system prompt 前经过路径约束与注入扫描，技能索引/正文/支持文件同样经过扫描；工具输出接入后按不可信数据包装，不拼进 system prompt 作为指令。
- `memories/MEMORY.md` 与 `USER.md` 由记忆管理器以 `0600` 原子写入；`skills/<category>/<name>/SKILL.md` 与支持文件由技能管理器以 `0600` 原子写入。人工编辑也应保持 `0600`，且不要放入密钥。
- `shelton serve` 的本地 API 只监听 Unix socket（目录 `0700`、socket `0600`）或回环 TCP；TCP 使用随机 32 字节 bearer token，写入 `0600` 文件且不打印到日志/终端。API 不做远程认证，也不应暴露到非回环地址。
- Telegram gateway 默认拒绝未知用户：私聊需 allowlist 或配对，群组需显式 allowlist；`gateway.default_deny: false` 或 `allow_all_users: true` 会放开未知用户，仅用于完全可信的部署。未知群组消息静默丢弃；token 只从 `.env` 读取且不写日志。
- Webhook 的 HMAC 共享密钥是唯一凭证：签名有效即授权，不进入用户 allowlist/配对；密钥至少 16 字节、只从 `.env` 读取，泄露后应立即轮换。默认只监听 `127.0.0.1`，公网暴露必须经反向代理终止 TLS；时间窗、请求大小、幂等与回调重试均有上界。

## CI

GitHub Actions 工作流：`.github/workflows/ci.yml`

- `test`：Linux/amd64 上执行 `fmt-check`、`vet`、`test`、`test-race`、`CGO_ENABLED=0` 构建和版本输出 smoke test。
- `cross-build`：交叉编译 Linux amd64/arm64、macOS amd64/arm64、Windows amd64。
- `package`：在 Linux runner 上运行完整 `scripts/release.sh`，校验五个归档与 `SHA256SUMS`。
- `smoke`：Ubuntu 与 macOS 必过、Windows best-effort，运行 `TestReleaseSmoke`（注入版本 + 回环 fake provider 最小对话）。
- `.github/workflows/release.yml`：`v*` tag 触发 `make check`、构建并上传发布产物、推送 GHCR 镜像。
- 本地等价检查：`make check`、`make release-smoke`。
- CI 不访问真实模型、Telegram 或外部 Webhook 服务；webhook 测试只使用 `httptest` 回环端口。

## 领域模型

`internal/model` 定义 Agent 核心的纯类型与不变量：

- `Message`、`ContentPart`、`ToolCall`、`ToolResult`、`Reasoning`、`Usage`。
- `Session`、`Conversation`、`Event`。
- `ValidateSequence` 校验角色交替与 tool call/result 配对；`Repair` 对损坏历史做确定性修复并报告 `RepairIssue`。
- `MarshalStable` / `CanonicalJSON` 提供稳定 JSON；`model.Error` 提供 provider/tool/store/security 等错误码。

## 日志与脱敏

- `internal/observability` 提供 `slog` 初始化：text/json、级别过滤、stderr 或文件输出。
- 文件日志权限 `0600`，目录 `0700`；日志轮转与审计文件后续实现。
- API key、Bearer/Authorization、password/token/secret、私钥块、URL 凭据等会被替换为 `[REDACTED]`。
- session/tool 边界使用 `observability.Recover(value, logger, component)` 或 `observability.Protect`，panic 转为错误，不拖垮进程。
- 脱敏是纵深防御的一部分，不能替代“不记录密钥”的编码约定。

## 许可证

D2 已确认：v1 开发阶段暂不添加许可证文件。正式发布前再决定。
