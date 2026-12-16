# 测试与验收

> 当前版本：v1.32.0（schema v8，零迁移）。所有自动化测试只使用临时 home、
> 临时 workspace、本地 fake provider 和 `httptest`，不访问真实模型、真实
> Telegram、真实 SSH 或用户目录。
>
> 3.11 起的历史 milestone 小节保留当时发布时的 schema/gate 记录；当前基线以
> 本页开头的 schema v8 和 `PLAN.md` 为准。

## 1. 质量门禁

```bash
make check        # fmt-check + vet + test + test-race + build
make lint         # staticcheck（若安装）
```

等价命令：

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go build -o bin/shelton ./cmd/shelton
```

提交前至少 `make check`。并发/取消相关改动必须通过 `-race`；不要用缓存结果
代替一次未缓存运行：

```bash
go test -count=1 ./...
go test -race -count=1 ./...
```

## 2. 可重复 demo

```bash
# M2 MVP：真实二进制 + fake provider + 回环 webhook
make mvp-demo

# M3 集成门禁：fake docker CLI、fallback、缓存成本、Dashboard、技能导入、
# checkpoint、压缩估算
make gate

# M4 性能与故障演练：冷启动、RSS、100 会话、并行工具、provider/gateway/
# 数据库故障、SQLITE_FULL、kill -9、benchmark、60s soak（约 90 秒）
make gate

# 当前平台版本注入 + 最小对话
make release-smoke

# Linux 部署 smoke：file:// 安装、systemd 重启、备份恢复
make deploy-smoke

# 升级 smoke：上一版本 → v1.0.0，配置/.env/记忆保留 + 备份恢复
UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke

# soak：默认 10 分钟
make soak
```

这些 demo 不需要真实 API key。`make gate` 在无 Docker daemon 时使用 fake
docker CLI；真实容器集成测试会 skip。`make gate` 的结果与方法记录在
[m4-perf-report.md](./archive/reports/m4-perf-report.md)；真实二进制测试通过
`SHELTON_M4_GATE=1` opt-in（`make check` 保持快速），Windows 上 skip。

## 3. 分层测试

### 3.1 CLI 与端到端

```bash
# 真实 CLI 子进程 + 临时 home + fake OpenAI endpoint：流式、/exit、resume
go test ./cmd/shelton -run TestChatCLIEndToEndWithTemporaryHome -v

# 真实 serve + attach：Unix socket、/status、/new、断线重连、重启恢复
go test ./internal/app -run 'TestServeAttach|TestAttachReconnects|TestRuntime|TestTCPEndpoint|TestWriteTokenFile|TestSocketPath' -count=1 -v

# 真实二进制 kill -9 崩溃恢复、并发启动拒绝、WAL/死 socket 清理
go test ./cmd/shelton -run TestServeCrashRecoveryAfterKill9 -count=1 -v

# M2 MVP demo
go test ./cmd/shelton -run TestM2 -count=1 -v

# M3 gate demo
go test ./cmd/shelton -run TestM3 -count=1 -v

# M4 性能/故障演练（opt-in）与 benchmark
SHELTON_M4_GATE=1 go test ./cmd/shelton -run '^TestM4' -count=1 -v

# M6/v1.2 集成门禁：真实 serve + fake provider（ACP/Web/游标/LRU/零迁移）
make gate

# M7/v1.3 集成门禁：预算/指标/会话删除/零迁移 + v1.2.2 互开
make gate

# M8/v1.4 集成门禁：在线检索/命令面/在线删除/SSE/标题 + v1.3 互开
make gate

# M9/v1.5 集成门禁：Web 搜索/SSRF/MCP HTTP/审计 + v1.4 互开
make gate

# M10/v1.6 集成门禁：模型元数据/超时重试/doctor + v1.5 互开
make gate

# M11/v1.7 集成门禁：附件/视觉能力/CLI + v1.6 互开
make gate

# M12/v1.8 集成门禁：durable queue/迁移 0006/schema 6
make gate

# M13/v1.9 集成门禁：审批策略/审计/age 加密备份
make gate
make gate
make gate

# ACP 编辑器桥：真实 serve + 真实 acp 子进程 + fake provider
go test ./cmd/shelton -run TestACPStdioBridgeEndToEnd -count=1 -v

# Windows 路径插值回归：config.example.yaml 在 C:\Users\... home 下可解析
go test ./internal/config -run TestExampleConfigLoadsWithWindowsStyleHome -count=1 -v

