# Shelton

Shelton 是一个用 Go 实现的**本地优先、自托管、单二进制 personal agent**。它把
对话、工具执行、长期记忆、技能、定时任务、子 Agent、Telegram/Webhook 接入和
本地 HTTP API 放在一个进程里；数据保存在本地 SQLite 和 Markdown 文件。

- 一个二进制 `shelton`，无 cgo、无外部数据库、无消息队列。
- 每个 profile 一个常驻运行时；CLI 通过 Unix socket/回环 TCP 附着。
- 模型可接 OpenAI Chat Completions、OpenAI Responses 或 Anthropic Messages；
  本地 OpenAI-compatible 服务也可用。
- 默认安全：审批、硬黑名单、路径守卫、gateway 默认拒绝、密钥只进 `.env`。

当前状态：**M0–M15 已完成；v1.1.0、v1.2.0–v1.2.2、v1.3.0 与 v1.4.0 已发布**
（2026-12-06；v1.4.0 tag `81da482`，Release run `47654673255`；v1.3.0 tag
`da46091`，Release run `47622668098`）。v1.5/M9 已完成：默认关闭的
`web_extract`/`web_search`、NetGuard SSRF 底线与 MCP Streamable HTTP；
v1.5.0 已发布（tag `d05cc52`，Release run `47724063981`；真实公网/平台
与 72h soak 留发布后验收）。v1.6.0/M10 已发布（2026-12-07；tag `v1.6.0` →
`7c4cf69`，Release run `47823294043`；GitHub Release 7 资产与 GHCR
`v1.6.0`/`latest`）：模型目录与 `model.metadata` 覆盖、Provider 总/空闲
超时与可见输出前有界重试、`doctor` 模型诊断、`session show` 上下文估算与
gateway 轮次间后台压缩；零迁移，schema 仍 v5。v1.7.0/M11 已发布（2026-12-07；
tag `v1.7.0` → `2f5f8ee`，Release run `47847170939`；GitHub Release 7 资产与
GHCR `v1.7.0`/`latest`）：图片/文本/PDF 附件统一入口、内容寻址附件库、
视觉能力降级与 retention/EXIF。v1.8.0/M12 已发布（2026-12-07；tag `v1.8.0` →
`bd3266d`，Release run `47860423606`；GitHub Release 7 资产与 GHCR
`v1.8.0`/`latest`）：迁移 0006/schema v6、`session_queue` durable queue、
queued 重启恢复/dispatched 不重放、queue list/clear API/CLI 与 Runtime
CLI/ACP/Web 后台压缩；M12-04 Dashboard 队列面板与 M12-07 子 Agent 预算树
待后续。v1.9.0/M13 已发布（2026-12-08；tag `v1.9.0` → `c91ca1c`，Release
run `47950928486`；GitHub Release 7 资产与 GHCR `v1.9.0`/`latest`）：审批
策略、审计查询、age 加密备份、安全诊断、session 授权持久化与 session
export；M13-06 的 always/tool 持久化、M13-07 profile 擦除与 M13-08 附件扫描
待后续。v1.10.0/M14 已发布（2026-12-08；tag `v1.10.0` → `a700538`，Release run
`47999265774`；GitHub Release 7 资产与 GHCR `v1.10.0`/`latest`）：队列
Dashboard/doctor、子 Agent 预算树、附件 finding、duration histogram、
m14-gate、持久 always 授权与 profile 导出/擦除。v1.11/M15 正在实现：
Paseo/ACP 就绪检查、命令发现、`/session`/`/budget`、附件命令路由与
`shelton status`（P0 已完成并通过 m15-gate，待发布）。
M5 引入 Gateway 控制面：Telegram/Webhook 入站经持久 inbox、出站经持久
outbox，Local API/attach/chat 统一走 Command Service（同步请求/响应仍直接
返回，不写异步 outbox），cron/subagent 使用 internal origin；
`gateway.control_plane.enabled` 自 v1.1.0 起默认 `true`，可设回 `false`
回滚到 v1.0 路径。v1.2 新增 session actor LRU/空闲回收、ACP v1 编辑器桥
（`shelton acp`）、浏览器 Web chat（Dashboard 的 Chat 面板）、本地 gateway
事件游标、Windows 配置 smoke 修复与 M6 集成门禁（零迁移，schema 仍 v5）。
v1.2.2 让一个 `serve` 可同时服务多个 ACP 项目：每个 session 绑定编辑器的
`cwd` 并随会话持久化，编辑器重启后经 `session/load` 恢复；同时修复
DeepSeek 思考模式下大工具调用被截断或累计参数解析失败的问题。
v1.3 是“可靠运营”版本：预算按 turn token / conversation 成本硬停止；
`shelton session list/show/delete` 提供只读查询与 conversation 级联删除
（v1.4 起删除可加 `--online` 在 serve 运行时安全执行）；
Bearer 认证的 `GET /local/metrics` 导出低基数 Prometheus 文本；
`gateway.control_plane.limits` 可配置限流/容量/保留期；artifacts、审计与
终态 cron run 按窗口清理，`doctor` 增加只读容量报告；attach 增加
`/compact`、只读 `/skills`/`/memory`；并修复 `security.protected_paths`
未传入执行环境的问题（零迁移，schema 仍 v5）。
v1.4 是“会话连续性与统一入口”版本：`session search` 可在 serve 运行时
只读执行；`attach --resume` 按 session id 恢复，共享命令面新增 `/model`
与 `/skills reload`；外部群聊/频道拒绝 `/memory`、`/skills`、
`/skills reload`、`/model`（私聊与本地/ACP/Web 允许）；`session delete
--online` 在 serve 运行时做前置条件检查后安全级联删除；Bearer 认证的
gateway 事件 SSE 支持回放、跟随与 reset；CLI 会话首次成功 turn 后自动
生成一次标题（默认确定性回退，配置 `auxiliary.title` 时用辅助模型）。
零迁移、零新增配置键，schema 仍 v5。发布前仍需在真实
Docker/macOS/Windows/干净 VM、真实 Telegram 与 72h soak 上完成人工门禁，
见 [docs/limitations.md](./docs/limitations.md)、
[docs/release-notes-v1.4.md](./docs/archive/release-notes/release-notes-v1.4.md) 与
[docs/v1.4-release-checklist.md](./docs/archive/reports/v1.4-release-checklist.md)
（历史版本见 [docs/release-notes-v1.3.md](./docs/archive/release-notes/release-notes-v1.3.md)）。

