# FAQ

## 基本

### Shelton 是什么？

一个本地优先、自托管、单二进制的 personal agent。它把对话、工具执行、长期记忆、
技能、定时任务、子 Agent、Telegram/Webhook 接入和本地 HTTP API 放在一个 Go
进程里；数据保存在本地 SQLite 和 Markdown 文件。

### 和 Claude Code / Hermes 有什么区别？

- 与 Claude Code 相比：Shelton 是常驻服务，可从 Telegram/Webhook 触发，有
  cron、子 Agent、记忆/技能 Curator 和 Dashboard；不是 IDE 插件。
- 与 Hermes 相比：Shelton 是独立 Go 实现，强调模块化单体、单二进制、本地
  SQLite、显式审批与可审计；不追求兼容 Hermes 的全部平台和插件生态。
- 它复用相似的概念：`AGENTS.md`/`CLAUDE.md` 类上下文文件、`SKILL.md` 技能、
  `MEMORY.md` 长期记忆。

### 需要联网吗？

二进制本身不需要联网启动。对话需要可达的模型端点；如果使用本地
OpenAI-compatible 服务（Ollama、LM Studio、vLLM 等），可以完全离线。Web
工具默认关闭；显式启用 `web.enabled` 后才需要公网/SearXNG/Brave。Telegram/
Webhook、MCP HTTP 和 Skills Hub 需要网络。

### 支持哪些模型？

任何提供 OpenAI Chat Completions、OpenAI Responses 或 Anthropic Messages 接口
的服务。内置适配器：

- `openai_chat`
- `openai_responses`
- `anthropic_messages`

模型用 `<provider>/<model>` 指定；裸模型名走默认 provider。

### 能不能多用户/多租户？

不能。设计是单用户、单 profile、单运行时。不同用户应使用不同操作系统账户或
不同机器；不要把它暴露成共享服务。

### Windows 能用吗？

可以构建和运行；`serve` 使用回环 TCP 而不是 Unix socket。原生 Windows 服务
包装未提供，建议用计划任务或 WSL。Docker 后端在 Windows 宿主被拒绝。详见
[windows.md](./windows.md)。

## 使用

### 第一次对话怎么开始？

见 [getting-started.md](./getting-started.md)：安装 → 配 provider → `shelton
chat`。最短路径是 release 安装 + `.env` 中设置 `OPENAI_API_KEY`。

### 为什么每次都要审批？能不能关掉？

默认 `approvals.mode: manual`。可以设为 `off` 跳过提示，但硬黑名单仍然生效。
审批用于防误操作，不是沙箱；生产环境不建议关闭。无头 cron/subagent 使用
`approvals.cron_mode`，默认拒绝危险命令。

### Agent 能访问整个磁盘吗？

文件工具被限制在 workspace 内，并拒绝受保护路径。`terminal` 是真实 shell，
技术上可以访问进程有权限的路径；它受审批、硬黑名单和可选 Docker/SSH 后端约束。
要强隔离请使用 Docker 后端或独立账户/机器。

### 为什么修改了记忆/技能，当前会话没变化？

记忆和技能索引在会话开始时冻结，保证 system prompt 字节稳定和缓存命中。新会话
或 `/skills reload`（空闲时）后生效；`memory` 工具写入立即落盘，但当前 prompt
不变。

### 为什么技能正文不放进 system prompt？

技能正文作为工具结果或 user 消息注入，避免改变 system prompt 的缓存前缀。L0
索引才在 system prompt 中。

### 会话太长会怎样？

Runner 在每次模型调用前估算 token；超过阈值会压缩为结构化摘要，并创建新的
内部 session segment。旧消息保留在 SQLite/FTS 中，不删除。公开 session id
保持不变；`--resume` 会自动跟随内部 active 子段。

### 能恢复删除的会话吗？

`shelton session delete` 在单个事务内级联删除所选 conversation 的消息/FTS、
usage、绑定与相关子 Agent 记录，**不可恢复**；先用 `--dry-run` 查看计数，
删除前建议运行 `shelton backup`。离线模式需要先停止 `serve`；v1.4 起可加
`--online` 在 serve 运行时删除，但要求该会话 idle、无排队消息/在线订阅者/
pending 审批/未完成子 Agent，删除期间同 key 的新请求返回 409。压缩不删除
历史，只是创建新的 session segment。若数据库损坏，用
`shelton backup`/`restore` 的归档恢复；恢复前会移走现有数据。

### 能让 Agent 自动提交 git 吗？

Shelton 自身不会自动 commit/push。模型可能通过 `terminal` 执行 `git commit`，
这属于危险命令，会走审批；不要在没有审查的情况下把它加入 allowlist。

### 支持语音/图片吗？

支持图片（PNG/JPEG/GIF）、UTF-8 文本和可选中文本层 PDF 附件，覆盖 CLI/Web/
Telegram/ACP；附件先落本机 profile 附件库再按不可信内容进入请求，支持视觉的
模型会收到图片内容块，其他模型按能力降级。不支持 OCR、音频/视频、SVG/HTML、
远程 URL 附件或图片生成/编辑。Telegram 入站媒体与 Webhook 文本限制详见
[attachments.md](./attachments.md) 与对应 gateway 文档。

### 有 Web UI 吗？