go test ./internal/store/sqlite -run '^$' -bench '^BenchmarkM4' -benchmem
go test ./internal/ctxmgr -run '^$' -bench '^BenchmarkM4' -benchmem
```

CLI E2E 会：

1. 在 `t.TempDir()` 创建 `SHELTON_HOME`、`config.yaml`、`.env`；
2. 构建真实二进制，启动本地 SSE fake endpoint；
3. 完成第一轮流式对话并 `/exit`；
4. 用新进程 `chat --resume <session> -q`，确认历史进入请求；
5. 检查 SQLite 落盘，并确认模拟 API key 不出现在日志/DB/输出。

### 3.2 核心包

```bash
go test ./internal/prompt ./internal/security ./internal/memory ./internal/skill \
  ./internal/ctxmgr ./internal/store/sqlite ./internal/session ./internal/agent \
  ./internal/env/... ./internal/tool/... ./internal/approval -v
```

覆盖：

| 包 | 重点 |
|---|---|
| `prompt` | 分层 golden、字节稳定、上下文文件优先级、SOUL、截断、符号链接/敏感路径拒绝 |
| `security` | 注入扫描（中英文）、隐藏指令、凭据读取/外传、不可见 Unicode、脱敏 |
| `memory` | rune 上限、重复/多匹配/超限、BOM/CRLF、原子 0600、并发、恶意内容 |
| `skill` | frontmatter、名称/类别/条件、索引预算、本地/外部优先级、支持文件逃逸、manage、扫描 |
| `ctxmgr` | token 估算、usage 校准、50%/80% 触发、保护尾部、摘要失败兜底、微压缩 |
| `store/sqlite` | 迁移、恢复、压缩血缘、FTS/trigram/LIKE、usage、审批、审计、只读打开 |
| `session` | Actor 状态机、mailbox、中断/排队、并发 race |
| `agent` | 工具循环、并行上限、顺序落盘、取消、usage、审计、压缩 |
| `env` | 进程组、超时、env 白名单、有界输出；Docker/SSH fake |
| `tool` | schema、错误、路径、artifact、脱敏 |
| `approval` | 硬黑名单变体、超时、session 隔离、`always` 二次确认 |

### 3.3 Provider

```bash
go test ./internal/provider/... -count=1 -v
```

覆盖：

- OpenAI Chat Completions：SSE/JSON、工具调用、错误分类、取消；
- Anthropic Messages：system blocks、thinking/redacted 重放、tool_use/result、
  3 个 cache 断点、5m/1h TTL、SSE、非流式降级；
- OpenAI Responses：input items、function_call、item id 回放、SSE、usage；
- fallback：可回退错误表、熔断、可见输出后不切换、MaxTokens 收敛；
- credential pool：轮换、冷却、least-recently-failed、key 不泄漏；
- pricing：按百万 token、缓存扣减、micro-dollar 取舍。

### 3.4 Gateway

```bash
go test ./internal/gateway/... -count=1 -v
go test -race ./internal/gateway/... -count=1

# Webhook 专项
go test ./internal/gateway/platform/webhook -count=1 -v

