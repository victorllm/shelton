# Shelton

Shelton 是一个用 Go 实现的**本地优先、自托管、单二进制 personal agent**。它把
对话、工具执行、长期记忆、技能、定时任务、子 Agent、Telegram/Webhook 接入和
本地 HTTP API 放在一个进程里；数据保存在本地 SQLite 和 Markdown 文件。

- 一个二进制 `shelton`，无 cgo、无外部数据库、无消息队列。
- 每个 profile 一个常驻运行时；CLI 通过 Unix socket/回环 TCP 附着。
- 模型可接 OpenAI Chat Completions、OpenAI Responses 或 Anthropic Messages；
  本地 OpenAI-compatible 服务也可用。
- 默认安全：审批、硬黑名单、路径守卫、gateway 默认拒绝、密钥只进 `.env`。

当前状态：**v1.39.0 已发布**（2026-12-17；schema v16）。本版本扩展 kernel Runtime ports，迁移 session cache/reaper registry、approval/session/turn event sink、session lifecycle Exists/PublicSessionID，并加入 kernel Runtime import 门禁；session actor/submit/lifecycle 与 contract services 主实现仍在 app，已记录为下一批迁移项。

完整版本历史与升级说明见 [CHANGELOG.md](./CHANGELOG.md)、
[docs/release-notes-v1.39.0.md](./docs/release-notes-v1.39.0.md) 与
[docs/archive/README.md](./docs/archive/README.md)。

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

完整分类索引见 [docs/README.md](./docs/README.md)；历史发布说明、计划与报告见
[docs/archive/README.md](./docs/archive/README.md)。

### 快速开始与使用

| 文档 | 内容 |
|---|---|
| [docs/getting-started.md](./docs/getting-started.md) | 安装、配置 provider、首次对话、serve/attach |
| [docs/configuration.md](./docs/configuration.md) | `config.yaml` / `.env` / profile 完整配置 |
| [docs/providers.md](./docs/providers.md) | Provider 适配器、fallback、key pool |
| [docs/models.md](./docs/models.md) | 模型目录、元数据、超时重试、上下文估算 |
| [docs/deploy.md](./docs/deploy.md) | systemd/launchd/Compose、升级、备份恢复 |
| [docs/update.md](./docs/update.md) | 检查更新、回滚与 Paseo 重载 |
| [docs/troubleshooting.md](./docs/troubleshooting.md) | 锁、数据库、provider、gateway、权限 |
| [docs/faq.md](./docs/faq.md) | 常见问题与设计取舍 |
| [docs/migration.md](./docs/migration.md) | 从 Hermes / Claude Code 迁移 |
| [docs/limitations.md](./docs/limitations.md) | 当前版本限制与发布门禁 |

### 接口、架构与子系统

| 文档 | 内容 |
|---|---|
| [docs/architecture-contracts.md](./docs/architecture-contracts.md) | 架构边界、public/admin/internal 字段可见性 |
| [docs/m2-serve-attach.md](./docs/m2-serve-attach.md) | 常驻运行时、Local API、attach、崩溃恢复 |
| [docs/session-lifecycle.md](./docs/session-lifecycle.md) | 稳定会话 ID、list/show/delete、resume/fork/archive |
| [docs/acp.md](./docs/acp.md) | ACP v1 编辑器桥与生命周期扩展 |
| [docs/web-chat.md](./docs/web-chat.md) | Web chat 面板与控制面 |
| [docs/m3-dashboard.md](./docs/m3-dashboard.md) | Dashboard 页面、API、认证与操作边界 |
| [docs/m2-observability.md](./docs/m2-observability.md) | usage、审计、healthz、metrics、doctor |
| [docs/m2-session-search.md](./docs/m2-session-search.md) | 会话检索与游标 |
| [docs/gateways.md](./docs/gateways.md) | Telegram/Webhook 控制面、配对与投递 |
| [docs/tools.md](./docs/tools.md) | 工具、审批、执行后端、artifacts |
| [docs/attachments.md](./docs/attachments.md) | 图片/文本/PDF 附件 |
| [docs/m2-mcp.md](./docs/m2-mcp.md) | MCP stdio / Streamable HTTP、隔离与审批 |
| [docs/security.md](./docs/security.md) | 威胁模型、审批、路径、密钥与备份 |

### 开发、发布与归档

| 文档 | 内容 |
|---|---|
| [docs/development.md](./docs/development.md) | 开发环境、依赖规则、扩展点 |
| [docs/testing.md](./docs/testing.md) | 测试矩阵、demo、soak 与门禁 |
| [docs/release.md](./docs/release.md) | 发布构建、归档、签名、Docker 与 CI |
| [docs/deprecations.md](./docs/deprecations.md) | 兼容/弃用路径与可见性范围 |
| [docs/doc-governance.md](./docs/doc-governance.md) | 文档治理基线、事实来源与检查规则 |
| [CHANGELOG.md](./CHANGELOG.md) | 版本变更时间线 |
| [PLAN.md](./PLAN.md) | 当前任务与基线 |
| [docs/release-notes-v1.39.0.md](./docs/release-notes-v1.39.0.md) | 最新版本发布说明 |
| [docs/README.md](./docs/README.md) | 完整文档索引 |
| [docs/archive/README.md](./docs/archive/README.md) | 历史版本、计划、报告与设计归档 |
| [SECURITY.md](./SECURITY.md) | 漏洞报告与安全策略 |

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