## 能做什么

| 能力 | 说明 |
|---|---|
| 对话 | `shelton chat` 流式输出、SQLite 持久化、`--resume`、上下文压缩、v1.4 自动会话标题 |
| 工具 | `terminal`、`process`、文件读写/补丁/搜索、`memory`、技能、`session_search`、`cronjob`、`delegate_task`；v1.5 可选 `web_extract`/`web_search`（默认关闭） |
| 记忆 | `MEMORY.md`/`USER.md`，按 rune 限额、`§` 条目、注入/凭据扫描、会话冻结 |
| 技能 | `SKILL.md` 发现/索引/正文加载、Hub 导入、bundles、只读外部目录 |
| 常驻 | `shelton serve` + `attach`，本地 HTTP API + SSE，单 profile 锁 |
| 编辑器 | `shelton acp`：ACP v1 stdio 瘦客户端，复用运行中的 serve |
| Dashboard | 只读会话/记忆/技能/cron/配置/日志/用量/健康；cron 操作需确认；Chat 面板经 Local API 对话 |
| Gateway | Telegram 长轮询、Webhook HMAC；配对、allowlist、默认拒绝；v1.1 持久 inbox/outbox 控制面 |
| 自动化 | cron（五段/`every`/`at`）、脚本任务、子 Agent worker pool |
| MCP | stdio 与 Streamable HTTP server tools，`mcp__<server>__<tool>`，env/header 白名单与审批 |
| 执行环境 | local / Docker（只读根、cap-drop、无网络）/ SSH（严格 host key） |
| 观测 | usage/成本、每日 JSONL 审计、`/healthz`、Prometheus `/local/metrics`、`doctor`（含容量报告）、gateway 事件游标与 SSE 跟随、soak |
| 数据保护 | artifact/审计/cron run 保留期清理、Checkpoint/rollback、`backup`/`restore`、发布归档 + SHA256 |

## 要求

- Go 1.25+（从源码构建）。
- 构建不要求 CGO（`CGO_ENABLED=0`）；`go test -race` 需要 C 工具链。
- 可选：`docker`（Docker 后端/镜像）、OpenSSH（SSH 后端）、`git`（Checkpoint）、
  `zip`/`python3`（Windows 归档）、`gpg`（签名）、`staticcheck`。

## 安装

从 GitHub Release 下载并校验安装：

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version v1.0.0
```

或从本地 checkout/归档：

```bash
bash install.sh
bash install.sh --archive dist/shelton_v1.0.0_linux_amd64.tar.gz
bash install.sh --home /srv/shelton --bin-dir /usr/local/bin
```

`install.sh` 只接受 HTTPS/`file://`，默认校验 `SHA256SUMS`，用严格成员白名单
解包；创建 0700 目录和 0600 文件，不覆盖已有 `config.yaml`/`.env`，安装后运行
`version`、`config check` 和首次 `doctor`。不会自动启动服务。

升级时先备份，再用相同方式覆盖安装；配置、`.env`、记忆与数据库会保留：

```bash
shelton backup --out ~/shelton-pre-v1.0.0.tar.gz
bash install.sh --version v1.0.0
shelton doctor
```