# app 装配
go test ./internal/app -run 'TestStartGateway|TestStartWebhook|TestWebhookRoutes' -count=1 -v
```

覆盖长轮询、消息规范化、授权顺序、配对限流/锁定、命令、分片/降级/重试、媒体
路径、inbox 逃逸、HMAC 固定向量、时间窗、重放、大小限制、回调签名、重定向、
重试上界。

### 3.5 Cron、子 Agent、MCP

```bash
go test ./internal/cron -count=1 -v
go test ./internal/subagent ./internal/tool/builtin/delegate -count=1 -v
go test ./internal/mcp/... -count=1 -v
go test ./internal/approval -run RequestTool -count=1 -v
```

覆盖 schedule parser（五段/every/at/时区）、engine 抢占/重叠/并发/超时/补跑、
service 校验、store 生命周期、headless 审批、`cronjob` 工具、子 Agent 并发/
隔离/取消/通知、MCP 分页/过滤/崩溃恢复/超时/env 隔离/结果截断。

### 3.6 检索、可观测性与 Dashboard

```bash
go test ./internal/store/sqlite -run 'SearchSessionMessages|Usage|ToolAudit|Inspect' -count=1 -v
go test ./internal/tool/builtin/sessionsearch -count=1 -v
go test ./internal/app -run 'Audit|Usage|Doctor|Health|Dashboard' -count=1 -v
go test ./cmd/shelton -run 'Session|Usage|Doctor' -count=1 -v
```

覆盖 FTS/trigram/LIKE 路由、CJK/特殊字符、过滤、前后文、双向游标、参数校验、
usage 聚合、审计脱敏、doctor 权限/损坏 DB/锁、healthz 认证旁路、Dashboard
bearer/CSRF/审计/密钥脱敏。

### 3.7 Checkpoint 与 Skills Hub

```bash
go test ./internal/checkpoint/... -count=1 -v
go test ./internal/skill/hub/... -count=1 -v
go test ./cmd/shelton -run 'Checkpoint|Skills' -count=1 -v
```

覆盖写前快照、shell 改动发现、排除规则、配额剪枝、符号链接 containment、
开放式记录、会话级回滚、Hub 导入扫描/lock/verify/审计、bundle 展开。

### 3.8 ACP 编辑器桥

```bash
go test ./internal/acp/ -count=1 -v
go test -race ./internal/acp/ -count=1
go test ./cmd/shelton -run TestACPStdioBridgeEndToEnd -count=1 -v
```

覆盖 initialize 契约、未知方法/批处理/超大帧/非法 ID、session/new 的
workspace 绝对化与符号链接解析、mcpServers 拒绝、不可达 runtime、prompt
文本校验与 64 KiB 边界、先订阅 SSE 再提交、`message`/`skill` 不重复调用
`/messages`、事件到 `session/update` 的映射、`turn.finished` stopReason、
busy/并发、审批选项映射与取消/错误/EOF 一律 deny、跨 session 事件过滤、
压缩后的 child session、取消与事件流关闭。E2E 构建真实二进制，确认 ACP
进程在 `serve` 持有 profile 锁时可运行、不写 SQLite、stderr 不含 prompt
或密钥。

### 3.9 Web chat shell

```bash
# 静态资源安全边界：无 innerHTML/外部脚本/cookie/localStorage/URL token
go test ./internal/dashboard -run TestChatShellUsesSafeRenderingAndLocalEndpoints -count=1 -v

# Local API feature 与降级路径：/commands 单动作不重复提交 /messages
go test ./internal/localapi -run TestWebChatFlowFeatureAndDegradedPaths -count=1 -v

# 浏览器回环验收（opt-in，需要 Chrome/Chromium）
SHELTON_WEB_BROWSER_SMOKE=1 go test ./cmd/shelton -run TestWebChatBrowserSmoke -count=1 -v