有 Dashboard（会话、记忆、技能、cron、配置、日志、用量、健康）和 Chat 面板，
数据 API 需要本地 bearer token。Dashboard 支持 cron pause/resume/run 以及会话
Resume/Fork/Archive/Unarchive 确认操作；Chat 通过 Local API 对话。它不是多用户
控制台。

### 支持 MCP 吗？

支持 stdio 与 Streamable HTTP MCP server 的 tools 能力；v1.18+ 支持 MCP 工具
快照，v1.20+ 支持 `/local/mcp/reload` 不重启刷新工具列表。不支持旧 HTTP+SSE、
resources/prompts、采样或 OAuth；MCP server 是任意可执行程序，只运行可信 server。

### 支持 ACP 吗？

支持。`shelton acp` 提供 ACP v1 stdio 编辑器桥，自 v1.2.2 起支持
`session/load` 与 per-session workspace，并提供 resume/fork/archive/unarchive、
model 和 MCP reload 扩展。详见 [acp.md](./acp.md)。

## 数据与成本

### 数据存在哪？

默认 `~/.shelton`：

- `state.db`：会话、消息、usage、审批、工具审计；
- `memories/MEMORY.md`、`memories/USER.md`；
- `skills/`、`skill-bundles/`；
- `config.yaml`、`.env`；
- `logs/`、`run/`、`artifacts/`、`checkpoints/`、`backups/`。

命名 profile 在 `<home>/profiles/<name>/`。

### 数据库加密吗？

不加密。消息、prompt 快照、usage 都是明文 SQLite。依赖磁盘/文件权限和操作系统
账户隔离；需要更强保护时使用全盘加密或独立机器。

### 成本怎么算？

在 `model.pricing` 配置每百万 token 价格；`shelton usage` 聚合 token 和估算
成本。缓存读/写按配置扣减。没有配置 pricing 时成本为 0/未知。

### 有预算硬停止吗？

有。`agent.max_tokens_per_turn` 限制单个 turn 的累计 token，`0` 关闭该上限；
`agent.max_cost_per_session_usd` 限制单个 conversation 的累计估算成本（`0`
关闭）。达到上限后不再发起模型调用或执行工具，落盘确定性预算摘要并以
`budget_exceeded` 结束；最终回答即使越限也会完成。80% 时审计日志记录一次
`budget.warning`。成本依赖 `model.pricing`，未定价模型只能靠 token 上限；
`doctor` 会提示缺少定价的模型。provider 侧配额与监控仍建议保留。

### 备份包含密钥吗？

默认不包含 `.env`。归档仍包含对话、记忆和配置，离机保存前应加密。恢复不会
恢复 `.env`，需要单独保存。

## 运维

### 怎么升级？

下载新版本二进制替换旧文件，停止 `serve` → 替换 → 启动。数据库迁移在启动时
自动执行；升级前先 `shelton backup`。发布归档和校验和见
[release.md](./release.md)。

### 怎么卸载？

先备份，再停止 `serve`，删除二进制和 `~/.shelton`。这会永久删除会话、记忆和
技能；确认不再需要后执行。Shelton 不写系统级配置（systemd/launchd 示例需自行
移除）。

### 为什么只能一个 `serve`？

同一 profile 的 SQLite、记忆、技能和 gateway 状态需要单写者。第二个进程会得到
profile 锁冲突；用 `shelton attach` 连接已有运行时。不同 profile 可以并行。

### 日志在哪里？会轮转吗？

`<home>/logs/shelton.log`，审计在 `<home>/logs/audit-YYYY-MM-DD.jsonl`。审计
历史文件按 `logging.audit_retention_days`（默认 30 天）自动清理，当天文件不会
删除；窗口内不按大小轮转，需要时可用 logrotate 或外部收集。日志和审计都是 0600。

### 为什么 `cron`/`backup` 要停 serve？

它们直接打开 profile 数据库并持有 profile 锁，避免与常驻运行时并发写。`usage`、
`session list/show/search` 只读，可以在 serve 运行时使用。运行时内用 `cronjob`
工具或 `attach` 管理 cron。

### 怎么报告安全问题？

见 [security.md](./security.md)。不要在公开 issue 中粘贴密钥、token 或完整
利用代码。

## 设计取舍

### 为什么用 Go 和单二进制？

部署简单、交叉编译容易、无 cgo、启动快；SQLite 纯 Go 驱动避免 CGO。代价是
生态不如 Python/TypeScript 丰富。

### 为什么用 SQLite 而不是 Postgres？

单用户、本地优先，SQLite 足够，且 WAL/FTS5 支持并发读和全文检索。代价是不适合
多实例/多租户。

### 为什么 system prompt 要求字节稳定？

为了 provider 的 prompt 缓存。时间戳、随机数、session id、实时 token 数都不应
进入 system prompt；变化内容放在消息或工具结果中。

### 为什么审批分类不是沙箱？

静态命令匹配无法覆盖脚本、编码和动态拼接。Shelton 把审批定位为防误操作和审计，
真正隔离依赖 OS 权限、容器或远程主机。

### 为什么没有向量数据库/RAG？

设计明确不使用向量数据库。检索依赖 SQLite FTS5/trigram 和显式工具；上下文由
会话、记忆、技能和项目文件提供。