从源码构建：

```bash
make build
./bin/shelton version
# 或
go install ./cmd/shelton
```

常驻部署示例：`deploy/systemd/shelton.service`、`deploy/launchd/com.shelton.agent.plist`、
`deploy/docker-compose.yml`。完整安装、升级、备份、恢复见
[docs/deploy.md](./docs/deploy.md)。

## 5 分钟快速开始

### 1. 准备 profile

```bash
export SHELTON_HOME=~/.shelton
mkdir -p "$SHELTON_HOME"
cp config.example.yaml "$SHELTON_HOME/config.yaml"
cp .env.example "$SHELTON_HOME/.env"
chmod 600 "$SHELTON_HOME/.env"
```

`config.example.yaml` 默认使用 OpenRouter；在 `.env` 填入：

```bash
OPENROUTER_API_KEY=你的密钥
```

也可以换成任意 OpenAI-compatible 端点：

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
  file: '${SHELTON_HOME}/logs/shelton.log'
```

`openai_chat` 的端点是 `<base_url>/chat/completions`，不会自动补 `/v1`。本地
端点不需要密钥时可省略 `api_key_env`。

Anthropic：

```yaml
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
```

OpenAI Responses：

```yaml
providers:
  openai:
    type: openai_responses
    base_url: https://api.openai.com/v1
    api_key_env: [OPENAI_API_KEY, OPENAI_API_KEY_BACKUP]
```

更多端点、fallback、多 key、定价见 [docs/providers.md](./docs/providers.md)。

### 2. 检查并对话

```bash
shelton config check
shelton doctor
shelton chat
```

```text
Shelton dev (standalone)
profile: default
home:    /home/you/.shelton
model:   openrouter/anthropic/claude-sonnet-4.6
session: sess-...
Type /help for commands, /exit to quit.
> 你好，请用三句话介绍你自己。
```

退出后恢复：

```bash
shelton chat --resume sess-...
```

单轮/管道：

```bash
printf '用一句话解释 goroutine。\n' | shelton chat -q
```

`-q` 下 assistant 文本写 stdout，session id/usage 写 stderr。交互 TTY 会显示
危险命令审批，用 `/approve`/`/deny` 响应；管道/无头模式需要审批的命令
fail-closed。

### 3. 常驻与 attach（可选）

```bash
# 终端 1
shelton serve

# 终端 2
shelton attach
```

默认 Unix socket `<profile>/run/shelton.sock`；同一 profile 只能有一个 serve。
需要浏览器/其他本地进程访问时：

```bash
shelton serve --listen tcp://127.0.0.1:7788
shelton attach --server http://127.0.0.1:7788
```

TCP 只接受回环地址，随机 bearer token 写入 `0600` 的 `<profile>/run/api.token`，
不打印。浏览器打开 `http://127.0.0.1:7788/dashboard/`，粘贴 token 文件内容。
Dashboard 的 **Chat** 面板可以直接对话：默认 key `web:local:default`，支持
流式文本、工具活动、审批 once/session/deny、Stop 与 New session；控制面开启时
走 `/commands`，关闭时降级为 `/messages`（斜杠命令提示不可用）。token 仅保存在
当前标签页的 `sessionStorage`。详见 [docs/web-chat.md](./docs/web-chat.md)。

### 4. 编辑器（ACP，可选）

支持 ACP v1 的编辑器可以把 external agent 命令设为：

```bash
shelton acp
```

桥进程通过 stdin/stdout 说 JSON-RPC，所有会话、工具、审批与持久化仍由已
运行的 `shelton serve` 完成；它不打开 SQLite、不取 profile 锁。一个 `serve`
可同时服务多个 ACP session，每个 session 绑定编辑器的 `cwd` 并随会话保存、
恢复；目录必须等于 `agent.workspace` 或位于 `agent.workspace_roots` 白名单
内。prompt 当前仅支持文本（≤64 KiB）。会话 key 形如 `acp:local:<hex>`，
离开编辑器后可用 `shelton attach --session <key>` 继续。
TCP 运行时加 `--server http://127.0.0.1:7788 --token-file <profile>/run/api.token`。
详见 [docs/acp.md](./docs/acp.md)。

### 5. 第一个技能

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

printf '/check auth changes\n' | shelton chat -q
```

技能正文作为 user 消息注入，system prompt 不变。也可以用 Hub 安装：

```bash
shelton skills install official/skill-authoring
shelton skills list
```

### 6. Telegram / Webhook（可选）

```yaml
gateway:
  enabled: true
  default_deny: true
  pairing:
    enabled: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