# Dashboard 单页导航/固定外壳
go test ./internal/dashboard -run TestDashboardUsesSinglePageShell -count=1 -v
SHELTON_WEB_BROWSER_SMOKE=1 go test ./cmd/shelton -run TestDashboardSinglePageBrowserSmoke -count=1 -v
SHELTON_WEB_BROWSER_SMOKE=1 go test ./cmd/shelton -run TestDashboardMobileBrowserSmoke -count=1 -v
```

覆盖：token 只经表单进入 `sessionStorage`、`/local/health` feature/workspace
探测、默认 key `web:local:default` 校验、`/commands` 的 `message` 结果不再
POST `/messages`（provider 请求数证明只执行一次 turn）、审批 once、工具活动、
Stop 取消、New session、SSE 断线重载历史，以及控制面关闭时降级为
`/messages` 且斜杠命令客户端拒绝。浏览器测试驱动真实二进制 `serve`、fake
OpenAI-compatible provider 与 headless Chrome（DevTools pipe），默认 skip。

### 3.10 Gateway 事件游标

```bash
go test ./internal/gateway -run 'TestEventCursor' -count=1 -v
go test ./internal/localapi -run 'TestGatewayEvent' -count=1 -v
go test ./internal/app -run 'TestLocalGatewayEvents' -count=1 -v
```

覆盖 `evt_<seq>` 解析、分页/`has_more`、会话过滤、fresh reader 从最老保留事件
开始、裁剪/超前 cursor/空投影的 `Reset`、非法 cursor→400、limit/会话校验、
bearer 认证、控制面关闭时 404，以及真实 store 上的投影脱敏（响应不含
principal/inbox/outbox/payload 与具体敏感 id）。

SSE 跟随（`/local/gateway/events/stream`）单独覆盖：首帧回放与 `reset` 帧、
`id`/`event`/`data` 帧格式、`Last-Event-ID` 归一化与 query `cursor` 优先、
500ms 跟随新事件、`has_more` 积压续读、并发 16 连接上限→429、请求上下文取消
时处理函数返回、控制面关闭 404、真实 store 上回放/跟随/裁剪 reset 与投影
脱敏。

### 3.11 历史 milestone：M6 集成门禁与零迁移（当时 schema v5）

```bash
make gate
# 只跑 demo：
go test ./cmd/shelton -run '^TestM6GateDemo$' -count=1 -v -timeout 20m
```

`TestM6GateDemo` 用真实二进制启动一个 `serve`（Unix socket、控制面开启、
`server.session_cache_size=2`），由脚本化 SSE provider 驱动：Web chat 的
`/commands` + SSE 单次提交与历史、gateway 事件游标的原始投影键、
ACP 的 initialize/workspace/mcpServers 拒绝、多轮历史、LRU 驱逐与重开、
terminal 工具审批、`session/cancel`、以及 `doctor`/`backup`/`restore` 的
schema v5 零迁移。`scripts/m6-gate.sh` 在有 `v1.1.0` tag 时构建 v1.1 二进制并
运行 `TestM6VersionInterop`，验证 v1.1 可对 v1.2 profile 执行 `doctor` 与
`session search`；无 tag 时明确 SKIPPED。详见
[m6-gate-report.md](./archive/reports/m6-gate-report.md)。

### 3.12 M7 集成门禁与零迁移

```bash
make gate
# 只跑 demo：
go test ./cmd/shelton -run '^TestM7GateDemo$' -count=1 -v -timeout 20m
```

`TestM7GateDemo` 用真实二进制启动一个回环 TCP `serve`（bearer token 写在
`<home>/run/api.token`，控制面开启，`agent.max_tokens_per_turn=1000`），由
脚本化 SSE provider 驱动：80% `budget.warning`；工具调用越界时
`budget.exceeded`、工具不执行、assistant tool-call + `CANCELED` 结果与确定性
摘要落盘；子 Agent 与 cron run 在同一上限停止并分别以 `[budget reached]`
前缀/run 输出收尾；`/local/metrics` 无 token/错 token 401、正确 token 200
且为 `text/plain; version=0.0.4`，实时计数器与真实状态一致；停止 `serve` 后
`session list --json`、`session search`、`session delete --dry-run` 与正式
删除，删除后 FTS 不再命中；审计含 budget/subagent/cron/session.deleted 且
不含 prompt 正文；`doctor` 报告 schema 5 零迁移。

`scripts/m7-gate.sh` 在有 `v1.2.2` tag 时构建该版本二进制并运行
`TestM7VersionInterop`：v1.2.2 对 v1.3 profile 执行 `doctor`（schema 5）、
`session search` 与 `backup`，当前二进制再 `restore` 并复核消息可见；无 tag
时明确 SKIPPED。详见 [v1.3-release-checklist.md](./archive/reports/v1.3-release-checklist.md)。

### 3.13 自动会话标题与零迁移

```bash
go test ./internal/app -run 'TestTitle|TestChatWritesAutomaticTitle|TestRuntimeWritesAutomaticTitle' -count=1 -v
go test ./internal/store/sqlite -run 'TestSetConversationTitle|TestConversationOpeningTexts|TestTitleMetadata' -count=1 -v
```

覆盖每个 conversation 首次成功 turn 后只写一次标题（第二次 schedule 不覆盖）、
`auxiliary.title` 模型输出清洗/usage/定价、模型失败与空输出回退确定性标题、
已有标题零调用、cron/subagent 跳过、并发单飞与 Close 后 schedule no-op、
未定价且启用成本上限时的 `budget.cost_unknown` 事件、standalone chat 与真实
Runtime 端到端、`budget_exceeded` 跳过，以及 `ConversationOpeningTexts` 跨
压缩段取首条 user/assistant 文本；store 测试同时验证 metadata 标题不改变
schema（仍 v5），旧 `conversations.title` 列不被覆盖，且
`ListSessions`/`ListSessionSummaries`/`ShowSession` 优先返回 metadata 标题。

### 3.14 M8 集成门禁与零迁移

```bash
make gate
# 只跑 demo：
go test ./cmd/shelton -run '^TestM8GateDemo$' -count=1 -v -timeout 20m
```

`TestM8GateDemo` 用真实二进制启动回环 TCP `serve`（bearer token 写在
`<home>/run/api.token`，控制面开启）与 Webhook gateway，由脚本化 provider
和签名回调驱动：`serve` 持锁时 `session search`/`session list` 可用；
`attach --resume` 按 session id 恢复并经共享命令面执行 `/status`、
`/model`（显示/切换/下一轮 provider 实际收到新模型）、`/skills reload` 与
只读 `/memory`；重启 `serve` 后 `/model` 切换仍持久化。群聊路由对
`/memory`、`/skills`、`/skills reload`、`/model` 返回私聊限制提示，私聊
路由正常执行。在线删除先 `dry_run`（搜索仍有命中），在存在 SSE 订阅者时
返回 409，关闭订阅后真实级联删除，搜索归零，新消息创建新 session id。
Gateway 事件 SSE 验证匿名 401、回放、REST 游标续接、实时跟随与超前游标
`reset`，投影不含正文。自动标题在首次 turn 后出现在 `session list`、
`session show` 与 Dashboard `conversation_title`，第二轮不覆盖。最后校验
审计含 `session.model.changed`/`session.deleted` 且不含 prompt 正文，
`doctor` 报告 schema 仍为 5。

`scripts/m8-gate.sh` 在有 `v1.3.0` tag 时构建该版本二进制并运行
`TestM8VersionInterop`：v1.3 对 v1.4 profile 执行 `doctor`（schema 5）、
`session search`、`session list` 与 `backup`，当前二进制再 `restore` 并
复核消息可见；无 tag 时明确 SKIPPED。详见
[v1.4-release-checklist.md](./archive/reports/v1.4-release-checklist.md)。

### 3.15 M9 集成门禁与零迁移

```bash
make gate
# 只跑 demo：
go test ./cmd/shelton -run '^TestM9GateDemo$' -count=1 -v -timeout 10m
```

`TestM9GateDemo` 用真实二进制、脚本化 provider、loopback SearXNG 兼容端点
与 Streamable HTTP MCP server 跑完一个 `chat -q` turn：provider 依次请求
`web_search`、`mcp__remote__ping`、`web_extract`（metadata URL）与最终回答；
断言工具定义包含三者、搜索结果与 MCP 结果进入下一轮、`web_extract` 返回
`URL_REJECTED`、JSONL 审计含 `tool.call` 但不含搜索 query、URL token、页面
标题或 MCP header 密钥，`doctor` 报告 schema 5。`TestM9VersionInterop` 用
`v1.4.0` 二进制在删除 `web`/MCP transport 键的配置下执行 `doctor`、
`session search` 与 `backup`，再由 v1.5 `restore`。无 `v1.4.0` tag 时
`make gate` 明确 SKIPPED；真实公网抓取不在自动化范围内。

## 4. 真实依赖验收

以下测试默认 skip，需要显式环境变量或外部服务：

| 测试 | 启用方式 |
|---|---|
| Docker 容器 | 需要 `docker` CLI + daemon + 镜像；`make gate` 会自动跑 |
| SSH | `SHELTON_SSH_TEST_*`（host/port/user/key/known_hosts/workspace） |
| Telegram | 需要真实 bot token，手工按 [m2-telegram-gateway.md](./m2-telegram-gateway.md) 验收 |
| 真实模型 | 自备 provider key，手动 `chat`/`doctor --connectivity` |
| M4 真实二进制演练 | `SHELTON_M4_GATE=1` 或 `make gate`；Windows skip |
| M6/v1.2 集成门禁 | `make gate`；v1.1 互开子项需要本地 `v1.1.0` tag，否则 SKIPPED |
| M7/v1.3 集成门禁 | `make gate`；v1.2.2 互开子项需要本地 `v1.2.2` tag，否则 SKIPPED |
| M8/v1.4 集成门禁 | `make gate`；v1.3 互开子项需要本地 `v1.3.0` tag，否则 SKIPPED |
| M9/v1.5 集成门禁 | `make gate`；v1.4 互开子项需要本地 `v1.4.0` tag，否则 SKIPPED；真实公网抓取仍需手工 |
| M10/v1.6 集成门禁 | `make gate`；v1.5 互开子项需要本地 `v1.5.0` tag，否则 SKIPPED；真实 thinking provider 仍需手工 |
| M11/v1.7 集成门禁 | `make gate`；v1.6 互开子项需要本地 `v1.6.0` tag，否则 SKIPPED；真实视觉 provider、Telegram/ACP 手工验收仍需执行 |
| M12/v1.8 集成门禁 | `make gate`；覆盖迁移 0006、queue 生命周期/恢复、CLI 队列与 schema 6；v1.7 回滚需备份 |
| M13/v1.9 集成门禁 | `make gate
make gate
make gate`；审批策略、审计查询/导出、age 加密备份与 doctor security |
| Web chat 浏览器验收 | `SHELTON_WEB_BROWSER_SMOKE=1`，需要 Chrome/Chromium；本机通过 |
| Windows 发布冒烟 | CI `windows-latest` 运行 `TestReleaseSmoke`（必过）；本机用 `internal/config` 的 Windows home 测试验证路径插值 |
| 升级 | `UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke` |
| 72h soak | `make soak SOAK_DURATION=72h ...` |
| 部署 | 干净 VM/容器、systemd reboot、macOS launchd、Docker Compose |

### 4.1 真实端点手动验收

```bash
export SHELTON_HOME=$(mktemp -d)
cp config.example.yaml "$SHELTON_HOME/config.yaml"
cp .env.example "$SHELTON_HOME/.env"
chmod 600 "$SHELTON_HOME/.env"
# 编辑 config.yaml / .env，填入真实端点和密钥
./bin/shelton config check
printf '记住数字 42。\n' | ./bin/shelton chat -q
printf '我刚才让你记住什么？\n' | ./bin/shelton chat --resume <session-id> -q
```

最后一条应基于历史回答“42”。

### 4.2 Soak

```bash
# 短跑
SOAK_DURATION=15s SOAK_INTERVAL=1s SOAK_WORKERS=2 \
  SOAK_REPORT=/tmp/shelton-soak-15s.json make soak