```

```bash
# ~/.shelton/.env
TELEGRAM_BOT_TOKEN=...
```

重启 `shelton serve`；未授权私聊会收到配对码，在本机批准：

```bash
shelton pairing list
shelton pairing approve telegram <code>
```

Webhook 需要 ≥16 字节 `WEBHOOK_SECRET` 和 `gateway.webhook.routes`，签名算法见
[docs/gateways.md](./docs/gateways.md)。

## 常用命令

| 命令 | 作用 |
|---|---|
| `shelton chat` | standalone REPL；`-q` 单轮；`--resume <id>` |
| `shelton serve` | 常驻运行时、local API、gateway、cron |
| `shelton attach` | 附着到 serve；`--session <key>` 或 `--resume <session-id>` |
| `shelton acp` | ACP v1 编辑器桥（stdio，复用运行中的 serve） |
| `shelton config check` | 校验配置/home/profile（不联网） |
| `shelton doctor` | 检查权限、DB、迁移、锁、磁盘；`--connectivity` |
| `shelton usage` | 用量与估算成本；`--today`/`--session`/`--model`/`--json` |
| `shelton session search` | 跨会话检索；只读，可在 serve 运行时执行 |
| `shelton session list\|show` | 只读会话元数据/血缘；可在 serve 运行时执行 |
| `shelton session delete` | 按 conversation 级联删除；离线需停止 serve，`--online` 走运行中的 serve；`--yes`、`--dry-run` |
| `shelton session queue` | durable queue 只读列表（serve 运行中可用）或离线取消 queued 行 |
| `shelton session export` | 导出单个会话的 metadata、消息与引用附件 |
| `shelton profile export` | 导出可读 profile 数据，排除 `.env`、run、日志与密钥 |
| `shelton profile erase` | 默认 dry-run；备份后二次确认擦除用户数据，保留 config/.env/backups |
| `shelton approvals revoke` | 撤销一个持久 shell always 授权 |
| `shelton status` | 只读查看版本、serve、数据库、队列与 runtime 状态 |
| `shelton paseo doctor` | 检查 Paseo ACP provider 与运行中的 serve |
| `shelton acp --print-commands` | 输出 ACP/Paseo 可用的斜杠命令（可 `--json`） |
| `shelton paseo setup` | 打印/校验 Paseo provider 配置；`--write` 备份后写入 |
| `shelton completion` | 输出 bash/zsh/fish completion |
| `shelton update` | 检查/安装 GitHub 最新 Release；`--restart` 可备份并重启服务 |
| `shelton audit query` | 查询脱敏工具/审批审计；支持过滤、`--json` 与 JSONL 导出 |
| `shelton backup keygen` / `--encrypt-to` | 生成 age identity，或加密 profile 备份 |
| `shelton restore --identity` | 恢复 age 加密备份 |
| `shelton pairing list\|approve\|revoke` | 管理 DM 配对 |
| `shelton cron list\|show\|add\|pause\|resume\|run\|runs\|delete` | 管理 cron；需停止 serve |
| `shelton skills list\|install\|lock\|verify` | 技能与 Hub |
| `shelton skills bundle ...` | 技能组合 |
| `shelton curator status\|review\|apply\|rollback` | 记忆/技能建议 |
| `shelton checkpoint list\|rollback\|rollback-session\|audit` | 工作区快照 |
| `shelton backup` / `restore --from <archive> --yes` | 备份/恢复；需停止 serve |

交互命令：`/help`、`/new`（`/reset`）、`/stop`、`/status`、`/model [name]`、
`/queue [msg]`、`/approve`、`/deny`、`/skills [reload]`、`/memory`、`/compact`、
`/resume <id>`、`/exit`、`/<skill> [args]`。`attach` 控制面开启（默认）时另支持
`/compact`、`/skills`、`/skills reload`、`/memory` 与 `/model [name]`
（`/compact`、`/skills reload` 与 `/model` 切换仅 idle；`/resume` 以
`attach --resume <session-id>` 启动参数提供）。
Telegram/webhook 私聊支持同一内容型命令集，群聊拒绝 `/skills`、`/skills reload`、
`/memory` 与 `/model`；其余命令见 [docs/gateways.md](./docs/gateways.md)。

## 配置要点

- 默认 home：`~/.shelton`（Linux/macOS）、`%LOCALAPPDATA%\shelton`（Windows）。
- 命名 profile：`<home>/profiles/<name>/`；`default` 使用根目录。
- 优先级：CLI flags > 进程环境 > profile `.env` > base `.env` > `config.yaml` >
  默认值。
- YAML 严格字段校验；`${VAR}` 在解析前插值；引用变量时加引号。
- 密钥只放 `.env`/进程环境；provider 用 `api_key_env`，不要写 `api_key`。
- 日志 `0600`、目录 `0700`；审计默认 `logs/audit-YYYY-MM-DD.jsonl`。

完整字段、默认值和校验见 [docs/configuration.md](./docs/configuration.md)。

## 文档

### 入门与参考

| 文档 | 内容 |
|---|---|
| [docs/getting-started.md](./docs/getting-started.md) | 安装、provider、首次对话、serve/attach、验收清单 |
| [docs/configuration.md](./docs/configuration.md) | 全部配置节、默认值、环境变量、常见错误 |
| [docs/providers.md](./docs/providers.md) | 模型解析、端点、密钥池、fallback、定价 |
| [docs/models.md](./docs/models.md) | 模型目录/元数据、超时/重试、doctor 诊断、上下文估算与后台压缩 |
| [docs/attachments.md](./docs/attachments.md) | 图片/文本附件、CLI/Telegram/Web/ACP 入口、限额、存储与回滚 |
| [docs/durable-automation.md](./docs/durable-automation.md) | durable queue、重启恢复、at-most-once 与 schema v6 |
| [docs/security-governance.md](./docs/security-governance.md) | 审批策略、审计查询、age 加密备份与安全诊断 |
| [docs/tools.md](./docs/tools.md) | 工具参数、工具集/预设、审批、执行环境、MCP |
| [docs/web.md](./docs/web.md) | Web 工具、NetGuard SSRF 底线、搜索 provider、审计与限制 |
| [docs/memory.md](./docs/memory.md) | 记忆格式、工具、冻结、容量、Curator |
| [docs/skills.md](./docs/skills.md) | 技能格式、发现、调用、Hub、bundles |
| [docs/automation.md](./docs/automation.md) | cron 与子 Agent |
| [docs/gateways.md](./docs/gateways.md) | Telegram/Webhook 配置、授权、签名 |
| [docs/acp.md](./docs/acp.md) | ACP v1 编辑器桥、workspace、审批与限制 |
| [docs/security.md](./docs/security.md) | 威胁模型、审批、路径、密钥、gateway、备份 |
| [docs/troubleshooting.md](./docs/troubleshooting.md) | 锁、DB、provider、gateway、权限、环境 |
| [docs/faq.md](./docs/faq.md) | 常见问题与设计取舍 |
| [docs/migration.md](./docs/migration.md) | 从 Hermes/Claude Code 迁移 |
| [docs/limitations.md](./docs/limitations.md) | 已知限制与发布前门禁 |

### 运维与深入

| 文档 | 内容 |
|---|---|
| [docs/deploy.md](./docs/deploy.md) | install.sh、systemd/launchd/Compose、升级、备份恢复 |
| [docs/release.md](./docs/release.md) | 五平台归档、签名、Docker、CI |
| [docs/windows.md](./docs/windows.md) | Windows 限制与 WSL2 |
| [docs/m2-serve-attach.md](./docs/m2-serve-attach.md) | serve/attach、本地 API、崩溃恢复 |
| [docs/m3-dashboard.md](./docs/m3-dashboard.md) | Dashboard 页面、token、CSRF |
| [docs/web-chat.md](./docs/web-chat.md) | Dashboard Chat 面板、session key、控制面/降级、审批、浏览器验收 |
| [docs/m2-observability.md](./docs/m2-observability.md) | usage、定价、审计、doctor、healthz、`/local/metrics` |
| [docs/m3-checkpoint.md](./docs/m3-checkpoint.md) | 快照、回滚、配额、排除 |
| [docs/m3-curator.md](./docs/m3-curator.md) | 记忆/技能建议与回滚 |
| [docs/m2-session-search.md](./docs/m2-session-search.md) | 检索语法、过滤、游标 |
| [docs/m2-mcp.md](./docs/m2-mcp.md) | MCP 配置（stdio/Streamable HTTP）、env/header、审批、限制 |
| [docs/m3-docker-backend.md](./docs/m3-docker-backend.md) | Docker 加固与限制 |
| [docs/m3-ssh-backend.md](./docs/m3-ssh-backend.md) | SSH 配置与错误分类 |
| [docs/m3-anthropic-adapter.md](./docs/m3-anthropic-adapter.md) | Anthropic 重放、缓存断点 |
| [docs/m3-responses-fallback.md](./docs/m3-responses-fallback.md) | Responses、fallback、key pool |
| [docs/m3-skills-hub.md](./docs/m3-skills-hub.md) | Hub 导入、lock、审计 |
| [docs/m2-telegram-gateway.md](./docs/m2-telegram-gateway.md) | Telegram 验收 |
| [docs/m2-webhook-gateway.md](./docs/m2-webhook-gateway.md) | Webhook 签名与状态码 |
| [docs/m3-gate-report.md](./docs/archive/reports/m3-gate-report.md) | M3 门禁方法与结果 |
| [docs/m4-perf-report.md](./docs/archive/reports/m4-perf-report.md) | M4 性能基线、故障演练与限制 |
| [docs/release-notes-v1.0.0.md](./docs/archive/release-notes/release-notes-v1.0.0.md) | v1.0.0 发布说明与升级步骤 |
| [docs/release-notes-v1.1.0.md](./docs/archive/release-notes/release-notes-v1.1.0.md) | v1.1.0 Gateway 控制面、升级/回滚与限制 |
| [docs/release-notes-v1.9.md](./docs/archive/release-notes/release-notes-v1.9.md) | v1.9.0 安全治理发布说明 |
| [docs/release-notes-v1.10.md](./docs/archive/release-notes/release-notes-v1.10.md) | v1.10 可观测性与自动化收尾发布说明 |
| [docs/release-notes-v1.11.md](./docs/archive/release-notes/release-notes-v1.11.md) | v1.11.0 CLI 与 Paseo 交互增强发布说明 |
| [docs/release-notes-v1.11.1.md](./docs/archive/release-notes/release-notes-v1.11.1.md) | v1.11.1 ACP 命令发现修复说明 |
| [docs/release-notes-v1.8.md](./docs/archive/release-notes/release-notes-v1.8.md) | v1.8.0 durable queue/恢复发布说明 |
| [docs/release-notes-v1.7.md](./docs/archive/release-notes/release-notes-v1.7.md) | v1.7.0 多模态与附件发布说明 |
| [docs/release-notes-v1.6.md](./docs/archive/release-notes/release-notes-v1.6.md) | v1.6.0 模型与上下文韧性发布说明 |
| [docs/release-notes-v1.5.md](./docs/archive/release-notes/release-notes-v1.5.md) | v1.5.0 Web 工具、NetGuard、MCP Streamable HTTP 发布说明 |
| [docs/release-notes-v1.4.md](./docs/archive/release-notes/release-notes-v1.4.md) | v1.4.0 只读在线检索、统一命令面、在线删除、事件 SSE 与自动标题 |
| [docs/release-notes-v1.3.md](./docs/archive/release-notes/release-notes-v1.3.md) | v1.3.0 预算硬保护、会话生命周期、指标、保留治理与 attach 对齐 |
| [docs/release-notes-v1.2.2.md](./docs/archive/release-notes/release-notes-v1.2.2.md) | v1.2.2 ACP 多项目工作区、会话恢复与 provider 修复 |
| [docs/release-notes-v1.2.1.md](./docs/archive/release-notes/release-notes-v1.2.1.md) | v1.2.1 Windows SQLite URI 启动修复 |
| [docs/release-notes-v1.2.0.md](./docs/archive/release-notes/release-notes-v1.2.0.md) | v1.2 ACP/Web/事件游标/LRU、升级/回滚与限制 |
| [docs/v1-release-checklist.md](./docs/v1-release-checklist.md) | v1.0.0 发布检查清单 |
| [docs/v1.1-release-checklist.md](./docs/archive/reports/v1.1-release-checklist.md) | v1.1.0 发布检查清单与演练记录 |
| [docs/v1.2-release-checklist.md](./docs/archive/reports/v1.2-release-checklist.md) | v1.2.0 发布结果、v1.2.1 补丁与发布日步骤 |
| [docs/v1.2.2-release-checklist.md](./docs/archive/reports/v1.2.2-release-checklist.md) | v1.2.2 本机门禁、升级/部署演练与发布日步骤 |
| [docs/v1.5-release-checklist.md](./docs/archive/reports/v1.5-release-checklist.md) | v1.5.0 本机门禁、发布材料与发布日步骤 |
| [docs/v1.9-release-checklist.md](./docs/archive/reports/v1.9-release-checklist.md) | v1.9.0 安全治理门禁与发布结果 |
| [docs/v1.10-release-checklist.md](./docs/archive/reports/v1.10-release-checklist.md) | v1.10 门禁与发布结果 |
| [docs/v1.11-release-checklist.md](./docs/archive/reports/v1.11-release-checklist.md) | v1.11.0 门禁与发布结果 |
| [docs/v1.11.1-release-checklist.md](./docs/archive/reports/v1.11.1-release-checklist.md) | v1.11.1 门禁与发布结果 |
| [docs/v1.11.2-release-checklist.md](./docs/archive/reports/v1.11.2-release-checklist.md) | v1.11.2 门禁与发布结果 |
| [docs/v1.11.3-release-checklist.md](./docs/archive/reports/v1.11.3-release-checklist.md) | v1.11.3 门禁与发布结果 |
| [docs/release-notes-v1.12.md](./docs/archive/release-notes/release-notes-v1.12.md) | v1.12.0 会话恢复、分支与归档 |
| [docs/release-notes-v1.12.1.md](./docs/archive/release-notes/release-notes-v1.12.1.md) | v1.12.1 Gateway Discovery 补丁 |
| [docs/release-notes-v1.12.2.md](./docs/archive/release-notes/release-notes-v1.12.2.md) | v1.12.2 Gateway Discovery TCP URL 修复 |
| [docs/release-notes-v1.13.md](./docs/archive/release-notes/release-notes-v1.13.md) | v1.13.0 跨入口 ACP 生命周期与凭据韧性 |
| [docs/release-notes-v1.14.md](./docs/archive/release-notes/release-notes-v1.14.md) | v1.14.0 模型、会话、Dashboard 与插件兼容 |
| [docs/release-notes-v1.15.md](./docs/archive/release-notes/release-notes-v1.15.md) | v1.15.0 Model 管理体验统一 |
| [docs/release-notes-v1.16.md](./docs/archive/release-notes/release-notes-v1.16.md) | v1.16.0 内部契约统一（不删旧） |
| [docs/release-notes-v1.17.md](./docs/archive/release-notes/release-notes-v1.17.md) | v1.17.0 删除 legacy gateway 与重复命令路径 |
| [docs/release-notes-v1.18.md](./docs/release-notes-v1.18.md) | v1.18.0 工具快照与技能兼容边界 |
| [docs/release-notes-v1.19.md](./docs/release-notes-v1.19.md) | v1.19.0 配置、运维与文档收口 |
| [docs/release-notes-v1.20.md](./docs/release-notes-v1.20.md) | v1.20.0 配置热更新并发安全与真实 Apply |
| [docs/release-notes-v1.21.md](./docs/release-notes-v1.21.md) | v1.21.0 文档与旧 gate 归档 |
| [docs/release-notes-v1.22.md](./docs/release-notes-v1.22.md) | v1.22.0 诊断、指标与 gate 收口 |
| [docs/release-notes-v1.23.md](./docs/release-notes-v1.23.md) | v1.23.0 snapshot/config 版本进入审计 |
| [docs/release-notes-v1.25.md](./docs/release-notes-v1.25.md) | v1.25.0 兼容逻辑边界收口 |
| [docs/release-notes-v1.26.md](./docs/release-notes-v1.26.md) | v1.26.0 隐藏 session segment/binding |
| [docs/v1.12.0-release-checklist.md](./docs/archive/reports/v1.12.0-release-checklist.md) | v1.12.0 门禁与发布步骤（待发布） |
| [docs/update.md](./docs/update.md) | 升级、自动更新与回滚 |
| [docs/release-notes-v1.11.2.md](./docs/archive/release-notes/release-notes-v1.11.2.md) | v1.11.2 一键自更新说明 |
| [docs/release-notes-v1.11.3.md](./docs/archive/release-notes/release-notes-v1.11.3.md) | v1.11.3 Dashboard 导航说明 |
| [docs/v1.8-release-checklist.md](./docs/archive/reports/v1.8-release-checklist.md) | v1.8.0 本机门禁、迁移与发布结果 |
| [docs/v1.7-release-checklist.md](./docs/archive/reports/v1.7-release-checklist.md) | v1.7.0 本机门禁、发布材料与发布结果 |
| [docs/v1.6-release-checklist.md](./docs/archive/reports/v1.6-release-checklist.md) | v1.6.0 本机门禁、发布材料与发布结果 |
| [docs/v1.4-release-checklist.md](./docs/archive/reports/v1.4-release-checklist.md) | v1.4.0 本机门禁、发布材料与发布日步骤 |
| [docs/v1.3-release-checklist.md](./docs/archive/reports/v1.3-release-checklist.md) | v1.3.0 本机门禁、发布材料与发布日步骤 |
| [docs/m6-gate-report.md](./docs/archive/reports/m6-gate-report.md) | M6 集成 demo、零迁移与门禁结果 |
| [SECURITY.md](./SECURITY.md) | 漏洞报告与安全策略 |
| [CHANGELOG.md](./CHANGELOG.md) | 版本变更记录 |

### 开发

| 文档 | 内容 |
|---|---|
| [docs/development.md](./docs/development.md) | 环境、包结构、依赖规则、加工具/provider、迁移 |
| [docs/testing.md](./docs/testing.md) | 测试矩阵、demo、soak、发布前门禁 |
| [design.md](./design.md) | 架构、数据模型、安全模型、取舍（唯一事实来源） |
| [PLAN.md](./PLAN.md) | 任务状态与验收标准 |
| [docs/README.md](./docs/README.md) | 按读者/主题整理的文档索引 |

## 安全默认值

- `approvals.mode: manual`；硬黑名单永远不可绕过；无头默认 `deny`。
- gateway 默认拒绝未知用户；未知群组静默丢弃；配对码不写日志。
- 文件工具限制在 workspace，拒绝符号链接逃逸和受保护路径。
- 密钥只从 `.env`/进程环境读取，日志/错误/审计脱敏。
- Docker：只读根、`cap-drop=ALL`、`no-new-privileges`、默认无网络。
- 备份默认排除 `.env`；恢复要求 `--yes` 并保留 `pre-restore-*`。
- SQLite/记忆是明文；需要更强保护时使用全盘加密或独立机器。

完整威胁模型见 [docs/security.md](./docs/security.md)。

## 项目结构

```text
cmd/shelton/              # main
internal/app/             # 唯一 composition root
internal/agent/           # Runner、turn、工具循环
internal/prompt/          # 系统 prompt/快照
internal/ctxmgr/          # 压缩
internal/provider/        # provider、router、fallback、pool
internal/tool/            # 工具/registry/schema
internal/env/             # local/docker/ssh
internal/memory/          # MEMORY.md/USER.md
internal/skill/           # SKILL.md、hub
internal/session/         # Actor、binding
internal/store/sqlite/    # SQLite、迁移、FTS
internal/gateway/         # Telegram/Webhook/pairing
internal/localapi/        # HTTP + SSE
internal/cron/            # 调度
internal/subagent/        # worker pool
internal/mcp/             # stdio MCP
internal/approval/        # 审批/硬黑名单
internal/security/        # 路径/扫描/脱敏
internal/observability/   # 日志/审计/usage/doctor
web/                      # Dashboard 静态资源
deploy/                   # systemd/launchd/compose
skills/                   # 官方技能
```

依赖方向：`app → agent/gateway/cron/subagent → provider/tool/store/memory/skill →
model/config/security/observability`。架构变更先改 [design.md](./design.md)。

## 开发与测试

```bash
make fmt-check
make vet
make test
make test-race
make build
make check        # 全部质量门禁