# 发布门禁
make soak SOAK_DURATION=72h SOAK_INTERVAL=5s SOAK_WORKERS=2 \
  SOAK_REPORT=/var/tmp/shelton-soak-72h.json
```

Soak 采样 `/proc` RSS/线程/FD、SQLite/WAL、`/healthz` 与 goroutine，断言健康、
增长上界、SIGTERM 退出 0、WAL ≤1 MiB、usage 调用数、cron 无失败。结果写入
JSON 报告。仓库只记录 10 分钟缩放结果；72h 需发布前复跑。

## 5. 发布前门禁

本机无法完成、必须在对应环境执行：

- [ ] `make check` + 未缓存 race
- [ ] 五平台交叉编译与归档校验和
- [ ] macOS/Windows 运行时验证（CI 或真机）
- [ ] 真实 Docker：无网络、只读根、cap-drop、宿主文件不可读
- [ ] 真实 SSH：连接/认证/主机密钥/远端 workspace/文件工具
- [ ] 真实 Telegram 端到端（配对、命令、审批、媒体、重试）
- [ ] 干净 VM/容器 `install.sh` + systemd/launchd/Compose
- [ ] 真实 systemd reboot 自动重启
- [ ] 72h soak
- [ ] 备份/恢复演练与离机加密

## 6. 测试约定

- 表驱动；错误码用类型判断，不比较字符串。
- 使用 `t.TempDir()`；显式 `SHELTON_HOME`，不触碰真实 `~/.shelton`。
- fake provider 用 `httptest.Server`；不访问公网。
- 安全测试覆盖路径逃逸、审批绕过、注入、gateway 未授权、密钥泄漏。
- Prompt/消息/压缩改动加 golden 或不变量测试。
- 并发改动跑 `-race`；不要用 `time.Sleep` 碰运气，使用 channel/条件等待。
- 测试失败必须修复或 `t.Skip` 并说明原因。
- 不执行 `rm -rf`、格式化、修改系统配置等破坏性命令。

## 7. 已知盲区

- 自动化测试不验证真实模型质量、真实缓存命中率或真实网络故障。
- M4 磁盘满用 SQLite `max_page_count` 触发 `SQLITE_FULL`，不是真实磁盘 ENOSPC；
  M4 gateway 断网只覆盖 Webhook 回调，Telegram 网络故障未自动演练。
- fake Docker 验证参数和命令路径，不验证内核隔离。
- 本机无 sshd 时 SSH 真实集成未执行。
- Windows 只做交叉编译和部分测试；进程树清理、PTY、Unix socket 行为不同。
- Dashboard 的浏览器验收只覆盖 Chat 面板功能（opt-in），没有视觉回归、可访问性
  审计或非 Chrome 浏览器矩阵。
- 保留期清理有边界/默认值/不触碰用户数据的单元测试，但不覆盖长期磁盘压力或
  TB 级 profile；窗口内日志按大小轮转仍依赖外部工具。


## M17 会话恢复/分支/归档

```bash
make gate
```

覆盖 Store Resume/Fork/Archive、Runtime lifecycle、Local API 与 Dashboard 静态测试、schema 迁移与构建。