make mvp-demo     # M2 demo
make m3-gate      # M3 集成门禁
make m4-gate      # M4 性能与故障演练（约 90 秒）
make m6-gate      # M6/v1.2 集成门禁（ACP/Web/游标/LRU/零迁移 + v1.1 互开）
make m7-gate      # M7/v1.3 集成门禁（预算/指标/会话删除 + v1.2.2 互开）
make m8-gate      # M8/v1.4 集成门禁（在线检索/命令面/在线删除/SSE/标题 + v1.3 互开）
make release      # 五平台归档 + SHA256SUMS
make release-smoke
make deploy-smoke # 干净安装、systemd 重启、备份/恢复
make upgrade-smoke # 升级并验证配置/.env/记忆保留
make soak         # 默认 10 分钟
```

测试使用临时 `SHELTON_HOME`、fake provider 和 `httptest`，不访问真实模型/
Telegram/SSH/用户目录。更多见 [docs/testing.md](./docs/testing.md) 与
[docs/development.md](./docs/development.md)。

## 已知限制

- 单用户/单 profile；同一 profile 同时只能有一个运行时。
- ACP 仅支持文本 prompt；每个 session 固定一个 workspace（创建后不能切换，
  目录须在白名单内），cron/subagent/standalone chat 仍用默认 workspace；
  `session/load` 历史重放有界（最近 100 条、每条 ≤4 KiB），无 ACP MCP 与
  client 文件/终端能力；Web chat 仅纯文本、单 session key。
- Web 工具默认关闭；启用后只做静态文本抓取/搜索，不执行 JS、不登录、不带
  Cookie、不下载文件，搜索 provider 仅 SearXNG/Brave。MCP 支持 stdio 与
  Streamable HTTP，但不支持旧 HTTP+SSE、OAuth、resources/prompts 或热刷新。
  没有向量数据库；`/local/metrics` 是聚合快照，无 histogram、无按
  session/model 维度，计数器重启后清零。
- Telegram/Webhook 之外的平台、语音发送、消息编辑、轮次间后台压缩未实现。
- 预算按模型调用边界硬停止；正在生成的单次回答会完成，未配置 `model.pricing`
  的模型成本无法累计（token 上限仍生效）。
- Checkpoint 默认关闭，只覆盖前台文件/terminal 改动；依赖系统 `git`，SSH 后端
  不可用。
- 运行时会话 actor 使用 LRU 软上限（默认 128 个 / 45 分钟空闲），只淘汰无
  订阅、无排队、无待审批且无未完成子 Agent 的会话；全部受保护时会保留超额，
  内存仍可能短时高于上限。
- 发布/部署的 macOS、Windows、真实 Docker、干净 VM、72h soak 与真实 Telegram
  验收仍列为发布前门禁。

完整列表见 [docs/limitations.md](./docs/limitations.md)。故障排查见
[docs/troubleshooting.md](./docs/troubleshooting.md)。

## 许可证

v1.0.0 经维护者确认**不添加** LICENSE 文件；默认保留所有权利。第三方依赖
仍按各自许可证授权，详见 `go.mod`/`go.sum` 与依赖仓库。
