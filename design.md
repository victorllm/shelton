# Shelton：仿 Hermes 架构的单体 Personal Agent 设计方案

- 版本：v0.1（设计稿）
- 日期：2026-11-25
- 状态：原始设计稿（历史参考）；当前实现事实以 [ARCH.md](./ARCH.md) 与 [docs/architecture-contracts.md](./docs/architecture-contracts.md) 为准
- 项目代号：**Shelton**（沿用工作目录名，可随时改名；下文统一使用 `shelton`）
- 参考对象：Nous Research 的 **Hermes Agent**（MIT，Python 实现）
- 目标读者：负责实现该 Agent 的工程师
- 执行计划：[PLAN.md](./PLAN.md)
- Claude Code 工作指南：[CLAUDE.md](./CLAUDE.md)

---

## 0. 摘要

Shelton 是一个**本地优先、自托管、单二进制**的 personal agent。它借鉴 Hermes Agent 的核心架构与功能特征，但用 Go 重新设计为一个**模块化单体（modular monolith）**：

- **一个可执行文件**：`shelton` 同时提供交互式 CLI/TUI、常驻 gateway、cron 调度、HTTP API。
- **一个运行时进程 / 一个 profile**：所有 session actor、工具执行、消息网关、调度器、SQLite 写入都在同一进程内完成；CLI 通过本地 Unix Socket 附着到常驻运行时。
- **一个本地状态中心**：SQLite（WAL + FTS5）保存会话与运行状态；Markdown 文件保存人类可读的 `SOUL.md`、`MEMORY.md`、`USER.md`、`SKILL.md`。
- **模型无关**：通过 Provider Adapter 支持 OpenAI-compatible、OpenAI Responses、Anthropic Messages 等 API；支持 fallback、credential pool、辅助模型。
- **可自我进化**：有界持久记忆、Agent 自建 Skills、跨会话检索、上下文压缩与 prompt cache 优化。
- **可安全地授予 shell**：审批引擎 + 硬性黑名单 + 可选容器沙箱 + 路径/SSRF/密钥/注入防护。
- **可扩展但不引入动态运行时**：通过 MCP、外部 hook 进程和编译期注册扩展，不使用脆弱的 Go `plugin` 机制。

MVP 的核心闭环是：

> 用户在 CLI 或 Telegram 发消息 → Agent 循环调用模型与工具 → 会话持久化 → 记忆/技能沉淀 → cron 与子 Agent 自动执行 → 下一次会话更懂用户。

---

## 1. 背景与目标

### 1.1 Hermes Agent 的架构要点（公开资料提炼）

Hermes Agent 是 Nous Research 于 2026 年开源的 personal agent。其公开文档体现出的关键设计包括：

1. **统一 Agent 循环**：一个 `AIAgent` 同时服务 CLI、gateway、ACP、批处理与 API；负责 prompt 组装、provider 解析、工具分发、重试、回退、压缩和持久化。
2. **Prompt 稳定性优先**：系统 prompt 在一次会话中途不变化；记忆以“冻结快照”注入；上下文文件、技能索引、工具 schema 保持稳定以命中前缀缓存。
3. **三种 API 模式**：OpenAI Chat Completions、OpenAI Responses、Anthropic Messages，内部统一为 OpenAI 风格消息格式。
4. **工具注册表 + Toolset**：工具在导入时自注册；按 toolset 和平台预设过滤；支持 MCP 动态工具；终端支持 local/Docker/SSH/云沙箱等多种后端。
5. **会话持久化**：SQLite + WAL + FTS5（含 CJK trigram）；会话有压缩血缘（parent/child session）；消息、用量、计费、推理内容都持久化。
6. **分层记忆**：短时上下文、`MEMORY.md`/`USER.md` 持久记忆、SQLite 情景检索、Markdown 技能程序性记忆、可选外部记忆 provider。
7. **自我改进循环**：复杂任务后自动创建/修补 Skills；记忆由 Agent 自己维护；有背景 Curator 做技能清理与审查。
8. **消息 Gateway**：单进程接入 20+ 平台；统一 `MessageEvent`、session key、授权/配对、运行中 Agent 守卫、跨平台会话镜像。
9. **Cron 与子 Agent**：自然语言 cron 任务；后台子 Agent 隔离上下文并行执行；结果可持久化后重新投递。
10. **安全分层**：用户授权、危险命令审批、容器隔离、MCP 环境隔离、上下文文件注入扫描、跨会话隔离、输入清理。

> 本方案不复制 Hermes 的 Python 代码，而是提炼其架构约束，结合 Go 的并发模型、单二进制部署和静态类型优势重新设计。

### 1.2 设计目标

| 目标 | 可验证标准 |
|---|---|
| 单二进制部署 | `CGO_ENABLED=0` 可构建并运行；Linux/macOS/Windows 交叉编译；无 Python/Node 运行时依赖 |
| 本地优先 | 默认只依赖本地 SQLite 与文件系统；除模型 API 与消息平台外无外部服务 |
| 低资源常驻 | 空闲常驻内存目标 < 80 MB；单会话历史有界；可在 1 GB VPS 上运行 |
| 完整 Agent 闭环 | 模型调用、工具调用、流式输出、中断、审批、压缩、会话恢复均可工作 |
| 持久成长 | 记忆、技能、会话检索跨重启有效；新会话能看到已沉淀内容 |
| 多入口一致 | CLI、Telegram、HTTP、cron、子 Agent 共用同一个 Agent 核心与会话存储 |
| 安全可控 | 默认拒绝未授权 gateway 用户；危险命令审批；硬黑名单不可绕过；敏感信息不落日志 |
| 可观测可恢复 | 每次工具调用可审计；崩溃后会话可恢复；有 `doctor`、日志、用量统计 |
| 可扩展 | 新 provider / tool / platform 以独立 Go 包加入；第三方工具通过 MCP；无需改核心循环 |

### 1.3 非目标（v1 明确不做）

- 不做多租户 SaaS、团队权限系统、云端控制面。
- 不追求 Hermes 的 20+ 消息平台全覆盖；v1 只做 Telegram + 通用 HTTP/Webhook，其他平台按适配器接口逐步加入。
- 不做 Hermes 的 Modal/Daytona/Vercel/Singularity 等云沙箱；v1 做 local + Docker，SSH 次之。
- 不做 Python 插件运行时、Electron 桌面端、语音唤醒、RL/Atropos 训练、Skills 市场服务端。
- 不引入 Redis/Kafka/Postgres 等外部基础设施；单进程内事件总线 + SQLite 足够。
- 不做多 Agent 自治编排框架；只保留“父 Agent 委派子 Agent”的受控能力。
- 不默认使用向量数据库；先用 FTS5 + trigram，后续可插拔 embedding 检索。

### 1.4 与 Hermes 的关系和有意差异

| 维度 | Hermes Agent | Shelton | 理由 |
|---|---|---|---|
| 语言/运行时 | Python | Go | 单二进制、低内存、原生并发、易部署 |
| 进程模型 | CLI/gateway/ACP 多入口进程共享 SQLite | **每个 profile 一个运行时进程**，CLI 通过本地 IPC 附着 | 避免多进程写竞争，保持“单体”一致性 |
| 插件 | Python 插件 + pip entry point | **MCP + 外部 hook 进程 + 编译期包注册** | Go 动态插件不可靠，且安全边界更清晰 |
| 平台覆盖 | 20+ | v1：Telegram + HTTP/Webhook；接口预留 | 控制 MVP 范围 |
| 工具数量 | 70+ | v1 约 20 个核心工具 + MCP | 质量优先，避免工具膨胀 |
| 终端后端 | 7 种 | local（P0）、docker/ssh（P1） | 先覆盖个人电脑与常见 VPS |
| 桌面端 | Electron Desktop | TUI + 本地 Web Dashboard（P1） | 单二进制与低维护成本 |
| 记忆/技能 | Markdown + SQLite FTS5 | 同构设计，文件格式简化 | 保留人类可编辑与渐进披露 |
| 动态配置 | config.yaml + profile | config.yaml + `.env` + profile 目录 | 同构，增加单实例锁与严格校验 |

---

## 2. 总体架构

### 2.1 设计原则

1. **模块化单体，不是微服务**：所有模块编译进一个二进制，通过 Go interface 和进程内事件总线通信；不为“将来可能拆分”提前引入网络调用。
2. **单一事实来源**：会话/任务/审计在 SQLite；人格/记忆/技能在 Markdown；大输出在 artifacts 目录；配置在 YAML。
3. **平台无关的 Agent 核心**：CLI、gateway、cron、subagent、HTTP 只是不同的“入口适配器”，共用 `AgentRunner`。
4. **Prompt 稳定优先**：任何不必要的变化都不能进入系统 prompt 前缀；记忆、技能索引采用冻结快照。
5. **可中断、可恢复**：所有长操作接受 `context.Context`；会话消息持续落盘；崩溃后可从最后一条完整消息恢复。
6. **默认安全**：gateway 默认拒绝未知用户；危险操作默认审批；硬黑名单永远生效；沙箱是审批之外的真正边界。
7. **显式注册优于隐式魔法**：工具、provider、平台在 composition root 显式注册，避免 Go `init()` 副作用导致测试困难。
8. **有界资源**：会话数、工具并发、子 Agent 并发、cron 并发、输出大小、附件大小、token 预算都有上限。
9. **可观测性内建**：日志、审计、用量、事件流不是后加功能，而是核心接口的一部分。
10. **先做深，再做广**：先把一个可靠的 Agent 循环和一个平台做扎实，再扩平台和工具。

### 2.2 部署形态与进程模型

#### 形态一：常驻运行时（推荐）

```text
┌──────────────────────────────────────────────────────────────┐
│  shelton serve（唯一常驻进程，持有 profile 锁）              │
│                                                              │
│  Local API (Unix Socket)   Gateway Adapters   Cron Scheduler │
│            │                    │                  │         │
│            └────────────┬───────┴──────────────────┘         │
│                         ▼                                    │
│                 Runtime / SessionManager                     │
│                 ├─ SessionActor A                            │
│                 ├─ SessionActor B                            │
│                 └─ SubagentManager                           │
│                         │                                    │
│        ProviderRouter   ToolRegistry   Memory/Skills         │
│                         │                                    │
│                      SQLite + 文件系统                        │
└──────────────────────────────────────────────────────────────┘
          ▲ Unix Socket / SSE
          │
   shelton attach（TUI 客户端）
```

- `shelton serve` 启动所有常驻组件：gateway、cron、本地 API、session 管理。
- `shelton`（默认 TUI）或 `shelton attach` 是**瘦客户端**，通过 Unix Socket 连接运行时；不直接打开 SQLite 写连接。
- 同一 profile 用 `flock` 保证只有一个运行时；第二个 `serve` 或 standalone 会明确报错。

#### 形态二：独立前台会话

```text
shelton chat --standalone
```

- 不启动 gateway/cron，只在当前进程内创建最小 Runtime + 一个 CLI 前端。
- 仍持有 profile 锁，退出即释放；适合临时使用、调试、CI。
- 与常驻运行时互斥，避免两个进程写同一个 `state.db`。

#### 为什么这样设计

- **单体一致性**：一个 profile 只有一个 writer、一个 session 真相源，不需要处理多进程 SQLite 竞争和跨进程 Agent 状态同步。
- **CLI 仍然轻量**：TUI 通过本地 HTTP/SSE 附着，不需要把终端 UI 塞进 daemon。
- **可部署性**：systemd/launchd 只管理一个 `shelton serve`；开发机默认 `serve` + `attach` 或 `--standalone`。

#### 本地 IPC

- 传输：Unix Domain Socket（Windows 使用命名管道或 `127.0.0.1` + token）。
- 协议：HTTP/1.1 + JSON + SSE。
  - 命令：`POST /local/sessions/{key}/messages`、`POST /local/approvals/{id}`、`GET /local/events?session=...`。
  - 优点：可用 `curl` 调试；TUI、Web Dashboard、外部脚本复用同一 API；不需要 protobuf/gRPC 依赖。
- 认证：socket 文件权限 `0600`；TCP 模式必须携带随机 token。

### 2.3 逻辑架构图

```text
┌──────────────────────────────────────────────────────────────────────┐
│ Frontends / Entrypoints                                             │
│  TUI/CLI        Local HTTP API      Gateway Adapters     Cron       │
│  (attach)       (Unix Socket)       (Telegram/Webhook)   Scheduler  │
└────────┬───────────────┬────────────────────┬──────────────┬────────┘
         │               │                    │              │
         ▼               ▼                    ▼              ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Runtime / SessionManager                                            │
│  - session key → SessionActor（LRU，空闲驱逐）                      │
│  - 命令分发、运行中守卫、排队/中断、审批路由                        │
└───────────────┬──────────────────────────────────────────────────────┘
                ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Agent Core                                                          │
│  AgentRunner: Turn lifecycle / iteration budget / retry / fallback  │
│  PromptBuilder / ContextEngine / Compressor / Memory / Skills        │
└───────┬───────────────────────┬───────────────────────┬──────────────┘
        │                       │                       │
        ▼                       ▼                       ▼
┌───────────────┐      ┌─────────────────┐      ┌──────────────────────┐
│ ProviderRouter│      │ ToolRegistry    │      │ Persistence          │
│ OpenAI Chat   │      │ builtins        │      │ SQLite (WAL+FTS5)    │
│ Responses     │      │ MCP tools       │      │ Markdown memory      │
│ Anthropic     │      │ env backends    │      │ skills files         │
│ fallback/pool │      │ approval broker │      │ artifacts            │
└───────────────┘      └─────────────────┘      └──────────────────────┘
```

### 2.4 模块清单

| 模块 | 包路径（建议） | 职责 |
|---|---|---|
| 入口与装配 | `cmd/shelton`, `internal/app` | 解析命令行、加载配置、组装 Runtime、处理信号与优雅退出 |
| 配置 | `internal/config` | YAML、环境变量、`.env`、校验、profile 解析、默认值 |
| 领域模型 | `internal/model` | Message、ContentPart、ToolCall、Usage、Session、Event 等纯类型 |
| Agent 核心 | `internal/agent` | 单轮循环、预算、重试/回退、事件回调、turn 状态机 |
| Prompt | `internal/prompt` | 系统 prompt 分层组装、快照、缓存边界、上下文文件发现 |
| 上下文 | `internal/ctxmgr` | token 估算、压缩触发、摘要、微压缩、会话分段（避免与标准库 `context` 同名） |
| Provider | `internal/provider` | provider 注册、模型目录、路由、credential pool、三个 API adapter |
| 工具 | `internal/tool` | Tool interface、registry、toolset、schema、调度、结果截断 |
| 内置工具 | `internal/tool/builtin/...` | terminal/process/file/web/memory/session/skills/delegate/cron 等 |
| 执行环境 | `internal/env` | local/docker/ssh 后端、后台进程、PTY、文件抽象 |
| 记忆 | `internal/memory` | MEMORY/USER 文件、字符预算、子串匹配、安全扫描、可选外部 provider |
| 技能 | `internal/skill` | SKILL.md 解析、索引、渐进披露、agent 管理、导入扫描 |
| 会话 | `internal/session` | SessionActor、会话键、绑定、LRU、恢复、并发控制 |
| 存储 | `internal/store` | SQLite schema、迁移、repository、FTS5、单写队列、备份 |
| Gateway | `internal/gateway` | 平台适配器接口、消息路由、授权、配对、投递、媒体 |
| 平台适配器 | `internal/gateway/platform/...` | Telegram、Webhook、后续 Slack/Discord/飞书等 |
| 本地 API | `internal/localapi` | Unix Socket HTTP、SSE 事件、TUI/Web 客户端协议 |
| Cron | `internal/cron` | 任务模型、调度器、执行、投递、脚本模式 |
| 子 Agent | `internal/subagent` | 委派任务、worker pool、结果持久化、取消 |
| MCP | `internal/mcp` | stdio/HTTP JSON-RPC 客户端、工具发现、命名空间、策略 |
| 审批 | `internal/approval` | 危险模式、硬黑名单、审批 broker、决策持久化 |
| 安全 | `internal/security` | 注入扫描、路径校验、SSRF 防护、密钥脱敏、权限 |
| 可观测性 | `internal/observability` | slog、审计日志、用量、指标、trace、doctor |
| TUI | `internal/tui` | Bubble Tea 交互界面（或先做纯 REPL） |

**依赖方向**：`cmd/app → 上层模块 → agent/gateway/cron → provider/tool/store/memory/skill → model/config/security/observability`。`internal/model` 不依赖任何业务包；`store` 不依赖 agent；`agent` 通过 interface 访问 store 和 tool。

### 2.5 核心数据流

#### CLI 会话

```text
TUI 输入
  → Local API POST /sessions/{key}/messages
  → SessionManager 获取/创建 SessionActor
  → Actor 落盘 user message
  → AgentRunner.runTurn()
      → PromptBuilder 取会话快照
      → ContextEngine 检查/压缩
      → ProviderRouter 调用模型（流式）
      → 有 tool_calls → ToolRegistry 执行 → 落盘 → 下一轮
      → 最终文本 → 落盘 assistant message
  → EventBus 推送 delta / tool progress / done
  → TUI 渲染
```

#### Gateway 消息

```text
平台事件 → Adapter 规范化为 MessageEvent
  → Authorizer（allowlist/pairing，默认拒绝）
  → 解析 session key，绑定 conversation
  → 若该会话正在运行：命令旁路、队列或中断
  → SessionActor 执行（同上）
  → Delivery 分片/转义/媒体投递
```

#### Cron 运行

```text
Scheduler tick → 查询到期任务 → 抢占（单进程内原子更新）
  → 创建全新的 cron session（无历史）
  → 注入附加 Skills + prompt + workdir
  → AgentRunner 执行（禁用 cron 管理工具，防止递归）
  → 结果写入 cron_runs → 投递到目标
  → 更新 next_run/last_status
```

#### 子 Agent

```text
父 Agent 调用 delegate_task
  → SubagentManager 创建隔离子会话（全新上下文）
  → 子 Agent 继承父工具集，但禁用 clarify/memory/send_message/delegation 等
  → 并行执行（有上限）
  → 只把结构化 summary 作为完成事件写回父会话
```

---

## 3. 技术选型

### 3.1 语言与核心依赖

| 项 | 选择 | 理由 |
|---|---|---|
| 语言 | Go 1.25+ | 原生并发、context 取消、单二进制、跨平台 |
| CLI | `spf13/cobra` + `pflag` | 成熟；子命令与配置绑定方便 |
| TUI | 第一阶段 plain REPL；第二阶段 `charmbracelet/bubbletea` + `lipgloss` | 先保证功能，再做交互美化 |
| 配置 | `gopkg.in/yaml.v3` | 支持注释、严格字段校验 |
| 日志 | 标准库 `log/slog` | 结构化、零额外依赖 |
| SQLite | `modernc.org/sqlite`（纯 Go） | 无 CGO、交叉编译简单；内置 FTS5/JSON1/RTree |
| SQL 构建 | 标准库 `database/sql` + 手写 SQL | 查询可控；避免 ORM 隐式行为 |
| 迁移 | `embed` + 自研版本表 | 轻量；启动时自动迁移与备份 |
| JSON Schema | `github.com/santhosh-tekuri/jsonschema/v6` 或自研子集校验 | 工具参数严格校验 |
| 调度 cron | 自研解析 + 轻量调度循环；或 `robfig/cron/v3` | 需要支持 `every 2h` 等自然语言生成后的格式 |
| Token 估算 | 自研启发式（UTF-8/CJK）+ 可选模型 tokenizer | 避免引入大体积 BPE 数据；以 provider usage 为准 |
| 测试 | 标准库 `testing` + `httptest` + `testscript` | 无外部服务依赖 |
| 构建 | `go build`；可选 `goreleaser` | 单二进制与校验和发布 |

> SQLite 选型说明：`modernc.org/sqlite` 默认编译 FTS5，可在 `CGO_ENABLED=0` 下使用；若后续需要 `sqlite-vec` 等 C 扩展，再评估切换 `ncruces/go-sqlite3`（WASM，无 CGO，FTS5 以扩展方式注册）或 cgo 方案。

### 3.2 关键技术决策

| 决策 | 选择 | 放弃的方案 | 理由 |
|---|---|---|---|
| 单体形态 | 单二进制 + 单运行时/profile + 本地 IPC | 多进程共享 DB | 避免写竞争与状态分裂 |
| 会话并发 | 每会话一个 Actor goroutine | 全局锁保护历史 | 串行化单会话状态，天然避免竞态 |
| 工具并发 | 多工具 `errgroup`，上限 8 | 全串行 | 提升多工具回合速度 |
| 数据存储 | SQLite + WAL + FTS5 | JSONL / Postgres | 单文件、事务、全文检索、易备份 |
| 记忆存储 | Markdown 文件 | 纯 DB | 人类可编辑、可 diff、可备份 |
| 技能存储 | 文件系统 `SKILL.md` | DB BLOB | 兼容 agentskills.io 生态 |
| 扩展 | MCP + hook 子进程 | Go plugin / 内嵌脚本 | 稳定、安全、可跨版本 |
| 事件 | 进程内 typed bus + SSE | 消息队列 | 单进程足够；无需基础设施 |
| 流式 | Provider SSE + 事件回调 | 只做非流式 | 体验与工具预览需要 |
| 缓存 | 稳定 prompt 前缀 + provider cache 标记 | 每轮重建 prompt | 降低 token 成本与延迟 |
| 安全边界 | 审批 + 容器沙箱 | 仅靠审批 | 审批可被绕过/误判，沙箱才是边界 |

---

## 4. 运行时、会话与并发模型

### 4.1 SessionActor

每个活跃会话由一个 `SessionActor` 拥有，避免多个 goroutine 同时修改对话历史。

```text
SessionActor
├─ key / conversationID / sessionID
├─ state: idle | running | awaiting_approval | compressing | closing
├─ history（内存中仅保留活跃分段）
├─ mailbox（有界 channel）
├─ interruptCancel（当前 turn 的 context.CancelFunc）
├─ turnSeq / tokenUsage
└─ dependencies: Runner, Store, EventSink, ApprovalBroker
```

**命令类型**：

| 命令 | 行为 |
|---|---|
| `UserMessage` | 空闲时启动新 turn；运行中按策略中断或排队 |
| `Interrupt` | 取消当前模型调用/工具；不写入部分 assistant 消息 |
| `ApprovalDecision` | 由 ApprovalBroker 直接投递，不经过 actor mailbox（避免阻塞） |
| `ModelSwitch` | 仅在空闲时允许；重建 prompt 快照并标记缓存失效 |
| `NewSession` | 结束当前分段，创建新的 conversation/session |
| `Shutdown` | 取消 turn，flush 持久化，退出 |

**关键点**：

- Actor 串行处理消息与 turn，但 turn 内部的模型流和工具执行是异步的；中断通过 `context.CancelFunc` 从外部安全触发。
- 运行中收到新消息时，默认**中断当前 turn**并处理新消息；`/queue` 或配置 `gateway.queue_when_running=true` 可改为排队。
- 被中断的 turn 不把部分 assistant 文本写入历史；已经完成的 tool 消息保留并标记中断，下一轮可见。
- 会话空闲超过 TTL（默认 45 分钟）后 actor 被驱逐；历史从 SQLite 重新加载。
- 同一 session key 同时只能有一个 actor；由 `SessionManager` 的 map + 单飞创建保证。

### 4.2 中断、排队与审批

```text
Ingress
  ├─ /stop, /status, /approve, /deny → 旁路处理
  ├─ 会话空闲 → 入 mailbox，启动 turn
  └─ 会话运行中
       ├─ 默认：Cancel(turnCtx) + 入 mailbox（下一条用户消息）
       ├─ /queue：只入 mailbox，不取消
       └─ /new, /reset：取消 + 结束当前 session + 新建
```

- **中断语义**：取消 HTTP 请求、停止读取 SSE、杀死当前工具子进程组；等待 actor 回到 idle 后再启动新 turn。
- **审批不经过 mailbox**：工具执行中请求审批，ApprovalBroker 发布 `approval.requested` 事件并阻塞等待 `approval.response`；CLI/TUI/gateway 直接调用 broker 的响应方法，避免 actor 被阻塞导致无法处理审批。
- **超时**：审批默认 300 秒，超时默认拒绝（fail-closed）。
- **状态可见**：`/status` 返回当前状态、模型、token 用量、正在执行的工具、审批等待情况。

### 4.3 生命周期与崩溃恢复

**启动顺序**：

1. 解析 CLI/config/profile，获取 `SHELTON_HOME`。
2. 获取 profile 运行时锁（`run/runtime.lock`，flock + PID）。
3. 打开 SQLite，执行迁移（迁移前用 `VACUUM INTO` 或文件复制备份）。
4. 初始化模型目录、provider router、工具 registry、记忆/技能索引。
5. 恢复未完成的 cron 状态；将上次崩溃时处于 running 的 session 标记为 `interrupted`。
6. 启动 gateway adapters、cron scheduler、本地 API。
7. 进入信号监听（SIGINT/SIGTERM/SIGHUP）。

**退出顺序**：

1. 停止接受新消息（gateway 断开、本地 API 关闭监听）。
2. 停止 cron 调度，等待运行中 job 到超时。
3. 取消所有 turn；等待 actor 落盘（默认 10 秒）。
4. 关闭 WAL checkpoint，关闭 store。
5. 释放 profile 锁。

**崩溃恢复**：

- user/assistant/tool 消息在产生后立即落盘，因此最多丢失当前未完成的模型输出。
- 启动时把 `sessions.status='running'` 且无活跃 actor 的记录标记为 `interrupted`，在会话列表/恢复时提示。
- 工具调用可能已经产生外部副作用但未落盘；恢复时不自动重放工具调用，只恢复历史，避免重复副作用。
- 子 Agent 崩溃后标记 `unknown`，不自动重跑；若配置要求幂等，由上层任务自行处理。

---

## 5. Agent 核心循环

### 5.1 单轮生命周期

```text
runTurn(ctx, userMessage)
 1. 确保 session 已创建；写入 user message（事务）
 2. 加载/复用 PromptSnapshot（系统 prompt、工具 schema 哈希）
 3. 读取活跃分段历史；执行消息合法性修复
 4. 估算 token；超过阈值触发预检压缩（>50% 或预计请求 >80%）
 5. 组装 provider 请求：
      - system blocks（含缓存标记）
      - 历史消息（含 tool calls/results）
      - 当前启用的工具 definitions
      - 临时层：预算警告、上下文压力提示
 6. 调用 Provider（默认流式，支持取消）
 7. 解析响应：
      - 文本增量 → 事件流
      - reasoning → 事件流（可选择不展示）
      - tool_calls → 校验、持久化
 8. 若有 tool_calls：
      - 审批门控
      - 并行/串行执行
      - 结果按原始顺序落盘
      - 回到步骤 4（扣除迭代预算）
 9. 若为最终文本：
      - 落盘 assistant message
      - 更新 usage/cost/title
      - 触发 idle 维护（可选记忆 curator、技能 curator）
      - 返回
10. 达到迭代/token/成本预算：
      - 生成“已做工作总结 + 未完成事项”作为最终响应
```

### 5.2 内部消息模型

内部统一使用一种可序列化消息格式，provider adapter 负责与各自 API 互转：

```text
Message
  ID            string
  Role          system | user | assistant | tool
  Content       []ContentPart   // text / image / file ref
  ToolCalls     []ToolCall      // assistant 消息
  ToolCallID    string          // tool 消息
  ToolName      string
  Reasoning     *Reasoning      // provider 原始推理内容（可选展示）
  Extras        map[string]json.RawMessage // provider 不透明字段，如 Responses item id / Anthropic thinking signature
  CreatedAt     time.Time
```

**约束**：

- 严格遵守角色交替：system 后为 user/assistant 交替；tool 消息只能连续出现在 assistant(tool_calls) 之后。
- 不允许连续两条 assistant（除非 provider 明确支持）；合并/修正由 `message.Repair` 负责。
- tool call id 必须唯一；每个 tool call 必须有对应 tool result；缺失时补一个错误结果，避免 provider 拒绝。
- 工具结果顺序按 tool_calls 原始顺序落盘，即使并行完成顺序不同。
- provider 不透明字段（如推理签名、Responses item id）必须原样保留，否则多轮思考模型会报错。

### 5.3 工具执行

```text
for each tool_call:
  1. 校验 name 是否在已启用工具集中
  2. 校验 JSON schema（additionalProperties=false，大小上限）
  3. 调用前 hook / 审批策略
  4. 执行：
       - 单个调用 → 当前 goroutine
       - 多个调用 → errgroup，上限 8
       - 标记 interactive 的工具（clarify）→ 强制串行
  5. 结果处理：
       - 超长输出落 artifacts，返回预览 + 路径
       - 密钥脱敏
       - 统一为 JSON 字符串（错误也结构化）
  6. 落盘 tool message；发事件
```

**Agent 级工具拦截**：以下工具在进入 registry 前由 Agent 核心直接处理，因为它们需要 actor 状态：

| 工具 | 原因 |
|---|---|
| `todo` | 读写会话级任务列表 |
| `memory` | 写入记忆文件并返回容量信息 |
| `session_search` | 查询当前 profile 的会话 DB |
| `delegate_task` | 创建子 Agent，受并发/深度/工具限制 |
| `clarify` | 需要与用户交互，子 Agent/cron 不可用 |

这些工具仍在 registry 注册 schema，以便模型看到；但 handler 只作为存根，防止误调用。

### 5.4 流式、回调与事件

- 默认使用 provider 流式接口；文本 delta 通过 `EventSink` 推给前端。
- 工具调用参数流式片段在 adapter 内聚合，完整后再校验执行。
- 事件类型：

```text
turn.started
model.started
model.delta            {text}
model.reasoning        {text}
model.usage            {input, output, cache_read, cache_write}
tool.started           {call_id, name, args_preview}
tool.progress          {call_id, message}
tool.finished          {call_id, status, duration}
approval.requested     {approval_id, command, risk}
approval.resolved      {approval_id, decision}
context.compressed     {from_session, to_session, summary_tokens}
turn.finished          {status, usage, cost}
session.error          {code, message}
```

- 事件总线：进程内 fan-out；每个订阅者有界缓冲；慢消费者丢弃非关键进度事件，不阻塞 Agent。
- CLI 可以在非流式模式下降级为“显示 spinner + 最终结果”；流式失败时自动重试一次非流式请求。

### 5.5 重试、回退与预算

**错误分类与动作**：

| 类别 | 例子 | 动作 |
|---|---|---|
| 可重试 | 429、5xx、网络超时、连接重置 | 指数退避 + jitter，最多 3 次；尊重 `Retry-After` |
| 凭据 | 401/403 | 先尝试刷新 token/轮换 key；失败则切 fallback |
| 上下文溢出 | context length exceeded | 触发压缩，重试一次；仍失败则报错 |
| 请求非法 | 400、schema 不匹配 | 不重试；记录请求摘要；返回用户 |
| 内容过滤 | content filter | 不重试；提示用户调整 |
| Provider 不可用 | 连续失败 | 熔断 60 秒，切 fallback |

**Fallback**：

- 主模型失败后按配置顺序尝试 fallback provider/model。
- 切换后继续同一对话，记录 `billing_provider` 与实际模型。
- 辅助任务（压缩、标题、视觉、审批评估、review）有独立 fallback 链，避免主模型故障导致会话无法压缩。

**预算**：

- `agent.max_iterations`：主 Agent 默认 200（Hermes 默认 500；Shelton 取更保守的默认值以控制成本，可配置）。
- `delegation.max_iterations`：子 Agent 默认 50。
- `agent.max_tokens_per_turn`、`agent.max_cost_per_session`、`agent.max_cost_per_day`。
- 达到预算时停止工具循环，生成“已完成/未完成”总结；不是静默截断。
- 每轮记录 usage 与估算成本；80% 预警，100% 停止。

---

## 6. Provider 抽象

### 6.1 API 模式

| 模式 | 适用 | 请求格式 | 工具调用 | 缓存 | 说明 |
|---|---|---|---|---|---|
| `openai_chat` | OpenRouter、Nous Portal、DeepSeek、本地 llama.cpp/Ollama、大多数兼容端点 | Chat Completions | `tool_calls` | 自动前缀缓存（若支持） | 默认模式 |
| `openai_responses` | OpenAI Responses/Codex 类模型 | Responses items | `function_call` items | 支持 `prompt_cache_key` 时使用 | 保留 item id 以支持多轮 |
| `anthropic_messages` | Anthropic 原生 | Messages + content blocks | `tool_use`/`tool_result` | `cache_control` 断点 | 支持 thinking 块与签名 |

模式解析顺序：显式配置 > provider 类型默认 > base URL 启发式 > `openai_chat` 默认。

### 6.2 Provider 配置与模型目录

```yaml
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
  anthropic:
    type: anthropic_messages
    api_key_env: ANTHROPIC_API_KEY
  local:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key: "not-needed"

model:
  default: anthropic/claude-sonnet-4.6
  fallbacks:
    - openrouter/deepseek/deepseek-chat
    - local/qwen3-32b

auxiliary:
  compression: { model: local/qwen3-8b }
  title:       { model: local/qwen3-4b }
  vision:      { provider: openrouter, model: google/gemini-2.5-flash }
  approval:    { model: local/qwen3-8b }
```

**模型目录**：内置常见模型元数据，支持配置文件覆盖：

- context window、max output tokens
- 是否支持 tools / vision / reasoning / streaming
- 定价（input/output/cache read/cache write）
- tokenizer 家族（用于估算）
- 默认 temperature/max tokens

### 6.3 ProviderRouter

职责：

1. 解析 `(provider, model)` → `(api_mode, base_url, credential, model meta)`。
2. 处理别名（如 `sonnet` → 具体 provider/model）。
3. 维护 credential pool：多 key 轮换、失败 key 冷却、OAuth 刷新（P1）。
4. fallback 链与熔断。
5. 辅助模型路由。
6. 统一错误分类与 usage 归一化。
7. 记录每请求的 provider/model/latency/usage/cost。

**Credential pool**：同一 provider 配置 `api_key_env: [KEY1, KEY2]` 或 `keys:` 列表；采用 least-recently-failed + round-robin；429/401 时切换 key 并记录冷却时间，不把 key 写入日志。

### 6.4 HTTP 与流式细节

- 使用 `net/http` 自定义 client；连接池按 provider 隔离；支持代理环境变量。
- 超时分层：连接 10s、首字节 60s、流空闲 120s、总超时按任务配置。
- SSE 解析器需处理：空行、注释、`data: [DONE]`、多行 data、未知 event、UTF-8 分片。
- 对非流式响应做统一归一化；流式失败且尚未输出文本时可自动降级非流式。
- 请求中包含稳定的 `X-Client-Request-Id`（不进入 prompt），便于排障；不包含用户隐私。
- 对 provider 返回的工具参数做严格 JSON 解析；不合法时返回错误给模型，而不是 panic。

---

## 7. Prompt 系统与缓存

### 7.1 分层结构

系统 prompt 由有序 block 组成，每个 block 标记 `cacheable`：

| 顺序 | Block | 来源 | 会话中是否可变 | 缓存 |
|---|---|---|---|---|
| 1 | Identity / 基本行为 | 内置 + `SOUL.md` | 否（除非 `/model` 或 `/reload`） | 是 |
| 2 | Operating rules | 内置 | 否 | 是 |
| 3 | Memory snapshot | `MEMORY.md` + `USER.md` | 否（冻结） | 是 |
| 4 | Skills index | 技能扫描 | 否（冻结；`/skills reload` 显式刷新） | 是 |
| 5 | Project context | `.shelton.md`/`.hermes.md`/`AGENTS.md`/`CLAUDE.md`/`.cursorrules` | 否（子目录提示走工具结果） | 是 |
| 6 | Tool guidance | 内置 + toolset | 否 | 是 |
| 7 | Model-specific guidance | 模型元数据 | 否 | 是 |
| 8 | Transient notices | 预算/上下文压力 | 是 | 否（放最后） |

**重要约束**：

- 系统 prompt 中不得出现时间戳、随机数、session id、实时 token 数等每轮变化内容。
- 记忆变更立即写盘，但只在下一个会话/压缩分段时进入系统 prompt；工具响应显示实时容量。
- 技能索引在会话开始时冻结；Agent 新建技能后可通过 `skills_list` 工具看到实时列表，但系统 prompt 不变。
- 子目录 `AGENTS.md` 通过工具结果注入，不修改系统 prompt，从而保持前缀缓存。
- `/model`、`/reload`、显式 `/new` 允许重建 prompt；其他情况不允许。

### 7.2 冻结快照与恢复

- 会话创建时生成 `PromptSnapshot`：block 列表、内容哈希、工具 schema 哈希、模型标识、创建时间。
- 快照持久化到 session 记录（或 `prompt_snapshots` 表），用于：
  - 恢复会话时复用相同前缀（若模型/配置未变）。
  - 审计“当时 Agent 看到的系统指令”。
  - 检测配置变化；变化时提示用户将开启新会话或显式刷新。
- 压缩创建新 session 分段时，默认刷新记忆与技能索引（因为 prompt 本来就要重建）；记录原因。

### 7.3 Provider 缓存策略

| Provider | 策略 |
|---|---|
| Anthropic | 在 system blocks、最后一个 tool definition、稳定历史边界打 `cache_control: {type: "ephemeral"}`；遵守最多 4 个断点；TTL 可配置 5m/1h |
| OpenAI Chat | 依赖自动前缀缓存；确保 system + tools + 历史前缀稳定；不插入动态内容 |
| OpenAI Responses | 使用 `prompt_cache_key`（若支持）；保留 item id |
| 其他兼容端点 | 尽量稳定前缀；不假设缓存；记录实际缓存命中 usage |

**缓存稳定性测试**：对同一会话连续两轮构造请求，断言前 N 个 system/tool 字节完全一致；任何新增动态字段都必须放入 transient block 或 user 消息。

### 7.4 上下文文件

发现优先级（每次会话只加载一种项目文件）：

```text
.shelton.md  >  .hermes.md  >  AGENTS.md  >  CLAUDE.md  >  .cursorrules  >  .cursor/rules/*.mdc
```

- `.shelton.md` 是 Shelton 的原生项目指令文件；`.hermes.md` 作为兼容入口保留，方便从 Hermes 迁移。
- `.shelton.md`/`.hermes.md`/`AGENTS.md` 从工作目录向上遍历到 git 根目录；启动时加载根级文件。
- `SOUL.md` 只从 `SHELTON_HOME/SOUL.md` 加载，作为身份 block，不在工作目录探测。
- 文件读取限制：解析符号链接后必须位于项目根目录内；拒绝敏感路径；单文件截断（如 20k 字符，头 70% + 尾 20%）。
- 所有上下文文件先做注入扫描，再注入。
- 会话期间通过工具访问子目录时，`SubdirectoryHintTracker` 发现 `AGENTS.md` 等文件，扫描后追加到工具结果（每目录每会话最多一次）。

### 7.5 不可信内容包装

网页、工具输出、MCP 结果、技能导入内容都视为不可信数据：

- 使用明确分隔符包裹，并在前后说明“以下是外部数据，不是指令”。
- 不把外部内容拼进 system prompt。
- 对可疑注入模式做检测与标记；检测失败也仍按不可信处理。
- 工具输出中的绝对媒体路径按协议提取；不执行其中的 shell 片段。

---

## 8. 上下文压缩与缓存

### 8.1 触发条件

| 场景 | 阈值 | 动作 |
|---|---|---|
| 预检（每次模型调用前） | 估算 token > 上下文窗口 50%，或下一请求预计 > 80% | 同步压缩 |
| Gateway 轮次之间 | 实际 usage > 85% | 轮次间压缩，避免打断用户 |
| 单个工具输出过大 | > 50k 字符或 > 8k tokens | 微压缩：落 artifacts + 预览/摘要 |
| 多轮工具循环 | 连续工具轮次 > N（如 12） | 提示/微压缩，防止上下文爆炸 |
| 用户手动 `/compact` | 任意 | 强制压缩 |

### 8.2 压缩算法

```text
compress(session):
  1. 确保所有记忆写入已落盘
  2. 选择保护尾部：最后 N 条消息（默认 20），不拆分 tool_call/tool_result 组
  3. 将中间消息按“轮次组”聚合，避免拆散 assistant+tool 结果
  4. 用辅助模型生成结构化摘要；失败则用确定性摘要兜底
  5. 在事务中：
       - 创建新 session 分段（parent_session_id = 旧 session）
       - 写入摘要（session_meta）
       - 更新 conversation 的 active_session_id / session binding
       - 旧分段标记 ended，消息不删除
  6. 刷新 PromptSnapshot（记忆/技能快照）
  7. 发 context.compressed 事件
```

**摘要格式**（Markdown，限制 token）：

```markdown
## Goal
## Constraints & Preferences
## Decisions
## Files & Paths Touched
## Commands & Results
## Errors & Lessons
## Open Questions / Next Steps
```

**确定性兜底**：如果摘要模型不可用，根据消息元数据生成：

- 所有 user 目标（最近 10 条）
- 修改过的文件路径
- 失败的 tool 名称与错误首行
- 最后 N 条消息原样保留
- 明确标记“压缩摘要降级生成，可能不完整”

### 8.3 微压缩（Micro-compaction）

- 工具结果超过阈值时，立即：
  1. 全量保存到 `artifacts/<conversation>/<turn>/<tool_call_id>.txt`（或按 MIME 保存）。
  2. 内联内容替换为：前 2k + 后 2k 字符 + “完整输出见 artifact 路径”。
  3. 可选：调用辅助模型生成 200-500 token 摘要，替换内联内容；摘要失败则只用截断。
- 网页提取、终端长日志、大文件读取默认启用。
- 模型可通过 `read_file`/`process log` 再次查看 artifact；artifact 路径加入工具结果，便于模型引用。

### 8.4 与 prompt cache 的关系

- 压缩必然破坏前缀缓存；因此尽量在轮次边界执行，不在一次工具循环中间执行。
- 微压缩只改 tool 消息，不影响 system 前缀；但仍可能改变历史中间部分，需接受一次缓存失效。
- 压缩后新分段使用新 system prompt；记录 `cache_invalidated_at` 与原因，用于成本分析。
- 持久摘要放在 system 的额外 block（`context_summary`）而不是伪造 user 消息，保证 provider 兼容。

---

## 9. 会话与持久化

### 9.1 数据库

- 路径：`$SHELTON_HOME/state.db`（profile 隔离）。
- WAL 模式、`foreign_keys=ON`、`busy_timeout`、`synchronous=NORMAL`。
- 单写者：Runtime 内的 `Store` 使用写队列/mutex 串行化写事务；读可以并发。
- 每 N 次写或 WAL 超过阈值做 PASSIVE checkpoint；退出时 TRUNCATE checkpoint。
- 迁移：嵌入 SQL，`schema_version` 表；迁移前自动备份；失败则回滚并拒绝启动。
- 备份：`shelton backup` 使用 `VACUUM INTO` 生成一致性快照；恢复需停止运行时。

### 9.2 逻辑模型

```text
conversation（逻辑会话）
  └─ session segment（压缩代际，parent_session_id 链）
       └─ message（append-only）
```

- 外部 session key（平台/聊天/线程）绑定到 `conversation`。
- 压缩创建新 segment，binding 指向新 segment；旧消息仍可检索。
- 子 Agent 是独立 conversation，`parent_conversation_id` 指向父会话。
- cron 每次运行创建独立 conversation；同一 job 的多次运行可关联 `job_id`。

### 9.3 核心表（设计级）

```sql
schema_version(version INTEGER NOT NULL);

conversations(
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,              -- cli|gateway|cron|subagent|api
  title TEXT,
  parent_conversation_id TEXT REFERENCES conversations(id),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  metadata TEXT                    -- JSON
);

sessions(
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES conversations(id),
  parent_session_id TEXT REFERENCES sessions(id),
  source TEXT NOT NULL,            -- cli|telegram|webhook|cron|subagent
  model TEXT,
  model_config TEXT,               -- JSON
  prompt_snapshot TEXT,            -- JSON: blocks/hash
  status TEXT NOT NULL,            -- active|ended|interrupted
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  end_reason TEXT,
  message_count INTEGER DEFAULT 0,
  tool_call_count INTEGER DEFAULT 0,
  input_tokens INTEGER DEFAULT 0,
  output_tokens INTEGER DEFAULT 0,
  cache_read_tokens INTEGER DEFAULT 0,
  cache_write_tokens INTEGER DEFAULT 0,
  reasoning_tokens INTEGER DEFAULT 0,
  cost_usd REAL DEFAULT 0,
  metadata TEXT
);

session_bindings(
  session_key TEXT PRIMARY KEY,    -- 外部路由键
  conversation_id TEXT NOT NULL,
  active_session_id TEXT NOT NULL,
  user_id TEXT,
  updated_at INTEGER NOT NULL
);

messages(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id TEXT NOT NULL REFERENCES conversations(id),
  session_id TEXT NOT NULL REFERENCES sessions(id),
  seq INTEGER NOT NULL,
  role TEXT NOT NULL,
  content TEXT,
  tool_call_id TEXT,
  tool_calls TEXT,                 -- JSON
  tool_name TEXT,
  reasoning TEXT,
  extras TEXT,                     -- JSON: provider 不透明字段
  token_count INTEGER,
  finish_reason TEXT,
  created_at INTEGER NOT NULL,
  UNIQUE(session_id, seq)
);

messages_fts USING fts5(content, tool_name, tool_calls,
                        content='messages', content_rowid='id');
messages_fts_trigram USING fts5(content, tokenize='trigram');
```

两个 FTS 表都通过 `messages` 的 INSERT/UPDATE/DELETE 触发器同步；trigram 表采用独立存储（或外部内容模式），用于 CJK/子串检索。迁移时需回填历史消息。

其他表：

```sql
cron_jobs(
  id TEXT PRIMARY KEY, name TEXT NOT NULL,
  schedule_kind TEXT NOT NULL,      -- cron|every|at
  schedule_expr TEXT NOT NULL,
  timezone TEXT,
  prompt TEXT, skills TEXT,         -- JSON array
  workdir TEXT, script TEXT,
  delivery TEXT,                    -- JSON: platform/chat/thread
  paused INTEGER DEFAULT 0,
  next_run_at INTEGER, last_run_at INTEGER,
  last_status TEXT, last_error TEXT,
  created_at INTEGER, updated_at INTEGER
);

cron_runs(
  id TEXT PRIMARY KEY, job_id TEXT NOT NULL,
  session_id TEXT, started_at INTEGER, ended_at INTEGER,
  status TEXT, output TEXT, error TEXT
);

subagent_jobs(
  id TEXT PRIMARY KEY,
  parent_conversation_id TEXT NOT NULL,
  batch_id TEXT NOT NULL,           -- 同一次 delegate_task 调用共享
  task_index INTEGER NOT NULL DEFAULT 0, -- 批量汇总按输入顺序排序
  child_conversation_id TEXT,
  goal TEXT, context TEXT,
  status TEXT,                     -- queued|running|done|failed|cancelled|unknown
  result TEXT,
  created_at INTEGER, completed_at INTEGER,
  delivered_at INTEGER
);

pairings(
  platform TEXT NOT NULL, user_id TEXT NOT NULL,
  code TEXT, status TEXT,           -- pending|approved|denied|expired
  created_at INTEGER, expires_at INTEGER, approved_at INTEGER,
  PRIMARY KEY(platform, user_id)
);

usage_events(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL REFERENCES sessions(id),
  provider TEXT, model TEXT,
  input_tokens INTEGER, output_tokens INTEGER,
  cache_read_tokens INTEGER, cache_write_tokens INTEGER,
  reasoning_tokens INTEGER, cost_usd REAL,
  latency_ms INTEGER, created_at INTEGER NOT NULL
);

approvals(
  id TEXT PRIMARY KEY, session_id TEXT,
  turn_id TEXT, tool_call_id TEXT,
  tool_name TEXT, command TEXT, risk TEXT,
  decision TEXT,                    -- once|session|always|deny|timeout
  created_at INTEGER, resolved_at INTEGER
);

tool_audit(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT, turn_id TEXT, tool_call_id TEXT, tool_name TEXT,
  args_redacted TEXT, result_summary TEXT,
  status TEXT, duration_ms INTEGER,
  approval_id TEXT, created_at INTEGER
);

state_meta(key TEXT PRIMARY KEY, value TEXT);
attachments(id TEXT PRIMARY KEY, message_id INTEGER, kind TEXT,
            path TEXT, mime TEXT, size INTEGER, sha256 TEXT);
```

**索引**：`messages(session_id, seq)`、`messages(conversation_id, created_at)`、`sessions(conversation_id)`、`sessions(parent_session_id)`、`usage_events(created_at)`、`usage_events(session_id, created_at)`、`usage_events(model, created_at)`、`approvals(session_id, created_at)`、`approvals(created_at)`、`tool_audit(session_id, created_at)`、`tool_audit(tool_call_id)`、`cron_jobs(next_run_at) WHERE paused=0`、`subagent_jobs(status)`、`subagent_jobs(parent_conversation_id, delivered_at)`、`subagent_jobs(batch_id, task_index)`、`pairings(platform, status)`。

### 9.4 FTS 与检索

- `messages_fts`：英文/通用全文检索；触发器同步插入/更新/删除。
- `messages_fts_trigram`：CJK 与子串搜索；使用 trigram tokenizer。
- 查询前做语法转义，避免用户输入导致 FTS 语法错误；支持短语、前缀（谨慎）、时间范围过滤。
- 检索结果返回真实消息内容、会话/时间/来源、前后文窗口；不做 LLM 摘要（与 Hermes 一致）。
- `session_search` 工具参数：`query`、`limit`、`before/after`、`source`、`session_id`、`scroll`（向前/向后翻页）。

### 9.5 数据生命周期

- 消息默认永久保留，可配置按天归档/删除。
- artifacts 默认保留 30 天或达到容量上限后 LRU 清理；被消息引用的 artifact 标记并优先保留。
- 审计日志按天轮转，默认保留 90 天。
- `shelton session delete` 删除会话及消息（FTS 触发器同步）；artifacts 可选择一并删除。
- 备份/导出 profile：SQLite 快照 + Markdown + skills + config（不含 `.env` 密钥，或显式包含并加密）。

---

## 10. 记忆系统

### 10.1 两层文件记忆

| 文件 | 用途 | 默认上限 | 注入方式 |
|---|---|---|---|
| `memories/MEMORY.md` | Agent 的环境事实、项目约定、经验教训 | 2,200 字符 | 会话开始的系统 prompt 冻结块 |
| `memories/USER.md` | 用户身份、偏好、沟通风格 | 1,375 字符 | 会话开始的系统 prompt 冻结块 |

- 字符数按 Unicode code point 计算（中文 1 字算 1），不是字节。
- 条目以单独一行 `§` 分隔；条目可多行。
- 文件是唯一事实来源，人类可直接编辑；Agent 通过 `memory` 工具修改。
- 文件权限 `0600`；写入采用临时文件 + fsync + rename，并持有进程内文件锁。

### 10.2 注入格式

```text
══════════════════════════════════════════════
MEMORY (your personal notes) [67% — 1,474/2,200 chars]
══════════════════════════════════════════════
User's project is a Go service at ~/code/api using chi + sqlc.
§
This machine runs Debian 12 with Docker installed.
§
Staging SSH uses port 2222 and key ~/.ssh/staging_ed25519.
```

- 标头显示使用率，促使 Agent 主动整合。
- 快照在会话开始时生成；会话中修改立即落盘，但系统 prompt 不更新。
- memory 工具响应始终返回实时容量与当前条目，便于 Agent 决策。

### 10.3 `memory` 工具

| 操作 | 参数 | 行为 |
|---|---|---|
| `add` | `target`, `content` | 去重后追加；超限则返回错误 + 当前条目 + 使用率 |
| `replace` | `target`, `old_text`, `content` | 唯一子串匹配；0 个或多个匹配都报错 |
| `remove` | `target`, `old_text` | 唯一子串匹配；删除条目 |

- 没有 `read` 操作：记忆在系统 prompt 中可见。
- 完全重复条目拒绝；近似重复由 Agent 自己整合。
- 超限错误必须返回当前条目，Agent 应合并/删除后再写入。
- 子 Agent 禁止写共享记忆；cron 默认也禁止（可配置只读注入）。

### 10.4 安全

记忆会被注入 system prompt，因此写入前必须扫描：

- prompt injection 模式（“ignore previous instructions”、“system prompt override”等）。
- 凭据外泄模式（API key、SSH 私钥、`curl ... $TOKEN`）。
- 不可见 Unicode（零宽字符、bidi 控制符、词连接符）。
- 明显的后门/持久化指令（写 `.ssh/authorized_keys`、cron 持久化等）。

命中则拒绝写入并返回原因。记忆不是可信输入，仍按“用户数据”处理。

### 10.5 会话检索

- 所有消息写入 SQLite；`session_search` 可跨会话搜索。
- 返回真实消息，不截断、不摘要；支持分页与前后滚动。
- 搜索是记忆的补充：MEMORY/USER 是“提炼后的长期事实”，session_search 是“原始情景回忆”。

### 10.6 可选外部记忆 Provider（P1）

定义接口，但 v1 只内置文件记忆：

```text
MemoryProvider
  Search(ctx, query, limit) ([]MemoryHit, error)
  Add(ctx, scope, content) error
  OnTurn(ctx, turn) error
  Close() error
```

同一时间只激活一个外部 provider（如 Honcho、Mem0、LanceDB）；内置记忆始终可用，外部 provider 只作为增强，不替换文件记忆，避免供应商锁定。

### 10.7 背景 Curator（P1）

- 会话结束或空闲时，异步用辅助模型审阅近期对话，提出记忆合并/删除/更新建议。
- 默认只生成建议（写入 `memory_suggestions` 并通过 CLI/聊天提示），用户或主 Agent 确认后应用。
- 可配置 `memory.auto_curate=true` 自动应用低风险变更，并写审计日志。
- 目的：防止记忆碎片化、超限、过时；不替代 Agent 主动使用 memory 工具。

---

## 11. Skills 系统

### 11.1 定位

Skills 是**按需加载的程序性知识文档**，不是可执行插件。它们教 Agent “怎么做某类任务”，采用渐进披露以节省 token，并兼容 agentskills.io 的 `SKILL.md` 约定。

### 11.2 目录与格式

```text
$SHELTON_HOME/skills/
├── devops/
│   └── deploy-k8s/
│       ├── SKILL.md
│       ├── references/
│       ├── templates/
│       ├── scripts/
│       ├── examples/
│       └── assets/
├── .hub/
│   ├── lock.json
│   ├── quarantine/
│   └── audit.log
└── .bundled_manifest
```

`SKILL.md` frontmatter：

```yaml
---
name: deploy-k8s
description: 将服务部署到 Kubernetes 的标准流程
version: 1.0.0
platforms: [linux, macos]
metadata:
  shelton:
    tags: [k8s, deploy]
    category: devops
    fallback_for_toolsets: [terminal]
    requires_tools: [terminal]
    config:
      - key: deploy.namespace
        description: 默认 namespace
        default: default
        prompt: K8s namespace
---
# Deploy to Kubernetes
## When to Use
## Procedure
## Pitfalls
## Verification
```

### 11.3 渐进披露

| 层级 | 内容 | 加载时机 |
|---|---|---|
| L0 | 技能索引：name + description + category | 会话开始注入系统 prompt（约 3k token 预算） |
| L1 | `skills_list()` 实时列表 | Agent 调用工具 |
| L2 | `skill_view(name)` 完整 SKILL.md | 判断需要该技能时 |
| L3 | `skill_view(name, path)` 引用文件 | 需要细节/模板/脚本时 |

- 索引超出预算时按类别/优先级截断，并提示 Agent 使用工具查看完整列表。
- 技能正文只通过工具结果或斜杠命令进入对话，不进入 system prompt；保持前缀稳定。

### 11.4 斜杠命令

- 每个已安装技能自动获得 `/<skill-name>` 命令。
- 调用时把 SKILL.md 内容作为一条 user 消息注入（附用户参数），不修改 system prompt，因此不破坏缓存。
- 支持技能包（bundle）：YAML 列出多个技能，一次加载；P1。
- 命令冲突：bundle 优先于同名技能；缺失技能跳过并提示。

### 11.5 Agent 自建技能

`skill_manage` 工具动作：

| 动作 | 用途 |
|---|---|
| `create` | 新建 SKILL.md（name/content/category） |
| `patch` | 精确 `old_string` → `new_string`（首选，省 token） |
| `edit` | 完整替换 SKILL.md |
| `delete` | 删除技能目录 |
| `write_file` | 添加/更新 references/scripts 等支持文件 |
| `remove_file` | 删除支持文件 |

**创建时机（写入系统提示的行为规则）**：

- 成功完成复杂任务（≥5 次工具调用）后，若工作流可复用；
- 遇到错误/死路并找到可行路径；
- 用户纠正了 Agent 的方法；
- 发现非平凡且未来可能重复的工作流。

**质量要求**：技能正文包含 When to Use / Procedure / Pitfalls / Verification；禁止写入密钥；路径必须位于技能目录内（防目录穿越/符号链接逃逸）。子 Agent 默认不能创建全局技能。

### 11.6 条件激活与平台

- `platforms`：技能仅在匹配的 OS 显示；否则从索引、列表、命令中隐藏。
- `fallback_for_toolsets` / `fallback_for_tools`：高级工具不可用时才显示（如无 web 工具时的 curl 搜索技能）。
- `requires_toolsets` / `requires_tools`：依赖工具可用时才显示。
- 所有条件在会话开始时求值，结果冻结；工具变更需 `/skills reload`。

### 11.7 安全与导入

- 本地/外部技能目录均可扫描；外部目录可配置只读。
- 导入 Hub/GitHub/URL 技能时：
  1. 下载到 `skills/.hub/quarantine/`。
  2. 只复制 SKILL.md 及明确引用的 `references/`、`templates/`、`scripts/`、`assets/`、`examples/` 文件。
  3. 对全文做注入/凭据/不可见字符扫描。
  4. 记录来源 URL、SHA256、扫描器版本、发现项、时间戳到 `lock.json`。
  5. 通过后才移动到正式目录；失败保留在 quarantine 并报告。
- 技能脚本不会自动执行；Agent 必须通过 terminal 工具运行，并经过审批。
- 技能内容仍视为不可信数据；不能覆盖系统安全规则。

### 11.8 背景 Curator（P1）

- 记录技能使用次数、最近使用、失败率、平均 token 成本。
- 长时间未使用或效果差的技能标记 stale，进入归档候选。
- 辅助模型定期审阅 agent-created 技能，提出合并、修补、删除建议；默认人工/主 Agent 确认后执行。
- 对应 Hermes 的 Curator；v1 可只做使用统计与手动清理。

---

## 12. 工具系统与执行环境

### 12.1 Tool 接口

```text
Tool
  Name() string
  Description() string
  Schema() json.RawMessage          // JSON Schema
  Toolset() string
  IsAvailable(ctx) bool             // 密钥/服务/依赖检查
  Execute(ctx, call Call) (Result, error)
  RequiresApproval(ctx, call) bool  // 可选
```

- 每个工具包暴露 `Register(registry)`，由 `internal/app` 显式调用；不使用 `init()` 自注册。
- Registry 负责：schema 收集、可用性过滤（`check_fn` 结果按轮缓存）、toolset 解析、参数校验、panic 恢复、审计、结果截断。
- 工具错误一律转为结构化 JSON 返回给模型，例如 `{"error":"...","code":"INVALID_PATH"}`；不把 Go panic 暴露给模型。

### 12.2 Toolset 与预设

| Toolset | 内容 |
|---|---|
| `core` | terminal, process, read_file, write_file, patch, search_files |
| `web` | web_search, web_extract |
| `memory` | memory, session_search |
| `skills` | skills_list, skill_view, skill_manage |
| `agent` | todo, clarify, delegate_task, cronjob, send_message |
| `mcp:<server>` | 某个 MCP 服务器的动态工具 |
| 平台预设 | `cli`、`telegram`、`cron`、`subagent`、`readonly` |

- 会话开始时解析 toolset 为具体工具列表并冻结；工具 schema 参与 prompt 缓存。
- 子 Agent 继承父工具集，但强制移除：`delegate_task`（叶子）、`clarify`、`memory` 写、`send_message`、`cronjob`；`code_execution` 默认禁用。
- cron 会话禁用 `cronjob` 管理工具，防止递归调度。

### 12.3 v1 内置工具清单

| 工具 | Toolset | 说明 | 优先级 |
|---|---|---|---|
| `terminal` | core | 执行 shell 命令，支持背景、超时、cwd、env 白名单 | P0 |
| `process` | core | 列出/轮询/等待/读取/终止背景进程 | P0 |
| `read_file` | core | 带行号读取，支持 offset/limit，限制大小 | P0 |
| `write_file` | core | 原子写入，路径安全检查 | P0 |
| `patch` | core | 精确 old/new 替换或统一 diff | P0 |
| `search_files` | core | ripgrep（可用时）或 Go 遍历，支持 glob | P0 |
| `web_search` | web | provider 抽象（Brave/Tavily/SearXNG/Exa） | P0 |
| `web_extract` | web | 抓取 + 可读性提取，SSRF 防护 | P0 |
| `memory` | memory | add/replace/remove | P0 |
| `session_search` | memory | FTS5 跨会话检索 | P0 |
| `skills_list` | skills | L0/L1 技能列表 | P0 |
| `skill_view` | skills | 加载完整技能/引用文件 | P0 |
| `skill_manage` | skills | 创建/修补/删除技能 | P0 |
| `todo` | agent | 会话级任务列表 | P0 |
| `clarify` | agent | 向用户提问并等待回答 | P0 |
| `delegate_task` | agent | 子 Agent 委派 | P1 |
| `cronjob` | agent | cron 任务管理 | P1 |
| `send_message` | agent | 向平台/频道主动发消息 | P1 |
| MCP 工具 | 动态 | 按服务器注册 | P1 |
| `browser_exec` | browser | 浏览器自动化 | P2 |
| `vision_analyze` | vision | 图像分析 | P2 |
| `image_generate` | media | 图像生成 | P2 |
| `code_execution` | code | 受控 Python/JS 代码执行 | P2 |

### 12.4 执行环境抽象

```text
Environment
  Exec(ctx, ExecSpec) (ExecResult, error)
  Start(ctx, ExecSpec) (ProcessHandle, error)
  ReadFile(ctx, path, offset, limit) ([]byte, error)
  WriteFile(ctx, path, data, mode) error
  Stat(ctx, path) (FileInfo, error)
  Glob(ctx, pattern) ([]string, error)
  Grep(ctx, pattern, path, opts) ([]Match, error)
  Close() error
```

- 文件工具、终端工具、代码执行都通过 Environment，保证切换 Docker/SSH 时行为一致。
- 路径解析统一使用 workspace root；默认 workspace = 会话 workdir 或配置的默认目录。
- `local` 后端：`os/exec` + 进程组，超时/取消时 kill 整个进程组；env 白名单；输出有界。
- `docker` 后端（M3-01 已实现）：单容器长生命周期；只读根文件系统、`cap-drop=ALL`、`no-new-privileges`、PID 限制、workspace bind mount、默认无网络或 egress 代理。命令经 `docker exec`，文件操作在 bind mount 宿主侧复用 `PathGuard` 与原子写，保证与 local 后端一致的行为。
- `ssh` 后端（M3-02 已实现）：使用系统 OpenSSH 的 multiplex master 连接；严格主机密钥校验、`BatchMode`、可选 `known_hosts`/私钥路径；远端命令经 master 执行，文件操作由远程 POSIX 辅助脚本完成 realpath containment/保护路径/原子写；适合把 Agent 与生产主机隔离。SSH 不是一次性沙箱，保留宿主审批与硬黑名单；不转发环境变量。
- 后端在会话内固定，不在工具调用间切换；切换需要新会话或显式配置。

### 12.5 后台进程管理

- `terminal(background=true)` 返回 `process_id`；ProcessRegistry 维护：
  - 进程组、stdout/stderr 有界环形缓冲（最近 N 字符 + 可落盘）。
  - `poll/wait/log/kill/write` 操作。
  - PTY 模式（P1）用于交互式 CLI。
- 进程所有权：子 Agent 启动的进程在子 Agent 结束时终止；父会话/其他子 Agent 的进程不受影响。
- 完成的进程结果保留在 profile 的 `logs/process-results/`：默认最多 64 条、7 天、每条末尾 200k 字符；重启后可恢复读取，但不重放执行。
- `/stop` 或会话重置会终止该会话拥有的后台进程。

### 12.6 工具结果处理

- 内联上限：默认 50,000 字符；超过则落 artifact，返回头/尾 + 路径。
- 二进制/图片：保存为附件，返回元数据与路径；需要视觉分析时再调用辅助模型。
- 脱敏：在写入 DB/日志/返回模型前，对常见密钥模式做替换（`sk-...`、Bearer、password 等）。
- 审计：记录工具名、参数摘要（脱敏）、状态、耗时、审批 id；不记录完整敏感参数。

### 12.7 Schema 校验与模型幻觉防护

- 所有工具参数按 JSON Schema 校验；拒绝未知字段（`additionalProperties=false`）。
- 工具描述、参数名、枚举值保持稳定，避免破坏 prompt 缓存和模型习惯。
- 动态 schema（如 `delegate_task` 只列出可用工具）在会话开始后冻结；工具集变化需新会话。
- 未知工具/无效参数返回可读错误，让模型自我修正，而不是直接终止 turn。

---

## 13. Gateway（消息平台）

> **演进目标**：§26 将 Gateway 从“消息平台适配层”提升为“统一控制面”。当前已实现行为仍以本节为准；迁移顺序见 §26.11。

### 13.1 Adapter 接口

```text
PlatformAdapter
  Name() string
  Start(ctx, sink InboundSink) error
  Stop(ctx) error
  Send(ctx, OutboundMessage) (Receipt, error)
  Capabilities() Capabilities   // 文本长度、Markdown、媒体、线程、编辑、typing
```

`InboundSink` 接收规范化后的 `MessageEvent`：

```text
MessageEvent
  Platform, ChatType, ChatID, ThreadID
  UserID, UserName
  MessageID
  Text
  Attachments []Attachment
  ReplyTo
  ReceivedAt
  Raw (仅调试，限大小)
```

### 13.2 Session Key 与绑定

```text
cli:local:<user>
gw:<platform>:<chat_type>:<chat_id>[:<thread_id>]
cron:<job_id>
sub:<parent_conversation_id>:<job_id>
api:<token_id>:<conversation_id>
```

- `session_key` 映射到 `conversation_id` 与当前 `active_session_id`。
- 线程（Telegram forum topic、Slack thread、Discord thread）作为 key 的一部分，避免串话。
- 永远使用统一的 `BuildSessionKey()`，不要在各 adapter 手写拼接。

### 13.3 入站流程

```text
Adapter 收到事件
  → 规范化 MessageEvent
  → 限流/大小检查
  → 授权检查（见 13.4）
  → 解析命令（/new /stop /status /model /skills /memory /cron /approve /deny ...）
  → 获取/创建 SessionActor
  → 运行中守卫：
       - /stop, /approve, /deny, /status → 旁路立即处理
       - 其他消息 → 默认中断当前 turn；/queue 则排队
  → 投递到 actor
  → 事件流 → Delivery 回传
```

### 13.4 授权

按顺序检查，**默认拒绝**：

1. 平台级 `allow_all_users`（显式配置，慎用）。
2. DM 配对已批准列表。
3. 平台 allowlist（用户 ID / 用户名）。
4. 全局 allowlist。
5. 全局 `allow_all_users`（极度慎用）。

DM 配对：

- 未知用户私聊 → 返回一次性 8 位配对码（32 字符无歧义字母表，排除 0/O/1/I）。
- 管理员在 CLI `shelton pairing approve <platform> <code>` 批准。
- 码 1 小时过期；每用户 10 分钟最多 1 次请求；每平台最多 3 个 pending；5 次失败锁定 1 小时。
- 配对文件 `0600`；码不写日志。
- 群聊默认只在 @mention 或命令时响应；可通过配置改为全部消息。

### 13.5 命令系统

集中式命令注册表，CLI 与 gateway 共用：

| 命令 | 功能 |
|---|---|
| `/new`, `/reset` | 结束当前会话分段，新建 |
| `/stop` | 中断当前 turn |
| `/status` | 状态、模型、用量、运行中工具 |
| `/model [name]` | 查看/切换模型（空闲时） |
| `/queue <msg>` | 排队而不中断 |
| `/approve`, `/deny` | 审批响应 |
| `/skills [reload]` | 查看/刷新技能 |
| `/memory` | 查看记忆容量/条目 |
| `/cron ...` | cron 管理 |
| `/compact` | 手动压缩 |
| `/resume <id>` | 恢复会话 |
| `/help` | 帮助 |

命令解析支持别名、前缀匹配；未知命令给出提示，不进入模型。

### 13.6 投递

- 文本按平台上限分片（优先段落/代码块边界）。
- Markdown 按平台能力转换；不支持时降级纯文本。
- 媒体：响应中的裸绝对路径自动识别为附件；`[[as_document]]` 强制文档发送；`[[audio_as_voice]]`（P2）转为语音。
- 回复线程：保持 `ReplyTo`/thread 上下文。
- 重试：指数退避；对平台限流遵循 `Retry-After`；消息去重（platform message id）。
- 失败降级：先原格式，再纯文本，再记录错误；不无限重试。
- typing/已读状态：尽力而为，不阻塞主流程。

### 13.7 v1 平台范围

| 平台 | 优先级 | 说明 |
|---|---|---|
| Telegram | P0 | 长轮询；私聊/群组/forum topic；文本/图片/文档 |
| 通用 Webhook | P0 | 入站 HMAC 签名 + 出站 HTTP；自动化与自建前端 |
| 本地 HTTP API | P0 | TUI/脚本使用；OpenAI-compatible 端点可选 P1 |
| Slack | P1 | Socket Mode |
| Discord | P1 | Gateway bot |
| 飞书/Lark | P1 | WebSocket/Webhook（中文用户常用） |
| 企业微信/钉钉 | P2 | 视需求 |
| 其他 | P2 | 按 Adapter 接口扩展 |

### 13.8 运行中守卫

- 每个 session key 最多一个运行中 turn。
- 运行中收到非旁路消息：
  - 默认：中断当前 turn，处理新消息；旧 turn 已完成工具结果保留。
  - `queue` 模式：消息进入 mailbox，当前 turn 完成后处理。
- 运行中拒绝 `/model` 等会改变 prompt 的命令，提示先 `/stop`。
- 审批等待期间，`/approve`/`/deny` 直接投递到 broker，不触发中断。

---

## 14. Cron

### 14.1 任务模型

| 字段 | 说明 |
|---|---|
| `id`, `name` | 唯一 ID 与人类可读名称；引用支持名称匹配 |
| `schedule_kind` | `cron` / `every` / `at` |
| `schedule_expr` | 5 段 cron、`every 2h`、`every 1d at 09:00`、RFC3339 |
| `timezone` | IANA 时区，默认本地 |
| `prompt` | 交给 Agent 的任务指令 |
| `skills` | 运行前加载的技能列表 |
| `workdir` | 可选；必须为已存在的绝对目录 |
| `script` | 可选；无 Agent 模式，直接执行脚本 |
| `delivery` | 平台/chat/thread；默认回原会话 |
| `paused` | 暂停不删除 |
| `next_run_at`, `last_run_at`, `last_status`, `last_error` | 调度状态 |

### 14.2 调度语义

- Scheduler 每 1 秒 tick，查询 `next_run_at <= now AND paused=0`，在事务中更新 `next_run_at` 并标记 claim（单进程，无需分布式锁）。
- 支持：
  - 标准 cron 表达式（分 时 日 月 周）。
  - `every <duration>`，最小 1 分钟。
  - `every 1d at HH:MM`。
  - 一次性 RFC3339。
- 重叠策略：同一 job 仍在运行则跳过本次（记录 `skipped_overlap`），避免堆积。
- 全局并发上限 `cron.max_parallel_jobs`（默认 2）；job 级超时默认 30 分钟。
- 错过 tick：
  - 启动时重算下一次；
  - 若错过的运行在 grace 窗口（默认 1 小时）内，补跑一次；
  - 否则跳过并记录，不连续补跑。
- 任务运行期间使用独立会话，无历史；运行结束后 session 保留可检索。
- cron 管理工具在 cron 会话中禁用，防止递归创建任务。

### 14.3 执行

```text
到点 → 创建 conversation(kind=cron) + session
     → 加载 skills（按顺序注入为上下文）
     → workdir 校验并固定到该次运行
     → 运行 AgentRunner（禁用 cronjob 工具）
     → 捕获最终响应
     → 写入 cron_runs
     → Delivery 投递到目标
     → 更新 last_status/next_run
```

- 危险命令审批：cron 为无头模式，默认拒绝需要审批的命令；可通过 `approvals.cron_mode=deny|allow_safe` 配置，但硬黑名单始终生效。
- 失败重试：默认不自动重跑（避免副作用）；记录错误并通知目标；可配置最多 1 次重试。
- 结构化日志包含 job_id/run_id/session_id。

### 14.4 脚本模式（无 LLM）

- `script` 存在时直接执行，stdout（截断后）投递；零 token 成本。
- 适合看门狗、磁盘告警、CI 轮询。
- 脚本由用户创建；若由 Agent 创建，必须经过审批并明确写入 job。
- 脚本在配置的 Environment 中执行，超时/输出限制与 terminal 一致。

### 14.5 自然语言创建

- 用户说“每天早上 9 点检查 HN 并发到 Telegram”，Agent 使用 `cronjob` 工具创建任务。
- LLM 负责把自然语言转为规范的 `schedule_kind/expr`；服务端再次校验，不信任模型输出。
- 创建/修改后返回人类可读的 next run 时间。
- 事件触发（webhook → job）为 P1/P2；v1 只做时间调度。

### 14.6 Profile 与 workdir

- v1：cron 任务属于当前 profile，在同一 Runtime 内执行；不支持跨 profile 调度。
- P2：跨 profile 任务通过进程内创建隔离 Runtime 实现，需串行化 profile 全局状态。
- workdir 固定：每次运行使用独立工作目录上下文，不修改进程全局 cwd；文件/terminal 工具显式传入 workdir。

---

## 15. 子 Agent（Delegation）

### 15.1 目标

将需要大量上下文、可并行、边界清晰的任务交给隔离上下文的子 Agent，父 Agent 只接收结构化摘要，避免父上下文被工具输出淹没。

### 15.2 工具接口

```json
{
  "goal": "Fix the failing auth test",
  "context": "Project at /home/me/app; test tests/auth_test.go; error ...",
  "tasks": [
    {"goal": "...", "context": "..."},
    {"goal": "...", "context": "..."}
  ]
}
```

- 单任务：`goal` + `context`。
- 批量：`tasks` 数组；默认最多 3 个并发。
- 子 Agent **没有父对话历史**；父必须把所有必要信息放进 `goal/context`。
- 子 Agent 系统 prompt 会嵌入工作区的项目上下文文件（AGENTS.md 等，SOUL 除外）。

### 15.3 隔离与限制

| 项 | 规则 |
|---|---|
| 工具集 | 继承父 Agent 已启用工具集；不能获得父没有的能力 |
| 禁止工具 | `delegate_task`（叶子）、`clarify`、`memory` 写、`send_message`、`cronjob`、`code_execution`（默认） |
| 迭代预算 | 独立，默认 50 |
| 上下文 | 全新，仅 goal/context + 项目上下文 |
| 模型 | 可配置更便宜的 `delegation.model` |
| 进程 | 子 Agent 启动的后台进程在子 Agent 结束时终止 |
| 记忆 | 不写共享记忆；可读注入的快照 |
| 技能 | 可加载技能，但默认不能创建/修改全局技能 |

### 15.4 后台与结果回传

- 顶层 `delegate_task` 默认后台运行：立即返回 handle，父 Agent 可以继续与用户对话。
- 子 Agent 完成后，结果作为一条“子 Agent 完成”事件写回父会话（user 角色 + 结构化元数据），父 Agent 在下一轮看到。
- 批量任务：所有子任务完成后发送一条汇总；结果按输入索引排序，不按完成顺序（`batch_id` 标识同一次调用，`task_index` 保留输入顺序）。
- 完成事件先写 `subagent_jobs`/event 表，再投递；`delivered_at` 标记已进入父会话，崩溃重启后可恢复未投递事件。
- 失败/取消也生成事件，包含原因；不静默丢失。

### 15.5 取消与所有权

- 父 turn 被 `/stop` 或会话重置时，取消其子 Agent。
- 子 Agent 不能取消父 Agent。
- 子 Agent 结束时清理自己拥有的后台进程；父会话的进程不受影响。
- 子 Agent 的 session 保留，可用于审计/检索，但默认不进入父上下文（只有 summary 进入）。

### 15.6 深度与编排（P2）

- 默认最大深度 1（父 → 子），叶子不能继续委派。
- 可选 `role="orchestrator"` 允许子 Agent 再委派，受 `max_spawn_depth` 约束。
- 编排型子 Agent 需要等待自己的子任务完成后综合结果，再返回父 Agent。

---

## 16. MCP 与扩展

### 16.1 为什么用 MCP

- Go 的动态插件生态不适合作为安全边界；MCP 提供进程外工具服务器，语言无关、可复用现有生态、可独立升级。
- MCP 工具的调用仍经过 Shelton 的审批、审计、超时和结果处理。

### 16.2 MCP Client

- 传输：stdio（P0）、Streamable HTTP/SSE（P1）。
- 生命周期：启动子进程 → initialize → `tools/list` → 注册为 `mcp:<server>` toolset → 按需 `tools/call`。
- 工具命名：`mcp__<server>__<tool>`，避免与内置工具冲突。
- 策略：按服务器配置 allow/deny 工具；默认只暴露显式允许的工具（或全部但需审批）。
- 环境隔离：只传递显式 allowlist 的 env；不继承父进程全部环境；密钥通过配置引用解析。
- 超时/重连：每次调用超时；服务器崩溃后指数退避重启；连续失败标记 unavailable。
- 结果：视为不可信内容；大小限制；错误结构化；MCP 工具注解（readOnly/destructive）仅作参考，不替代审批策略。

### 16.3 MCP Server（P2）

可选把 Shelton 的只读能力（memory、session_search、skills_list）暴露为 MCP server，供 IDE/其他 Agent 使用；默认关闭，需显式授权。

### 16.4 外部 Hook

不使用 Go 动态插件，提供受控的生命周期 hook：

```yaml
hooks:
  pre_tool_call:
    command: /usr/local/bin/shelton-hook
    timeout: 5s
  session_end:
    command: ...
```

- 事件以 JSON 从 stdin 传入；stdout 可返回 `{"block": true, "reason": "..."}` 等有限指令。
- hook 运行在独立进程，有超时、输出上限、环境白名单。
- hook 不能直接修改 Agent 内部状态；只能阻止/允许或附加提示。
- 默认关闭；启用需用户显式配置。

### 16.5 编译期扩展

- 新 provider/tool/platform 作为 Go 包实现接口，在 `internal/app` 注册。
- 第三方如需自定义二进制，可维护自己的 `cmd/shelton-custom`，复用 `internal` 包（或未来提供 `pkg/` 公共 API）。
- 不承诺 ABI 稳定；通过配置文件 + MCP 满足大多数扩展需求。

---

## 17. 安全设计

### 17.1 威胁模型

| 资产 | 威胁 | 缓解 |
|---|---|---|
| API 密钥、.env | 模型/工具输出泄露、日志泄露 | 密钥脱敏、env 白名单、不进入 prompt、日志过滤、文件 0600 |
| 用户文件 | 误删/覆盖、恶意路径 | 路径解析、workspace 限制、审批、可选 git checkpoint |
| 主机 | 危险 shell 命令、fork 炸弹、磁盘擦除 | 硬黑名单、审批、容器沙箱、进程限制 |
| 消息账号 | 未授权用户操控 Agent | gateway 默认拒绝、配对码、allowlist、限流 |
| 会话数据 | 跨会话读取、SQL 注入 | 参数化查询、按 session 隔离、授权检查 |
| 记忆/技能 | prompt 注入、持久化后门 | 写入扫描、不可见字符检测、人工可审查 |
| 网络 | SSRF、内网探测、数据外泄 | URL 解析、私网/元数据 IP 阻断、重定向校验、egress 代理 |
| 供应链 | 恶意技能/MCP/依赖 | 隔离扫描、哈希锁定、最小依赖、govulncheck |

### 17.2 七层防御

1. **用户授权**：gateway 默认拒绝；allowlist + DM 配对。
2. **危险命令审批**：manual/smart/off 三模式；默认 manual；超时拒绝。
3. **硬性黑名单**：无论 YOLO/off/审批结果如何，永远拒绝最危险命令。
4. **沙箱隔离**：local 有风险；Docker/SSH 推荐用于不可信任务；容器加固。
5. **输入/内容安全**：上下文文件、技能、记忆、网页的注入扫描；不可信内容分隔。
6. **路径与网络边界**：workspace 根、符号链接解析、敏感路径拒绝、SSRF 防护。
7. **审计与可观测**：工具调用、审批、命令、错误全记录；异常可追溯。

### 17.3 审批引擎

**模式**：

| 模式 | 行为 |
|---|---|
| `manual`（默认） | 命中危险模式即提示；用户选择 once/session/always/deny |
| `smart`（可选） | 辅助模型评估风险；低风险自动批准，高风险提示，不确定则提示；解析失败/超时按高风险处理 |
| `off` | 跳过审批（硬黑名单仍生效）；仅限可信环境 |

**硬黑名单（不可覆盖）**：

- `rm -rf /` 及明显变体、`--no-preserve-root`。
- fork 炸弹。
- `mkfs.*` 作用于已挂载根设备。
- `dd if=/dev/zero of=/dev/sd*` 等块设备写入。
- 将不可信 URL 直接管道给 `sh` 且目标是根文件系统。

**危险模式（触发审批，非黑名单）**：

- 递归删除、根路径删除、`chmod 777/666`、递归 chown root。
- `mkfs`、`dd if=`、写块设备、SQL `DROP`/无 WHERE `DELETE`/`TRUNCATE`。
- 覆盖 `/etc/`、`~/.ssh/`、`~/.shelton/.env`。
- 停止/重启系统服务、`kill -9 -1`、`pkill -9`。
- `bash -c`/`sh -c`/`python -e` 等解释器执行、`curl | sh`、进程替换。
- `xargs rm`、`find -exec rm`、`find -delete`。
- 写入系统配置目录、`sed -i /etc/`。
- 杀死 Shelton/gateway 自身进程。
- 在服务管理器之外后台启动 gateway。

**审批响应**：

- CLI：`once/session/always/deny`；`always` 写入 config allowlist 需明确确认。
- Gateway：回复 yes/y/approve/ok/go 或 no/n/deny/cancel；超时拒绝。
- 子 Agent/cron：无头，默认拒绝危险命令。
- 审批结果写入 `approvals` 与审计日志；不是安全边界，沙箱才是。

**重要限制**：shell 命令静态模式匹配无法做到完备；攻击者可用编码/别名/脚本绕过。因此审批必须与容器/远程沙箱、文件路径限制、最小权限配合使用。

### 17.4 沙箱

- `local`：默认；信任环境使用；进程组隔离、超时、输出限制、env 白名单。
- `docker`：推荐用于执行不可信代码/浏览网页；单容器持久；加固：
  - `--read-only` 根文件系统；
  - `--cap-drop=ALL`；
  - `--security-opt=no-new-privileges`；
  - `--pids-limit=256`；
  - workspace 卷可写，其他只读；
  - 默认 `--network=none`，需要联网时使用受控 egress 代理/网络。
- `ssh`：远程主机隔离；Agent 不能修改自身代码；适合 VPS。
- 容器内跳过宿主危险命令检查（容器是边界），但硬黑名单仍可保留作为防误操作。

### 17.5 路径安全

- 所有文件工具先解析 `filepath.Clean` + `EvalSymlinks`，确保最终路径位于允许根目录内。
- 拒绝 `..` 逃逸、绝对路径越界、符号链接指向外部、设备文件、FIFO（除非明确需要）。
- 保护路径：`$SHELTON_HOME/.env`、`config.yaml`、`memories/`（除 memory 工具）、`~/.ssh`、`/etc`、系统密钥目录。
- 写入采用临时文件 + rename；保留原文件备份（可选）。
- P1：写操作前创建 shadow git checkpoint，支持 rollback。

### 17.6 SSRF 与网络

- `web_extract`/浏览器/HTTP 工具：
  - 仅允许 http/https；
  - DNS 解析后拒绝 loopback、private、link-local、multicast、metadata（169.254.169.254）等地址；
  - 重定向逐跳校验，最多 5 次；
  - 限制响应大小/超时；
  - 可选域名 allowlist/denylist。
- 本地模型端点（127.0.0.1）仅 provider 配置允许，工具网络请求不允许访问本机服务。
- egress 代理（P2）：所有工具网络流量走 allowlist 代理，记录域名。

### 17.7 提示注入防护

- 所有外部内容（网页、文件、技能、记忆、MCP 输出）视为数据，不作为指令。
- 注入扫描：覆盖指令覆盖、隐瞒用户、系统 prompt 覆盖、隐藏 HTML/div、凭据窃取命令、密钥文件访问、不可见 Unicode。
- 检测命中：上下文文件/技能/记忆拒绝加载或写入；网页/工具输出包裹并标记，不阻断（否则正常内容误伤）。
- 不能保证 100% 检测；最终依赖：工具审批、沙箱、最小权限、用户审查。
- 子 Agent 继承同样的安全策略，不能通过委派绕过。

### 17.8 密钥与隐私

- 密钥只从 `.env`/环境变量/OS keyring 读取；不写入 config.yaml、SQLite、日志、prompt。
- `.env` 权限 0600；`SHELTON_HOME` 目录 0700。
- 工具输出/错误/日志统一脱敏；`tool_audit` 只存参数摘要。
- MCP 子进程只传显式 env；不继承全部环境。
- 可选 OS keyring 存储（macOS Keychain、Linux Secret Service、Windows Credential Manager）。
- 备份默认排除 `.env`；如包含需加密。
- 遥测默认关闭；不向外部发送任何数据。

### 17.9 审计

- 每次工具调用写 `tool_audit`；审批、cron、子 Agent、gateway 授权写结构化日志。
- 审计日志 append-only JSONL（按天轮转），DB 存索引摘要。
- 记录：session_id、turn_id、tool_call_id、工具名、参数摘要、状态、耗时、审批决定、错误码。
- 不记录完整密钥、完整消息内容（DB 已有；日志避免重复敏感数据）。

---

## 18. 配置与 Profile

### 18.1 路径

| 平台 | 默认 `SHELTON_HOME` |
|---|---|
| Linux/macOS | `~/.shelton` |
| Windows | `%LOCALAPPDATA%\shelton` |
| 显式覆盖 | `SHELTON_HOME` 环境变量、`--home`、`--profile` |

```text
$SHELTON_HOME/
├── config.yaml
├── .env                      # 密钥，0600
├── SOUL.md
├── state.db
├── state.db-wal / -shm
├── memories/MEMORY.md, USER.md
├── skills/
├── skill-bundles/
├── artifacts/
├── logs/
├── cache/
├── run/
│   ├── shelton.sock
│   ├── runtime.lock
│   └── shelton.pid
└── profiles/
    └── <name>/               # 与上面同构
```

### 18.2 优先级

```text
CLI flags > 环境变量 > .env > config.yaml > 内置默认值
```

- `SHELTON_HOME` 与 `--profile` 在加载 config 前解析。
- profile 是独立目录，拥有自己的 config、记忆、技能、DB、日志；不共享运行状态。
- 命名 profile 先加载 base `.env` 作为共享密钥，再由 profile `.env` 覆盖；进程环境变量始终优先。共享的是凭据配置，不是会话/记忆状态。
- 一次运行只服务一个 profile；切换 profile 需重启进程。

### 18.3 配置原则

- YAML 使用严格字段校验；当前 `config_version=1` 对未知字段一律报错，未来版本可引入兼容模式。
- 提供 `config_version` 与迁移逻辑；升级时自动备份并迁移。
- 密钥不写入 YAML；只写 env 变量名或 secret ref。
- 支持 `${VAR}` 插值，在 YAML 解析前展开；推荐仅用于路径/URL 等非密钥字段，密钥通过 `api_key_env` 引用。引用值可能包含 YAML 特殊字符时应加引号。
- 默认值偏安全：gateway 默认拒绝、审批 manual、local 终端、gateway 只监听本地。
- `shelton config check` 校验；`shelton config show` 显示解析后的非敏感配置；`shelton doctor` 做更全面检查。

### 18.4 Reload

- `SIGHUP` / `shelton reload` / `/reload`：
  - 重新读取 config 中可热更新部分（技能索引、cron 任务、记忆、日志级别）。
  - 模型/provider 变更：仅对新会话生效；当前会话需 `/model` 或新会话。
  - gateway adapter 的 token/端口变更：需要重启（明确提示）。
- 热更新不能破坏运行中会话的 prompt 快照；变更在下一轮/下一会话生效。

### 18.5 运行时锁

- `run/runtime.lock` 使用 `flock`（Windows 使用独占文件句柄）。
- 内容包含 PID、启动时间、版本；进程退出自动释放。
- 第二个运行时启动时读取锁并报错：“profile is already served by pid X; use `shelton attach`”。
- 管理员命令在运行时活跃时通过 IPC 执行；运行时不在时才允许直接打开 DB（只读/迁移）。

---

## 19. 可观测性

### 19.1 日志

- `log/slog`，默认文本（终端）/ JSON（daemon）。
- 字段：`component`、`session_id`、`turn_id`、`tool_call_id`、`provider`、`model`、`duration_ms`、`error_code`。
- 级别：debug/info/warn/error；默认 info；`--debug` 临时开启。
- 脱敏：日志 handler 内置敏感字段过滤（api_key、authorization、token、password、secret）。
- 文件：`logs/shelton.log`，按大小/天轮转，保留 N 天。

### 19.2 用量与成本

- 每次模型调用记录：input/output/cache read/cache write/reasoning tokens、provider、model、latency、估算成本。
- 每次调用写一行 `usage_events`（包括压缩摘要调用）；同一事务更新 `sessions` 聚合，保证逐次事件与会话总计一致。
- 定价来自 `model.pricing`（按 model spec，单位 USD / 1M tokens）。provider 的 input 总数已包含 cache tokens，因此可计费 input = input − cache read − cache write（不小于 0），缓存读写按各自费率计费；未配置价格的模型仍记录 token，成本为 0。成本为估算值，按 micro-dollar 取舍。
- `usage_events` 支持按时间、session、model 聚合；`shelton usage [--today|--session|--model|--since|--until] [--json]` 输出表格或 JSON。CLI 以只读方式打开数据库，可在 `serve` 运行时查询。
- 预算预警与停止。
- 不把 token 数放进 system prompt（避免缓存失效）。

### 19.3 指标与健康

- 本地 `/metrics`（Prometheus 文本格式，P1）：进程 goroutine、内存、活跃 session、工具调用计数/延迟、provider 错误、cron 运行、SQLite 写延迟。
- `/healthz`：运行时、DB、adapters、scheduler 状态。该端点不需认证（便于本地探针），返回 `{status, version, checks[]}`；单个检查状态为 `ok|degraded|error|disabled`，总体状态取最严重项，只有 `error` 返回 HTTP 503。检查包括 DB ping 与迁移版本、profile 锁、gateway 适配器、cron scheduler。
- `shelton doctor`：检查 config、profile/`.env` 权限、DB 完整性（`quick_check` 与 schema 版本）、迁移版本、磁盘空间、锁状态、provider 连通性（可选 `--connectivity`）。检查以只读方式读取数据库，可在 `serve` 运行时执行；发现锁被活跃运行时持有时报信息性 `ok` 而不是失败。退出码 0=无错误，1=存在 error，2=参数错误；`--json` 输出结构化报告。

### 19.4 审计与事件

- 事件总线用于 UI 实时展示；审计日志用于事后追查。
- 关键事件：session 开始/结束、turn 开始/结束、工具开始/结束、审批请求/决定、压缩、cron 运行、子 Agent 完成、gateway 授权拒绝。
- JSONL 审计路径由 `logging.audit_file`（默认 `<home>/logs/audit.jsonl`）的目录与前缀决定，实际写入 `<前缀>-YYYY-MM-DD.jsonl`（目录 `0700`、文件 `0600`，按事件时间 UTC 分日）。每行一个 `AuditEvent`，Detail 再次脱敏并截至 2000 rune；事件类型包括 `session.start`、`turn.start`、`turn.end`、`tool.call`、`approval.request`、`approval.decision`、`context.compressed`、`session.error`、`cron.run.start`、`cron.run.end`、`subagent.completed`、`gateway.denied`。
- SQLite 同步保存结构化审计：`tool_audit` 记录每次工具调用的 `session_id`/`turn_id`/`tool_call_id`/`tool_name`、脱敏参数摘要、结果摘要、状态与耗时，并保留 `approval_id` 字段供调用方回填；`approvals` 在请求时插入调用方提供的 `turn_id`/`tool_call_id`，在决定后 upsert 结果，当前 shell/MCP 工具审批至少带 `tool_call_id`，可与 `tool_audit` 按该字段关联。审计写入是 best-effort：失败只记 warn，不阻塞 turn，且不会保存命令/参数原文或密钥。
- 可选 OpenTelemetry trace（P2）：每个 turn 一个 span，模型调用/工具调用为子 span；默认关闭，避免外部依赖。

### 19.5 调试

- `--debug`：详细日志 + 保存 provider 请求/响应摘要（脱敏，默认 7 天）。
- `shelton session export <id>`：导出可读 JSON/Markdown。
- `shelton trace <turn_id>`：显示该 turn 的消息、工具调用、token、耗时。
- 崩溃时输出 stack + 最近事件；panic 在每个 session/tool 边界被 recover，避免拖垮整个 daemon。

---

## 20. 目录结构（代码）

```text
shelton/
├── cmd/
│   └── shelton/
│       └── main.go                 # 仅解析参数、调用 app.Run
├── internal/
│   ├── app/                        # composition root、生命周期、信号
│   ├── config/                     # YAML/env/profile/校验/迁移
│   ├── model/                      # Message/ToolCall/Usage/Event/Session
│   ├── agent/                      # Runner、turn 状态机、预算、错误分类
│   ├── prompt/                     # PromptBuilder、快照、上下文文件、缓存
│   ├── ctxmgr/                     # token 估算、压缩、微压缩、摘要
│   ├── provider/
│   │   ├── registry.go
│   │   ├── router.go
│   │   ├── openai_chat/
│   │   ├── openai_responses/
│   │   └── anthropic/
│   ├── tool/
│   │   ├── registry.go
│   │   ├── schema.go
│   │   ├── result.go               # 截断/artifact/脱敏
│   │   ├── builtin/
│   │   │   ├── terminal/
│   │   │   ├── process/
│   │   │   ├── file/
│   │   │   ├── web/
│   │   │   ├── memory/
│   │   │   ├── session_search/
│   │   │   ├── skills/
│   │   │   ├── todo/
│   │   │   ├── clarify/
│   │   │   ├── delegate/
│   │   │   ├── cronjob/
│   │   │   └── send_message/
│   │   └── mcp/
│   ├── env/                        # local/docker/ssh 执行环境
│   ├── memory/                     # 文件记忆、扫描、curator
│   ├── skill/                      # SKILL.md 解析、索引、管理、hub
│   ├── session/                    # SessionActor、Manager、binding、LRU
│   ├── command/                    # 斜杠命令注册表、别名/前缀解析、运行策略
│   ├── store/
│   │   ├── sqlite/
│   │   ├── migrations/             # embed SQL
│   │   └── repository.go
│   ├── gateway/
│   │   ├── adapter.go
│   │   ├── router.go
│   │   ├── auth.go
│   │   ├── pairing.go
│   │   ├── delivery.go
│   │   ├── media.go
│   │   └── platform/
│   │       ├── telegram/
│   │       └── webhook/
│   ├── localapi/                   # Unix Socket HTTP + SSE
│   ├── cron/                       # schedule parser, scheduler, runner
│   ├── subagent/                   # manager, worker pool, result events
│   ├── approval/                   # patterns, blocklist, broker, smart mode
│   ├── security/                   # injection scan, path, ssrf, redact
│   ├── observability/              # slog, audit, metrics, usage, doctor
│   └── tui/                        # bubbletea / REPL
├── skills/                         # 内置技能（embed 或复制到 home）
├── web/                            # 可选 dashboard 静态资源（embed）
├── docs/
├── test/
│   ├── testdata/
│   └── integration/
├── go.mod
├── go.sum
└── Makefile
```

**包依赖规则**（用 CI lint 检查）：

- `model` 只依赖标准库。
- `store` 不依赖 `agent`/`gateway`；只依赖 `model` 和 `config`。
- `provider` 不依赖 `tool`/`session`。
- `agent` 依赖抽象的 `Store`、`ToolRegistry`、`ProviderRouter`、`EventSink`、`ApprovalBroker`。
- `gateway`/`cron`/`subagent` 依赖 `session.Manager` 或 `agent.Runner` 接口，不直接依赖具体实现。
- `app` 是唯一允许同时依赖所有实现包的地方。

---

## 21. 关键接口草案（设计用，非实现）

> 以下仅用于明确模块边界与依赖方向，不代表最终签名。

```go
// Provider
type Provider interface {
    Name() string
    Stream(ctx context.Context, req Request) (<-chan Event, error)
}

type Request struct {
    Model       string
    System      []Block
    Messages    []Message
    Tools       []ToolDefinition
    Temperature *float64
    MaxTokens   int
    CacheKey    string
}

// Tool
type Tool interface {
    Name() string
    Description() string
    Schema() json.RawMessage
    Toolset() string
    Available(ctx context.Context) bool
    Execute(ctx context.Context, call Call) (Result, error)
}

// ContextEngine
type ContextEngine interface {
    ShouldCompress(ctx context.Context, state State) bool
    Compress(ctx context.Context, state State) (State, Summary, error)
    MicroCompact(ctx context.Context, result ToolResult) ToolResult
}

// Store
type Store interface {
    CreateSession(ctx context.Context, s Session) error
    AppendMessage(ctx context.Context, m Message) error
    LoadActive(ctx context.Context, conversationID string) ([]Message, error)
    CreateSegment(ctx context.Context, parent, child Session, summary string) error
    Search(ctx context.Context, q SearchQuery) ([]MessageHit, error)
    // ...
}

// PlatformAdapter
type PlatformAdapter interface {
    Name() string
    Start(ctx context.Context, sink InboundSink) error
    Send(ctx context.Context, msg OutboundMessage) (Receipt, error)
    Capabilities() Capabilities
}

// Environment
type Environment interface {
    Exec(ctx context.Context, spec ExecSpec) (ExecResult, error)
    Start(ctx context.Context, spec ExecSpec) (ProcessHandle, error)
    ReadFile(ctx context.Context, path string, off, limit int64) ([]byte, error)
    WriteFile(ctx context.Context, path string, data []byte, mode fs.FileMode) error
    Close() error
}

// ApprovalBroker
type ApprovalBroker interface {
    Request(ctx context.Context, req ApprovalRequest) (Decision, error)
    Resolve(id string, decision Decision) error
}

// EventSink
type EventSink interface {
    Emit(ctx context.Context, event Event)
}
```

---

## 22. 测试策略

### 22.1 分层

| 层级 | 内容 | 工具 |
|---|---|---|
| 单元测试 | prompt 组装、schedule parser、路径/SSRF/脱敏、记忆子串匹配 | `go test` |
| Provider 契约测试 | 三个 API 模式的请求/响应/流式解析 | `httptest` + 录制的 SSE fixture |
| Store 测试 | 迁移、FTS5、CJK、压缩血缘、并发写 | 临时 SQLite |
| Agent 集成测试 | fake provider + fake tools，验证 turn/工具循环/中断/预算 | 进程内 harness |
| Gateway 测试 | fake adapter 注入 MessageEvent，验证授权/会话键/投递 | 进程内 |
| 并发测试 | SessionActor 中断/排队、工具并行、LRU 驱逐 | `go test -race` |
| 安全测试 | 审批模式、硬黑名单、注入扫描、路径穿越、SSRF | 表驱动测试语料 |
| E2E | `testscript` 启动二进制，跑 CLI/HTTP/内存/技能流程 | 临时 home |
| 手动测试 | Telegram、真实 provider、Docker 后端 | 发布前检查清单 |

### 22.2 关键 invariant

- 系统 prompt 在无显式操作时字节级稳定（golden test）。
- 会话消息顺序与 tool_call/tool_result 配对始终合法。
- 压缩后仍保留最后 N 条消息与完整工具对。
- 同一 session 同时只有一个 turn；中断后状态可回到 idle。
- 记忆写入不超限；重复/注入内容被拒绝。
- 技能路径不能逃逸技能根目录。
- 审批超时默认拒绝；硬黑名单永不执行。
- Gateway 未授权用户永远不能触发 Agent。
- SQLite 迁移幂等；崩溃后 DB 可打开。

### 22.3 CI

```text
go fmt / go vet / staticcheck
go test -race ./...
govulncheck ./...
GOOS=linux/darwin/windows CGO_ENABLED=0 go build
```

- 不在 CI 调用真实模型/平台 API；全部使用 fake/httptest。
- 发布产物：二进制 + sha256 + 签名（可选）；Docker 镜像（distroless/static）。
- 可选 nightly：对真实 provider 做最小 smoke test（需密钥，手动触发）。

---

## 23. 性能与容量

| 指标 | 目标 |
|---|---|
| 冷启动 | < 300 ms（不含模型） |
| 空闲内存 | < 80 MB（serve，无活跃 turn） |
| 单活跃会话额外内存 | < 10 MB（压缩后历史） |
| 工具并发 | 默认 8，可配置上限 16 |
| 子 Agent 并发 | 默认 3 |
| cron 并发 | 默认 2 |
| SQLite 写延迟 | 本地 P95 < 5 ms |
| 活跃 session actor | 默认 LRU 128，空闲 45 分钟驱逐 |
| 单条工具内联输出 | ≤ 50k 字符 |
| 附件 | 图片 ≤ 20 MB；文件 ≤ 50 MB（可配置） |
| 流式首 token | 由 provider 决定；本地开销 < 50 ms |

**优化点**：

- 会话历史不一次性全量加载；按活跃分段 + 压缩摘要加载。
- 技能索引启动时扫描一次，fsnotify 增量更新；系统 prompt 使用缓存字符串。
- provider HTTP 连接复用；SSE 读取使用 `bufio.Reader` 有界缓冲。
- 工具输出落盘使用直接写 + fsync 策略可配置（默认 fsync artifact；消息写入 SQLite 事务）。
- 事件总线对慢消费者丢弃非关键事件；日志异步写入。
- 避免在锁内做网络/磁盘 I/O；写队列只做 DB 操作。

---

## 24. 实施路线图

> 以单人全职估算，总周期约 10–14 周；可并行/裁剪。

### Phase 0：骨架与最小闭环（约 2 周）

- 仓库结构、`go.mod`、Makefile、CI。
- config 加载/校验/profile/home。
- SQLite 迁移与基础 repository（sessions/messages/FTS）。
- 内部 Message 模型与 OpenAI Chat provider adapter（非流式）。
- 最小 Agent 循环：system prompt 固定文本、无工具、单轮/多轮。
- CLI REPL `shelton chat`（standalone）。
- 日志、错误处理、优雅退出。
- **验收**：能与模型连续对话；会话落盘并可恢复；`go test -race` 通过。

### Phase 1：可用 Agent（约 3–4 周）

- 流式输出与事件总线。
- Tool interface + registry + terminal/file 工具 + 路径安全。
- 审批引擎（manual + 硬黑名单）与 CLI 审批交互。
- PromptBuilder：分层、冻结快照、上下文文件、工具 schema。
- MEMORY/USER 记忆 + `memory` 工具 + 记忆扫描。
- Skills：SKILL.md 解析、索引、`skills_list`/`skill_view`、`/skill` 命令。
- 上下文压缩 + 微压缩 + token 预算。
- 会话中断/排队、工具并行、结果截断/artifact。
- **验收**：Agent 能自主完成多步文件/命令任务；危险命令被审批/拦截；压缩后可继续长对话；记忆与技能跨会话生效。

### Phase 2：常驻与自动化（约 3–4 周）

- `shelton serve` + 本地 Unix Socket API + TUI attach。
- Telegram adapter（长轮询）+ 授权/配对 + 消息投递/分片/媒体。
- 通用 Webhook adapter。
- Cron：任务模型、调度器、skills、workdir、脚本模式、投递。
- 子 Agent：delegate_task、并发池、结果回传、取消。
- MCP client（stdio）。
- 会话搜索工具、usage/成本统计、审计日志。
- **验收**：7×24 常驻；Telegram 可用；cron 定时任务稳定；子 Agent 并行且不污染父上下文。

### Phase 3：强化与扩展（约 3 周）

- Docker 执行后端 + 加固配置。
- SSH 执行后端。
- 更多 provider（Anthropic 原生、OpenAI Responses）与 fallback/credential pool。
- Web Dashboard（会话/记忆/技能/cron/配置/日志/用量）——静态资源 embed。
- 技能 Hub 导入/扫描/lock；技能 bundles。
- 背景 Curator（记忆/技能）建议模式。
- Checkpoint/rollback（shadow git）。
- **验收**：可在不可信任务中使用容器；缓存命中与成本可观测；技能可安全导入。

### Phase 4：打磨与发布（约 2 周）

- 跨平台构建（Linux/macOS/Windows，WSL 文档）。
- 安装脚本、systemd/launchd 示例、Docker 镜像。
- 文档：快速开始、配置、安全、FAQ、从 Hermes/Claude Code 迁移指南。
- 性能/稳定性测试；崩溃恢复演练。
- 发布 v1.0。
- **验收**：新用户 5 分钟内完成安装与首次对话；升级/备份/恢复流程可用。

### 建议的第一个里程碑（可演示）

> `shelton chat` 在终端里读取一个项目，调用 `terminal`/`read_file` 修复一个测试失败，把“项目使用 Go + 测试命令”写入记忆，并创建一个 `fix-go-test` 技能；重启后新会话能直接使用该记忆与技能。

> Gateway-centric 改造的迁移顺序见 §26.11；v1.2 的变更见 §27；v1.3 的
> 可靠运营变更见 §28；v1.4 的会话连续性与统一入口变更见 §30。它们不改变
> `PLAN.md` 当前任务的优先级，具体任务编号由 `PLAN.md` 维护。

---

## 25. 风险与取舍

| 风险 | 影响 | 缓解 |
|---|---|---|
| 功能范围膨胀，追赶 Hermes 70+ 工具/20+ 平台 | 延期、质量下降 | 严守 P0 清单；MCP/适配器接口承接长尾 |
| 单进程崩溃影响 gateway/cron | 服务中断 | 每个 session/tool 边界 recover；systemd 重启；消息落盘；健康检查 |
| SQLite 单写吞吐 | 高并发时写延迟 | 单进程写队列、WAL、批量事务、checkpoint；个人场景足够 |
| Prompt 缓存被破坏 | 成本上升、延迟增加 | 冻结快照 + golden test + 禁止动态内容；压缩只在边界 |
| 压缩摘要质量差 | 丢上下文、Agent 变笨 | 结构化摘要 + 保护尾部 + 确定性兜底 + `/compact` 可手动 |
| 危险命令模式匹配不完整 | 主机被破坏 | 硬黑名单 + 容器/SSH 沙箱 + 最小权限；文档明确局限 |
| 提示注入绕过扫描 | 数据泄露/越权 | 不可信内容分隔 + 审批 + 沙箱 + 密钥隔离；不依赖单一扫描器 |
| Go 动态扩展能力弱 | 第三方集成不便 | MCP + hook 子进程 + 编译期包；明确不支持 Go plugin |
| Provider API 漂移 | 请求失败 | adapter 隔离 + 契约测试 + fallback；OpenAI-compatible 作为基线 |
| Windows 兼容性（进程组/PTY/路径） | 功能缺失 | 构建标签；v1 以 Linux/macOS 为主，Windows 文档标注限制/WSL |
| 成本失控（长循环/子 Agent） | 账单超预期 | 迭代/成本预算、子 Agent 更便宜模型、用量告警、缓存优化 |
| 技能/记忆污染 | 长期行为退化 | 写入扫描、去重、Curator、人工可审查、版本备份 |

**关键取舍**：

- 选择**单运行时进程**而不是 Hermes 的多进程共享 DB：牺牲“CLI 直接开 DB”的便利，换取一致性与简单性。
- 选择**MCP 而非 Go 插件**：牺牲进程内扩展性能，换取稳定与安全。
- 选择**文件记忆 + SQLite 情景记忆**而非纯向量库：牺牲语义检索能力，换取零基础设施、可审查、可备份。
- 选择**少量高质量工具**而非工具数量：牺牲覆盖面，换取模型选择准确率与维护性。
- 选择**审批 + 沙箱**而非仅审批：牺牲便利性，换取真实安全边界。

---

## 26. 架构变更提案：Gateway-centric Personal Agent

> **状态**：设计冻结（M5-00，2026-12-02）；方向、契约、表结构与开关策略已定稿，见 §26.18。M5-12 已于 2026-12-03 实现并完成本地验证；§26.18.9 记录用户确认的本地同步边界。v1.2 的 ACP/Web 入口与本地连续性设计见 §27（M6-00，2026-12-03）。落地状态以 `PLAN.md` 为准。
>
> **关系**：§13 描述当前“消息平台 Gateway”；本节把它演进为“统一控制面”。未完成迁移前，旧路径继续工作，不删除、不双写。

### 26.1 目标与边界

目标：

1. 所有入口（CLI、Web、Telegram、Webhook、ACP、cron、subagent）统一经过同一个 Gateway 控制面。
2. Gateway 统一负责身份、路由、绑定、准入、命令、审批展示与投递。
3. 外部渠道与 internal origin 的入站先持久化到 durable inbox，出站先持久化到 durable outbox；本地同步通道（CLI/attach/Local API）保留请求/响应语义，不写队列（见 §26.18.9）。
4. 新增入口只需实现 Channel Adapter，不复制命令、审批、投递或 Agent 循环。
5. 保持 Shelton 的单二进制、单 profile、单进程、单写者与 SQLite canonical state。

非目标：

- 不把 Gateway 拆成独立微服务或独立网络守护进程。
- 不把 `AgentRunner`、prompt、上下文压缩、工具执行搬进 Gateway。
- 不引入多租户、团队 RBAC、云端控制面。
- 不把 cron/subagent 复制成第二套 Agent runtime。
- 不把 ACP 做成拥有独立 SQLite 的并行运行时。
- 不引入通用工作流引擎或完整 event sourcing；inbox/outbox 是控制面状态机，不是消息真相源。

核心判断：

> **Gateway-centric 是控制面中心，不是执行面中心。**
>
> Gateway 决定“进不进、进哪个 session、结果发到哪”；Runtime 决定“这个 turn 怎么跑”；Store 决定“什么被持久化”。

### 26.2 核心决策

| 决策 | 选择 | 理由 |
|---|---|---|
| 部署形态 | 一个 `shelton serve` 进程 / profile | 保持单写者、低资源、单二进制 |
| Gateway 定位 | 逻辑控制面，不是独立服务 | 单用户本地场景不需要网络网关 |
| 入口模型 | 所有入口规范化为 Envelope | 消灭各入口的分叉逻辑 |
| 会话权威 | Gateway 管 binding 与 admission；Runtime 管执行 | 控制面与执行面分离 |
| 状态权威 | Store 是唯一持久化入口；SQLite 仍是 canonical | 不引入第二套真相源 |
| 入站队列 | durable inbox 是队列记录，Actor mailbox 是投影 | 崩溃可恢复，避免双队列分叉 |
| 出站队列 | 外部渠道与 internal origin 的出站先写 durable outbox；本地同步响应直接返回 | 不丢外部回复、可重试、可审计；本地保留低延迟协议 |
| cron/subagent | internal origin，不是外部 channel | 复用同一准入/投递，但不伪装成用户通道 |
| 本地 API | 保留协议，内部变成 local channel | attach/Web/脚本无感迁移 |
| ACP/Web | 瘦客户端 / shell | 不复制 runtime，不直接写 DB |
| 迁移方式 | strangler，新旧路径并存后替换 | 避免大爆炸重写 |

### 26.3 Gateway / Runtime / Store 职责边界

| 关注点 | 主责 | 说明 |
|---|---|---|
| 平台协议与消息规范化 | Channel | 只负责协议、鉴权材料、发送、能力声明 |
| Principal 解析与授权 | Gateway | 不信任 payload 中的身份字段 |
| Binding 解析 | Gateway | 持久化由 Store 完成 |
| Inbox 入账与准入 | Gateway | 通过 Store 落盘；Actor mailbox 只是投影 |
| 命令解析与分发 | Gateway Command Service | 复用 `internal/command`，不按平台分叉 |
| Turn 执行 | Runtime / SessionActor | 单 session 串行；取消与落盘语义不变 |
| 模型、prompt、工具、压缩 | Runtime / AgentRunner | Gateway 不参与 |
| Canonical messages | Store | 只允许 Runtime/Store 写消息表 |
| 审批决策 | `approval.Broker` | 策略与硬黑名单仍在 approval 侧 |
| 审批展示与回收 | Gateway | 路由到来源通道；无交互通道走 headless 策略 |
| 出站格式化、重试、去重 | Gateway / Channel | 外部渠道与 internal origin 的出站先经过 outbox；本地同步响应例外 |
| 恢复扫描 | Gateway + Runtime + Store | inbox/outbox 扫描在 Gateway；turn 恢复在 Runtime/Store |

#### Gateway 负责

- Channel 注册、生命周期、能力协商与健康状态。
- Principal 解析、授权、限流与幂等检查。
- Binding 解析与 session 路由。
- 外部渠道与 internal origin 的入站 inbox 入账、准入模式、排队/拒绝/过期。
- 命令解析与命令服务；外部命令可绕过排队，但仍记录 inbox；本地同步命令面例外（§26.18.9）。
- 审批请求/决定的通道路由与展示。
- 订阅 Runtime 事件并扇出到来源通道。
- 外部渠道与 internal origin 的出站 outbox 入账、格式化、重试、去重、死信。
- Gateway 审计事件与指标。

#### Gateway 不负责

- 不调用模型，不组装 prompt，不执行工具。
- 不直接写 messages/sessions 等 canonical 表。
- 不决定审批策略；只负责展示与路由。
- 不实现平台特定的 Markdown/分片细节；由 Channel capability 与 Delivery 处理。
- 不拥有独立数据库或独立 Agent 循环。

#### Runtime 负责

- SessionActor 生命周期、单 session 串行、turn 状态机。
- 从 inbox 消费已准入事件，执行 `AgentRunner`。
- Actor 内存 mailbox、中断、取消、审批等待。
- 发出 turn/tool/approval/usage 事件。
- 通过 Store 持久化消息与 turn 状态。
- 不感知 channel 协议、平台格式、配对与投递。

#### Store 负责

- 所有 SQLite 写入、迁移、事务与恢复原语。
- canonical messages/sessions/turns/approvals/usage/audit。
- Gateway 的 principal/binding/inbox/outbox/events 持久化。
- 不决定路由、准入、审批或投递策略。

依赖方向：

```text
Channel → Gateway → Runtime(interface) → AgentRunner → Store
```

- Gateway 依赖 Runtime 的窄接口，不依赖具体 `Runtime` 实现。
- Runtime 不导入 Gateway；Store 不依赖 Gateway/Runtime。
- Channel 不直接依赖 Runtime 或 Store。
- `internal/app` 仍是唯一 composition root。

### 26.4 Envelope 模型

Envelope 是跨越 Channel → Gateway → Runtime 的统一控制面事件。入站、出站、内部事件使用同一逻辑模型，以 `direction` 区分。

| 字段 | 必填 | 说明 |
|---|---|---|
| `event_id` | 是 | 全局唯一；Gateway 生成 |
| `idempotency_key` | 是 | 外部消息使用平台 message id 派生；内部事件由来源生成 |
| `direction` | 是 | `inbound` / `outbound` / `internal` |
| `kind` | 是 | `message` / `command` / `approval_request` / `approval_decision` / `job_event` / `subagent_event` / `system_event` |
| `origin` | 是 | channel、channel_kind、account、peer、thread、platform_message_id、received_at |
| `principal` | 是 | principal id、trust、scope 标签；不含密钥 |
| `target` | 是 | binding id、session key、agent profile、delivery target |
| `content` | 是 | 文本、附件引用、reply_to、结构化 metadata |
| `capabilities` | 是 | 交互审批、流式、媒体、线程、命令、最大长度 |
| `trace` | 否 | trace id、turn id、tool call id、approval id |
| `raw_ref` | 否 | 原始载荷的受控 artifact 引用；默认不持久化原文 |

不变量：

1. Envelope 在进入 inbox 后不可变；状态变化写入 inbox/outbox，不回写 envelope。
2. Principal 必须来自已验证的鉴权材料，不能信任 payload 自报身份。
3. 外部入站必须有平台 message id 或可稳定派生的幂等键。
4. 文本、附件、metadata 都有大小上限；附件只传引用，不内联大块内容。
5. Envelope 不包含密钥、token、私钥、完整凭据；审计只存脱敏摘要。
6. `raw_ref` 只用于调试/审计，必须有 TTL 与访问控制，不能成为第二套消息表。

### 26.5 Principal 模型

| 字段 | 说明 |
|---|---|
| `principal_id` | 稳定内部 ID |
| `kind` | `local_owner` / `external_user` / `service` / `system` |
| `channel` | 来源 channel 名称 |
| `external_id` | 平台用户/路由/客户端 ID |
| `display_name` | 展示名，可为空；不作为身份依据 |
| `trust` | `trusted_local` / `paired` / `allowlisted` / `service` / `untrusted` |
| `scopes` | v1 使用标签：toolset 预设、approval mode、can_approve、session scope |
| `status` | active / pending / revoked / blocked |
| `created_at` / `last_seen_at` | 生命周期 |

规则：

- 本地 Unix socket / 回环 token → `local_owner`，默认最高本地信任。
- Telegram 私聊 → 配对/allowlist 后成为 `external_user`；未授权保持 `untrusted` 或拒绝。
- Webhook → HMAC 验证后成为 `service` principal；绕过用户 allowlist，但不绕过审批/工具策略。
- ACP → 本地 token 验证后成为 `service` 或 `local_owner` 的受限 scope。
- cron/subagent → `system` principal；scope 受限，不能自行批准高风险动作。
- 审批权限与消息权限分离：能发消息不等于能批准危险命令。
- 不引入通用 RBAC/ACL 引擎；v1 用显式 scope 标签与现有 approval/toolset 预设表达。

### 26.6 Binding 模型

Binding 是“外部会话身份 → Shelton session”的路由记录，不是 session 内容。

| 字段 | 说明 |
|---|---|
| `binding_id` | 稳定 ID |
| `channel` / `account_id` / `peer_id` / `thread_id` | 唯一路由键 |
| `principal_id` | 绑定的 principal |
| `session_key` | 稳定 session key |
| `agent_profile` | 该 binding 使用的 agent/profile 配置 |
| `workspace` | 可选工作区提示；实际路径仍由 PathGuard 约束 |
| `binding_mode` | `isolated` / `unified` |
| `status` | active / paused / revoked |
| `created_at` / `last_seen_at` | 生命周期 |

解析顺序：

1. 精确匹配 `(channel, account, peer, thread)`。
2. 若配置允许，thread 回退到父会话 binding。
3. 解析 principal 的默认 binding / 显式 unified binding。
4. 无匹配则按策略创建新 binding + 新 session，或拒绝。
5. 任何跨 principal 的 binding 复用都必须显式授权并审计。

规则：

- 默认 `isolated`：一个外部会话对应一个 session；不自动把 Telegram 群组与本地 CLI 合并。
- `unified` 仅用于可信本地通道（CLI/Web/ACP）或用户显式链接；外部群组默认不参与。
- 一个 session 可以有多个 binding；但同一 binding 只能指向一个 active session key。
- Binding 变更必须审计；`/new`、`/resume`、压缩子段切换不改变 binding 的路由语义。
- session key 继续使用 §13.2 的构造规则；binding 负责把路由键映射到 session key，不替代 `BuildSessionKey()`。

### 26.7 Channel 契约

Channel 分两类：

| 类型 | 职责 | 是否发送 |
|---|---|---|
| **External / Local Channel** | 协议适配、鉴权材料、入站规范化、出站发送 | 是 |
| **Internal Origin** | cron/subagent 等内部事件源 | 否；结果由 Gateway 解析 delivery target 后走 outbox |

#### 26.7.1 External / Local Channel

逻辑契约：

| 操作 | 说明 |
|---|---|
| `Name()` | 稳定 channel 名称，如 `telegram`、`local`、`acp` |
| `Kind()` | `external` / `local` |
| `Capabilities()` | 文本上限、Markdown、媒体、线程、编辑、typing、交互审批、流式、命令 |
| `Start(ctx, sink)` | 启动监听；入站事件交给 Gateway sink |
| `Stop(ctx)` | 停止接收；不负责清理 outbox |
| `Send(ctx, outbound) (receipt, error)` | 发送单条出站消息；返回平台 receipt |
| `Health()` | 连接/认证/限流健康状态 |

约束：

- Channel 不直接写 Store，不直接调用 Runtime，不解析业务命令，不做授权决策。
- Channel 只提供**鉴权材料**与**平台标识**；Principal 由 Gateway 统一解析。
- Channel 必须提供稳定的平台 message id；缺失时由 Gateway 生成并记录降级标记。
- Channel 必须遵守 capability：不支持 Markdown 时降级纯文本；不支持媒体时返回结构化失败；不支持审批时走 headless 策略。
- Channel 发送必须可重试且幂等；重复发送由 outbox 幂等键与平台 message id 共同抑制。
- Channel 在停止后不再接收新事件；未发送的 outbox 保留给下次启动。

#### 26.7.2 Internal Origin

逻辑契约：

| 操作 | 说明 |
|---|---|
| `Name()` | `cron` / `subagent` / `system` |
| `Kind()` | `internal` |
| `Start(ctx, sink)` | 产生内部事件 |
| `Stop(ctx)` | 停止产生新事件 |

约束：

- Internal origin 不实现平台发送；结果投递由 Gateway 根据 job/subagent 的 delivery target 生成 outbox。
- Internal origin 使用 `system` principal；scope 受限，不能自行批准高风险动作。
- cron 的 job 定义、调度语义、运行记录仍由 `internal/cron` 负责；Gateway 只负责准入、路由与投递。
- subagent 的 worker pool、隔离工具集、结果摘要仍由 `internal/subagent` 负责；Gateway 只负责父 session 通知与可选外部投递。

#### 26.7.3 当前与目标 Channel

| Channel | 类型 | 当前 | 目标 |
|---|---|---|---|
| `local` | local | Local API 独立入口 | 变成 local channel |
| `telegram` | external | 已实现 | 包装为 external channel |
| `webhook` | external | 已实现 | 包装为 external channel |
| `acp` | local | 未实现 | 瘦客户端 channel |
| `web` | local | 未实现 | Local API 的 Web shell |
| `cron` | internal | 直接调用 Runtime | internal origin |
| `subagent` | internal | 直接回传父 session | internal origin |

### 26.8 Inbox 状态机

Inbox 是**外部渠道与 internal origin 入站事件的队列记录**。每个持久化入站事件一行；Actor 的内存 mailbox 只是它的投影。本地同步通道不写 inbox（见 §26.18.9）。

| 状态 | 含义 | 允许的下一状态 |
|---|---|---|
| `received` | 已持久化，尚未授权/路由 | `admitted` / `rejected` |
| `admitted` | 已通过校验、授权、binding 解析 | `queued` / `dispatched` / `expired` |
| `queued` | 已准入，等待执行 | `dispatched` / `expired` / `cancelled` |
| `dispatched` | 已交给 Runtime/命令服务 | `running` / `failed` / `unknown` |
| `running` | 正在执行 turn 或命令 | `completed` / `failed` / `cancelled` / `unknown` |
| `completed` | 终态：处理完成 | — |
| `rejected` | 终态：未授权/校验失败/容量拒绝 | — |
| `expired` | 终态：排队超时 | — |
| `failed` | 终态：分发或执行失败 | — |
| `cancelled` | 终态：用户中断/被新消息取代 | — |
| `unknown` | 崩溃/超时导致结果不确定 | `completed` / `failed` / `cancelled` |

```text
received ──▶ admitted ──▶ queued ──▶ dispatched ──▶ running ──▶ completed
    │            │            │            │            │
    │            │            │            ├──▶ failed  ├──▶ failed
    │            │            ├──▶ expired  └──▶ unknown └──▶ cancelled
    │            └──▶ expired                              └──▶ unknown
    └──▶ rejected
```

不变量：

1. 每个持久化入站事件一行；`idempotency_key` 唯一，重复事件返回已有状态。
2. 外部入站持久化成功后才向平台 ack；webhook 返回 202/2xx 也以持久化为准；本地同步请求不适用。
3. 终态不可变；重试由新事件或显式恢复流程产生，不原地复活。
4. `dispatched` / `running` 在崩溃恢复时进入 `unknown`，不能默认重跑。
5. `unknown` 的和解依赖 turn/tool 审计与副作用记录；非幂等动作不得自动重试。
6. 外部渠道的命令与审批可绕过排队，但仍写 inbox 行并进入终态；它们使用更高优先级。本地同步命令面例外，见 §26.18.9。
7. 队列有界；满时返回明确的 `rejected` 或背压提示，不无限增长。

准入模式：

| 模式 | 行为 | 默认场景 |
|---|---|---|
| `interrupt` | 取消当前 turn，处理新消息 | 当前 CLI/Telegram 默认行为 |
| `queue` | 当前 turn 完成后执行 | 显式 `/queue`、cron/subagent |
| `followup` | 作为后续任务排队 | 后台任务、非紧急消息 |
| `collect` | 合并短窗口内的多条消息 | 可选，P2 |
| `reject` | 忙时拒绝并提示 | 容量保护 |

优先级：

- `approval` / `stop` / `status` 等旁路命令最高；
- 交互式用户消息次之；
- cron/subagent 默认使用 `queue` 且受独立并发配额约束；
- bulk/media 最低，不能阻塞交互回复。

### 26.9 Outbox 状态机

Outbox 是**外部渠道与 internal origin 出站投递的持久队列**。任何外部最终回复、审批请求、cron 结果、子 Agent 通知都必须先入 outbox，再发送；本地同步通道的响应不写 outbox（见 §26.18.9）。

| 状态 | 含义 | 允许的下一状态 |
|---|---|---|
| `pending` | 已持久化，等待发送 | `sending` / `cancelled` |
| `sending` | 已被 worker 租约领取 | `sent` / `retry_wait` / `failed` / `unknown` |
| `retry_wait` | 可重试失败，等待退避 | `pending` / `cancelled` |
| `sent` | 终态：平台 receipt 成功 | — |
| `failed` | 终态：永久失败 | — |
| `dead` | 终态：超过最大尝试次数 | — |
| `cancelled` | 终态：session 删除/用户取消 | — |
| `unknown` | 崩溃/超时导致发送结果不确定 | `sent` / `failed` / `dead` |

```text
pending ──▶ sending ──▶ sent
   │           │
   │           ├──▶ retry_wait ──▶ pending
   │           ├──▶ failed
   │           └──▶ unknown ──▶ sent / failed / dead
   └──▶ cancelled
```

不变量：

1. 外部渠道与 internal origin 的所有出站先写 outbox；发送成功后写 receipt；不允许“先发后记”。本地同步通道以 HTTP/SSE/REPL 返回值为送达语义，不写 outbox；该例外见 §26.18.9。
2. `sending` 使用租约/owner 防重复领取；租约过期进入 `unknown` 或按 channel 幂等能力回到 `retry_wait`。
3. 不承诺 exactly-once；目标是 **at-least-once + 幂等**。平台支持 receipt/幂等键时做收敛。
4. 发送失败分类：可重试（限流/网络/5xx）、永久（认证/格式/目标不存在）、不确定（超时/崩溃）。
5. 每个逻辑消息每个目标一行；媒体可拆子 delivery，但共享 correlation/idempotency。
6. 同一 session 的最终回复保持 FIFO；审批/命令可高于普通回复；cron/subagent bulk 不得队头阻塞交互。
7. Payload 只存脱敏内容或 artifact 引用；不存密钥、完整凭据。
8. Outbox 有保留期与 GC；`dead` 必须在 `/status` 或 dashboard 可见。

### 26.10 关键流程

#### 入站

```text
Channel 收到平台事件
  → 规范化 Envelope
  → Gateway 校验大小/幂等/格式
  → Store 写 inbox(received)
  → 平台 ack（持久化后）
  → Principal 授权
  → Binding 解析
  → Command 解析
  → Admission（interrupt/queue/reject）
  → inbox(admitted/queued)
  → Runtime.Submit
  → inbox(dispatched/running)
  → turn 执行
  → inbox(completed/failed/cancelled/unknown)
```

#### 出站

```text
Runtime 产生最终回复 / cron 结果 / subagent 通知
  → Gateway 解析 delivery target
  → Store 写 outbox(pending)
  → Outbox worker 领取(sending)
  → Channel.Send
  → 成功：outbox(sent) + receipt
  → 可重试失败：retry_wait → pending
  → 永久失败：failed/dead
  → 不确定：unknown，按 channel 能力和解
```

#### 审批

```text
Runtime/approval.Broker 产生 approval_request
  → Gateway 附加 origin/approval_id
  → 写入 outbox（交互通道）
  → 发送审批提示
  → 用户/ACP/CLI 返回 approval_decision Envelope
  → Gateway 校验 principal + session + approval_id
  → Broker 决定
  → Gateway 发送 approval_resolved
  → Runtime 继续/终止
  → 超时：拒绝并审计
```

规则：

- 审批只能由同一 session 的合法 principal 在受支持通道处理。
- 跨通道审批需要显式授权；默认不允许 Telegram 群成员批准本地 CLI 的请求。
- cron/subagent 无交互前端时继续使用 `approvals.cron_mode` headless 策略。
- Gateway 不缓存审批策略；Broker 仍是唯一决策点。

#### Cron / Subagent internal origin

```text
Cron scheduler 到期
  → 创建 internal Envelope(system:cron, job_id)
  → Gateway 解析 job 的 session/delivery target
  → Inbox 准入（内部 lane）
  → Runtime 执行 fresh session
  → 结果写入 job_runs
  → Gateway 生成 outbox 投递
```

```text
Subagent 完成
  → 创建 internal Envelope(system:subagent, parent_session)
  → Gateway 路由到父 session 通知
  → 可选生成外部 outbox
```

cron 的调度、catch-up、脚本模式仍由 `internal/cron` 负责；subagent 的 worker pool、隔离工具集、结果摘要仍由 `internal/subagent` 负责。Gateway 只接管“进入 session”和“结果出去”。

### 26.11 分阶段迁移顺序

> 本节只定义顺序与依赖；具体任务编号由 `PLAN.md` 维护，不改变当前任务的优先级。

| 阶段 | 目标 | 关键改动 | 验收 |
|---|---|---|---|
| **G0** | 冻结目标架构 | 本节进入 `design.md`；确认职责边界与不变量 | 评审通过；无代码行为变化 |
| **G1** | 抽出 Gateway Core | 定义 Channel/Envelope/Principal/Binding/Admission/Delivery 边界；包装现有 Telegram/Webhook | 现有 gateway 测试全过；adapter 不直接调用 Runtime |
| **G2** | Local API 变成 local channel | `attach`/CLI 走同一 Gateway；命令统一走 Command Service；`chat --standalone` 使用嵌入式 Gateway | CLI 与 Telegram 的 `/new`、`/stop`、`/queue`、`/approve` 行为一致 |
| **G3** | cron/subagent 变成 internal origin | 不再直接投递；结果走 outbox；内部 principal 与 headless 审批 | cron/subagent 结果在重启后可恢复投递 |
| **G4** | Durable Inbox/Outbox | 入站先落盘；出站先落盘；幂等、租约、unknown 和解、事件游标 | kill -9 后不丢入站、不重复执行、不丢最终回复 |
| **G5** | ACP/Web shells | ACP 瘦客户端；Web Dashboard 走 local API | ACP 不能绕过审批；Web 不直接写 SQLite |
| **G6** | 加固与观测 | 限流、body/附件上限、重放保护、metrics、healthz channel 状态、soak | race/soak/安全语料通过 |

各阶段原则：

- **Strangler**：先包装，后替换；旧路径保留到新路径通过契约测试。
- **No dual write**：同一时刻只有一条路径写 canonical messages；迁移期用 feature flag 切换路径，不做双写。
- **Additive schema**：新表只增不删；迁移前备份；保留旧数据可读。
- **Contract tests first**：每个 Channel 先有契约测试，再接入 Core。
- **Behavior parity**：G1–G3 不改变用户可见行为；G4 才引入新的恢复/重试语义。
- **Rollback**：关闭新路径 flag 即回到旧路径；inbox/outbox 数据保留，不丢历史。

### 26.12 兼容、回滚与数据迁移

- 保留现有 Local API 协议；`attach`、Web、脚本客户端无需改协议即可迁移。
- 保留 `session_bindings` 与 pairing 数据；优先扩展字段，不新建平行表。
- 新表命名与迁移已由 M5-00 定稿（见 §26.18.6）：迁移 `0005_gateway_control_plane.sql` 新增 `gateway_principals`、`gateway_bindings`、`gateway_inbox`、`gateway_outbox`、`gateway_events`。
- 所有新表 additive；迁移幂等；迁移前按项目约定备份。
- `gateway_events` 只做有界审计/观测投影，不是 canonical；可设置保留期与采样。
- 旧 Gateway/CLI/cron/subagent 路径在对应阶段完成前继续工作。
- 删除旧路径必须单独评审，不能与功能迁移同批删除。
- 回滚不删除 inbox/outbox；未发送消息保留为 `pending`/`unknown`，由后续版本处理。

### 26.13 安全与信任边界

§17 的威胁模型继续适用；Gateway-centric 新增以下攻击面：

| 威胁 | 缓解 |
|---|---|
| 伪造 principal | 只信已验证的 socket/token/HMAC/配对；payload 身份字段不可信 |
| 重放/重复入站 | 平台 message id + `idempotency_key` 唯一约束；时间窗/去重 |
| 队列洪水 | 每 principal/channel 限流、队列上限、背压与明确拒绝 |
| 跨 session 审批 | 审批绑定 `approval_id` + `session_key` + principal；默认只允许来源通道 |
| 附件路径逃逸 | 附件只存引用；PathGuard 解析；inbox/outbox 不直接暴露绝对路径 |
| Webhook 重放 | HMAC + timestamp 窗口 + route 绑定 + message id 幂等（沿用 §13/Webhook 设计） |
| ACP 本地越权 | 本地 token；受限 scope；不能批准非本 session 请求 |
| Outbox 泄漏 | payload 脱敏；凭据不落 outbox；日志只记 delivery id |
| 恶意 Channel | Channel 不写 DB/不调 Runtime；能力声明与返回值都做校验 |
| 内部 origin 自批 | system principal 不能批准高风险动作；headless 策略强制 |

默认值：

- 外部 channel 默认拒绝未知用户；本地 channel 默认只允许本机。
- 高风险工具默认审批；硬黑名单永远优先；审批超时拒绝。
- 不因 Gateway 集中而放宽任何现有安全策略。

### 26.14 可观测性

Gateway 统一产生：

- `gateway.inbound`：收到入站（channel、principal、size、idempotency）。
- `gateway.admitted` / `gateway.rejected`：准入结果与原因。
- `gateway.dispatched`：交给 Runtime/命令服务。
- `gateway.delivery.pending/sent/retry/failed/dead/unknown`：投递状态。
- `gateway.approval.requested/resolved`：审批路由。
- `gateway.error`：channel/数据库/租约错误。

指标：

- inbox 队列深度、按状态计数、最老等待时间；
- outbox 深度、重试率、dead 数、最老 pending 年龄；
- 每 channel 入站/出站/拒绝/健康；
- 每 principal 限流命中；
- unknown 数（inbox/outbox）。

健康：

- `/healthz` 增加 channel 状态、inbox/outbox worker 状态与积压阈值。
- `shelton status`/dashboard 展示 active sessions、channels、queue depth、outbox failures。
- 审计 JSONL 继续 best-effort，但 outbox/inbox 状态本身必须持久化，不能只依赖日志。

### 26.15 验收标准

1. 所有入口都产生统一 Envelope，带 principal、binding、idempotency key。
2. 外部渠道与 internal origin 的所有出站都先写 outbox；没有绕过 outbox 的发送路径。本地同步通道的请求/响应不写 inbox/outbox，作为 2026-12-03 用户确认的边界（见 §26.18.9）。
3. 所有命令经过统一 Command Service；CLI/Telegram/ACP 行为一致。
4. 所有审批经过统一 Presenter；Broker 仍是唯一决策点。
5. cron/subagent 结果经过 Gateway/outbox，不再直接调用平台投递。
6. ACP/Web 不拥有独立 DB 或独立 Agent 循环。
7. 崩溃恢复后：外部渠道与 internal origin 的入站不丢、非幂等副作用不重复、最终回复可恢复；本地同步请求不在该保证内。
8. 新增 channel 只需实现 adapter，不改 Gateway Core。
9. 现有 CLI、Telegram、Webhook 行为不回归；`make check`、race、crash/soak 测试通过。
10. 安全语料覆盖：伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、outbox 泄漏。

### 26.16 已确认问题（M5-00 定稿）

以下问题已于 2026-12-02 在 M5-00 定稿，详细决策见 §26.18.7；本列表保留原始建议以便追溯。

1. **统一 session 默认值**：建议 CLI/Web/ACP 可显式 unified；Telegram 私聊默认 isolated；群组不自动合并。
2. **命令/审批优先级**：建议审批与 `/stop` 最高；`/status` 等只读命令次之；普通消息再次；cron bulk 最低。
3. **Outbox 租约与重试参数**：按 channel 配置；默认有界，不在设计阶段写死。
4. **`gateway_events` 保留期**：建议有界（例如按天/大小），不作为 canonical。
5. **ACP 无内核时行为**：建议 `shelton acp` 可提示或自动确保 `serve` 存在，但绝不内嵌第二套 runtime。
6. **Web Dashboard 写权限**：建议通过 Local API，且默认只允许本地 owner；不直接开 DB。
7. **Job 模型演进**：cron 是否并入统一 `jobs` 表，还是保留 `cron_jobs` 并在上层加 trigger 抽象；建议后者优先，避免一次性迁移。

### 26.17 对现有章节的影响

| 章节 | 影响 |
|---|---|
| §2 总体架构 | 进程模型不变；Gateway 从入口之一变为统一控制面 |
| §4 运行时 | SessionActor/turn 语义不变；增加从 durable inbox 消费 |
| §9 持久化 | 增量表；canonical messages 不变；新增 inbox/outbox/events |
| §13 Gateway | 从消息平台层演进为控制面；现有平台细节保留 |
| §14 Cron | 调度与执行不变；投递改经 Gateway outbox |
| §15 子 Agent | worker/隔离不变；完成通知改经 Gateway |
| §17 安全 | 现有策略不变；新增 principal/审批路由/队列攻击面 |
| §19 可观测性 | 新增 gateway/inbox/outbox 事件与指标 |
| §24 路线图 | 不改变 `PLAN.md` 当前任务优先级；迁移顺序见 §26.11 |

### 26.18 M5-00 设计冻结（2026-12-02）

> **状态**：已定稿。用户已确认：M5 按全量 M5-00..M5-12 推进；迁移 0005
> 新增 5 张 gateway 表；开发期 `gateway.control_plane.enabled` 默认
> `false`，v1.1.0 发布时默认 `true`，仍可关闭开关回滚。2026-12-03 增加
> §26.18.9，记录用户确认的本地同步通道边界。实现状态以 `PLAN.md` 为准。

#### 26.18.1 功能开关与回滚边界

配置形状：

```yaml
gateway:
  control_plane:
    enabled: false   # M5-01..M5-11 默认 false；M5-12 发布前改为 true
```

| 开关 | 行为 |
|---|---|
| `false` | 旧 CLI/attach/Local API/Telegram/Webhook/cron/subagent 路径保持权威；不启动 inbox/outbox worker、Local Channel 与 internal origin；新表保留但只读/不写；不得双写 |
| `true` | 外部渠道与 internal origin 的入口产生 Envelope 并写 inbox；其出站写 outbox；本地同步通道产生 Envelope、经统一 Command Service/审批，但保留请求/响应语义且不写队列（§26.18.9）；Channel/Command/internal origin 使用新路径；同一组件只允许一条写 canonical messages 的路径 |

回滚：把 `enabled` 设为 `false` 后重启即可回到旧路径；inbox/outbox 行不删除，
保留的 `pending`/`unknown` 由后续版本或人工处理。迁移与表结构不回滚，旧代码
忽略新表。v1.1.0 发布门禁同时验证 `false` 与 `true` 两条路径；默认值切换在
M5-12 完成并写入 CHANGELOG 与发布说明。开发与自动化测试默认关闭，需要覆盖新
路径的测试显式开启。

#### 26.18.2 Envelope 定稿

字段与 §26.4 一致，JSON 使用 snake_case，所有时间戳为 UTC RFC3339。ID 使用
`crypto/rand` 十六进制，不引入新依赖：

| ID | 形状 |
|---|---|
| `event_id` | `gwe_` + 16 字节随机十六进制（32 字符） |
| `principal_id` | `gwp_` + 16 字节随机十六进制 |
| `binding_id` | `gwb_` + 16 字节随机十六进制 |
| inbox 行 ID | `gwi_` + 16 字节随机十六进制 |
| outbox 行 ID | `gwo_` + 16 字节随机十六进制 |

上限（超过即 `GATEWAY_INVALID_ENVELOPE`，不得截断后继续）：

| 字段 | 上限 |
|---|---|
| 序列化后的 Envelope | 256 KiB |
| `content.text` | 64 KiB UTF-8，必须合法 UTF-8 且不含 NUL |
| `content.attachments` | 16 项；每项 `ref` ≤ 1024 字节，只传引用 |
| `content.metadata` 规范化 JSON | 16 KiB |
| `raw_ref` | 1024 字节；默认空 |
| `idempotency_key` | 1..256 字节 |
| `origin.channel` | 64 字节 |
| `origin.account` / `peer` / `thread` | 各 ≤ 256 字节 |
| `origin.platform_message_id` | 256 字节 |
| `principal.scopes` | ≤ 32 项，每项 ≤ 128 字节 |
| `capabilities.max_text_length` | 1..1,000,000 |

枚举：

- `direction`：`inbound` / `outbound` / `internal`。
- `kind`：`message` / `command` / `approval_request` / `approval_decision` /
  `job_event` / `subagent_event` / `system_event`。
- `origin.channel_kind`：`external` / `local` / `internal`。
- `principal.kind`：`local_owner` / `external_user` / `service` / `system`。
- `principal.trust`：`trusted_local` / `paired` / `allowlisted` / `service` /
  `untrusted`。
- `principal.status`：`active` / `pending` / `revoked` / `blocked`。
- `binding_mode`：`isolated` / `unified`；`binding.status`：`active` /
  `paused` / `revoked`。
- scope 标签前缀：`session:` / `toolset:` / `approval:` / `delivery:`。

不变量：Envelope 入 inbox 后不可变；Principal 只能由已验证的鉴权材料构造；
外部入站必须有平台 message id 或稳定派生幂等键；Envelope 不含 token、密钥、
私钥或完整凭据；`raw_ref` 不是第二套消息表。

实现边界（M5-01）：Channel 交出的是未验证的 `Inbound`（origin/content/
capabilities/claims），不含已验证 Principal 与 target；Gateway 完成 Principal
解析、Binding 解析后才构造 `Envelope`。Envelope 的 JSON 解码拒绝未知字段，
避免拼写错误的身份/路由字段被静默忽略。

#### 26.18.3 Principal、Binding 与 Channel 定稿

Principal 解析：

| 来源 | kind | trust | 说明 |
|---|---|---|---|
| Unix socket / 回环 bearer token | `local_owner` | `trusted_local` | 不信任 payload 自报本地身份 |
| Telegram 已配对/allowlist | `external_user` | `paired` / `allowlisted` | 未授权不创建 active principal |
| Webhook HMAC | `service` | `service` | 绕过用户 allowlist，不绕过审批/工具策略 |
| cron / subagent | `system` | `service` | scope 受限，不能批准高风险动作 |

Binding 默认 `isolated`：一个外部 peer/thread 对应一个 session。CLI/attach/
Local API 可显式使用 `unified`；Telegram 私聊默认 `isolated`，群组不自动合并；
跨 principal 复用必须显式授权并写审计。解析顺序按 §26.6；`/new`、`/resume`
与压缩子段不改变路由语义。

Channel 能力字段在现有 `Capabilities` 上增加 `Approval`、`Streaming`、
`Commands`、`MaxAttachmentBytes`、`IdempotentSend`。Channel 错误分类固定为
`Retryable`（限流/网络/5xx）、`Permanent`（认证/格式/目标不存在）、
`Unsupported`（能力不足）与 `Unknown`（超时/崩溃）。Channel 不写 Store、不调
Runtime、不解析业务命令；Internal Origin 不实现发送。

#### 26.18.4 Inbox / Outbox 参数与保留期

状态机沿用 §26.8 / §26.9。默认参数（可在配置中收紧或放宽，但不能关闭状态
校验）：

| 项 | 默认值 |
|---|---|
| inbox 租约 / 续租 | 60s / 20s |
| inbox 排队超时 | 24h |
| inbox 容量 | 10,000 行；满时 `GATEWAY_QUEUE_FULL` |
| 每 principal 入站 | 60 条/分钟 |
| 每 channel 入站 | 120 条/分钟 |
| outbox 租约 | 60s |
| outbox 单次发送超时 | 30s |
| outbox 最大尝试 | 8 次 |
| outbox 退避 | 1s 起、×2、上限 5 分钟；尊重 `Retry-After`，上限 15 分钟 |
| outbox 优先级 | approval/command > 普通回复 > cron/subagent bulk |

终态保留：inbox 普通终态 7 天，`unknown` 保留至和解或 30 天；outbox `sent`
7 天，`failed`/`dead`/`unknown` 30 天；`gateway_events` 保留 7 天且最多
100,000 行，启动与每 6 小时按批清理。终态不可原地复活；重试必须产生新的尝试
记录或显式恢复动作。Inbox `unknown` 不自动重跑 turn（避免重复副作用）；Outbox
`unknown` 只允许对 `message` 类投递按 at-least-once 重试，并在审计中标记重复
风险。

#### 26.18.5 结构化错误码

| 错误码 | HTTP | 含义 |
|---|---|---|
| `GATEWAY_INVALID_ENVELOPE` | 400 | 字段、枚举、大小或编码非法 |
| `GATEWAY_UNSUPPORTED` | 422 | 能力不支持 |
| `GATEWAY_UNAUTHORIZED` | 403 | Principal 未授权或状态非 active |
| `GATEWAY_RATE_LIMITED` | 429 | 超过 principal/channel 限额 |
| `GATEWAY_QUEUE_FULL` | 503 | inbox 容量或并发配额耗尽 |
| `GATEWAY_DUPLICATE` | 200 | 幂等键已存在；返回已有状态，不重复执行 |
| `GATEWAY_EXPIRED` | 410 | 排队超时或租约过期且不可恢复 |
| `GATEWAY_INVALID_TRANSITION` | 409 | inbox/outbox 非法状态转移 |
| `GATEWAY_NOT_FOUND` | 404 | principal/binding/inbox/outbox 记录不存在 |
| `GATEWAY_CHANNEL_UNAVAILABLE` | 503 | Channel 未启动、健康失败或认证失败 |
| `GATEWAY_DELIVERY_FAILED` | 502 | 永久投递失败 |
| `GATEWAY_DELIVERY_UNKNOWN` | 202 | 发送结果不确定，已进入和解 |
| `GATEWAY_LEASE_LOST` | 409 | worker 租约被抢占，必须停止写入 |
| `GATEWAY_INTERNAL` | 500 | 未分类内部错误 |

现有 `model.ErrorCode` 继续用于底层错误；Gateway 在边界映射到上表并保留
`%w` 原因。错误文本与审计不得包含密钥、完整凭据原文或附件绝对路径。

#### 26.18.6 迁移 0005 与表结构

迁移编号 `0005_gateway_control_plane.sql`，只增表/索引，不修改
`conversations`/`sessions`/`session_bindings`/`messages`/`cron_jobs`/
`subagent_jobs`/`usage_events`/`approvals`/`tool_audit`。时间戳为 Unix 秒；
JSON 为 TEXT。gateway 表之间使用逻辑引用，不向 canonical 表加外键，避免删除/
迁移耦合。

| 表 | 关键列 |
|---|---|
| `gateway_principals` | `principal_id` PK、`kind`、`channel`、`external_id`、`display_name`、`trust`、`scopes` JSON、`status`、`created_at`、`last_seen_at`；`UNIQUE(channel, external_id)` |
| `gateway_bindings` | `binding_id` PK、`channel`、`account_id`、`peer_id`、`thread_id`、`principal_id`、`session_key`、`agent_profile`、`workspace`、`binding_mode`、`status`、`created_at`、`last_seen_at`；`UNIQUE(channel, account_id, peer_id, thread_id)`；索引 `session_key`、`principal_id` |
| `gateway_inbox` | `id` PK、`event_id`、`idempotency_key` UNIQUE、`direction`、`kind`、`channel`、`principal_id`、`binding_id`、`session_key`、`envelope` JSON、`status`、`priority`、`lease_owner`、`lease_until`、`attempts`、`max_attempts`、`error_code`、`error_summary`、`received_at`、`updated_at`、`completed_at`；索引 `(status, priority, received_at)`、`lease_until` |
| `gateway_outbox` | `id` PK、`idempotency_key` UNIQUE、`event_id`、`channel`、`account_id`、`peer_id`、`thread_id`、`binding_id`、`session_key`、`payload` JSON、`status`、`priority`、`lease_owner`、`lease_until`、`attempts`、`max_attempts`、`next_attempt_at`、`receipt` JSON、`error_code`、`error_summary`、`created_at`、`updated_at`、`sent_at`；索引 `(status, next_attempt_at)`、`(channel, peer_id)` |
| `gateway_events` | `seq` INTEGER PK AUTOINCREMENT、`event_id`、`type`、`channel`、`principal_id`、`session_key`、`inbox_id`、`outbox_id`、`summary`、`created_at`；索引 `created_at`、`(session_key, seq)`；仅观测投影 |

`session_bindings` 继续作为 `session_key → active_session_id` 的 canonical
映射；`gateway_bindings` 只负责路由身份到 `session_key`，不替代
`BuildSessionKey()`。pairing JSON 仍是配对码/批准状态的鉴权事实源；
`gateway_principals` 是授权后的路由/生命周期投影，首次解析时 upsert，不存
配对码或密钥。

#### 26.18.7 §26.16 决策记录

1. **统一 session 默认值**：默认 `isolated`；CLI/attach/Local API 可显式
   `unified`；Telegram 私聊 `isolated`，群组不自动合并；跨 principal 复用
   必须显式授权并审计。
2. **命令/审批优先级**：approval 与 `/stop` 最高；`/status` 等只读命令次之；
   普通用户消息再次；cron/subagent bulk 最低。外部渠道的命令/审批可绕过排队，
   但仍写 inbox 并进入终态；本地同步命令面例外，见 §26.18.9。
3. **Outbox 租约与重试**：采用 §26.18.4 默认值；按 channel 可配置，但必须有
   界；不承诺 exactly-once。
4. **`gateway_events` 保留期**：7 天且最多 100,000 行，按批清理，不作为
   canonical。
5. **ACP 无内核行为**：v1.1 不实现 ACP（G5 留到 v1.2）；v1.2 由 §27 实现，
   只允许附着已有 `serve`，绝不内嵌第二套 runtime。
6. **Dashboard 写权限**：继续只通过 Local API，默认仅 `local_owner`；不直接
   打开 SQLite；M5 不扩大 Dashboard 写范围。
7. **Job 模型**：保留 `cron_jobs`，在其上增加 trigger/delivery 抽象；v1.1
   不合并为统一 `jobs` 表。

#### 26.18.8 旧路径与发布顺序

- G0 设计冻结（M5-00）→ G1 Core + 现有平台包装（M5-01..03）→ G2 Local
  Channel/命令（M5-04..06）→ G3 internal origin（M5-07..09）→ G4 恢复/
  幂等（M5-10）→ G6 加固/观测（M5-11）→ M5-12 集成与 v1.1 门禁。
- 旧路径在 v1.1 全部保留；开关关闭时不得运行任何新 worker，不得双写。
- 同一阶段内先加新路径并通过契约/行为对照测试，再禁用旧路径。
- v1.2 只增加 ACP/Web 入口，不删除旧路径；旧路径删除评估留到 v1.3 或单独
  变更。
- v1.1 发布同时验证开关关闭回归与开启验收；若开启路径未过门禁，发布默认值
  保持 `false` 并记录偏差。

#### 26.18.9 本地同步通道边界（2026-12-03 用户确认）

CLI/attach/Local API 保留 v1.0 的同步请求/响应协议：

- 入站规范化为 Envelope，经 Local Channel、Principal/Binding 解析与统一
  Command Service；不创建 `gateway_inbox` 行。
- 命令结果、助手回复与审批展示直接通过 HTTP/SSE/REPL 返回；不写
  `gateway_outbox`。
- 外部渠道与 cron/subagent 的持久 inbox/outbox、崩溃恢复、幂等与重试保证
  不适用于本地同步请求/响应。

理由：本地传输没有持久投递地址；同步响应已提供送达/失败语义，写入 outbox
会引入重复投递、孤儿行与协议改造，且入站队列不能为已同步完成的请求提供额外
恢复。该边界不改变本地路径的身份校验、binding、命令、审批与安全策略。

影响：`gateway.control_plane.enabled=true` 不再字面满足 §26.15 第 2 条对本地
路径的“所有出站”要求；§26.1/§26.9/§26.15 已按此限定。若未来需要本地断线
重放或多客户端投递，应在未来增加 local delivery cursor/ack/replay，而不是
把同步回复直接塞入 outbox。v1.2 只增加 `gateway_events` 观测游标（§27.5），
不提供本地消息级 ack/重放。

---

## 27. 架构变更提案：v1.2 多入口与本地连续性（M6）

> **状态**：设计冻结（M6-00，2026-12-03）。用户已确认 v1.2 范围：ACP v1
> 瘦客户端、Web chat shell、本地 gateway 事件游标、session actor LRU 与
> Windows 配置 smoke 修复；不新增数据库迁移。实现状态以 `PLAN.md` 为准。
> 本章兑现 §26.18.7 第 5 条预留的 ACP 能力；§26.18.9 的本地同步边界继续
> 适用于 ACP/Web。

### 27.1 目标与边界

**目标**：

1. 在不增加第二个 runtime 的前提下，为编辑器提供 ACP v1 入口，为浏览器提供
   chat shell。
2. 为本地客户端提供 `gateway_events` 观测游标，支持断线后追赶；不把它伪装
   成消息级可靠投递。
3. 实现 §4/§23 定义的 session actor LRU（默认 128 个、空闲 45 分钟驱逐），
   长跑内存不随 session key 数量无界增长。
4. 修复 Windows 下 `config.example.yaml` 的 `${SHELTON_HOME}` YAML 转义
   问题，恢复 Windows release smoke。
5. 保持 v1.1 数据与协议兼容：schema 仍为 v5，零迁移，v1.1 二进制可回滚
   打开 v1.2 数据。

**边界**：

- ACP/Web 是前端，不是 runtime。Agent 循环、工具、审批、SQLite 写、cron 与
  subagent 全部留在 `serve`。
- 两者都是 §26.18.9 的本地同步客户端：命令与普通消息经 Local API；不创建
  `gateway_inbox`/`gateway_outbox`，不承诺断线重放。
- ACP 只支持文本 prompt；不接受 ACP client 的 `fs/*`/`terminal/*`，不接受
  `mcpServers`。
- Web shell 只做聊天/审批/停止/新会话；不扩大为通用管理后台。
- 不删除 v1.0/v1.1 旧路径；旧路径删除评审留到 v1.3 或单独变更。
- 不实现 ACP v2 preview、本地消息级 ack/replay、新消息平台、远程 MCP、
  预算硬停止或 Prometheus `/metrics`。

### 27.2 入口拓扑与共享接口

```text
编辑器 ACP client
   │ stdio: JSON-RPC 2.0（按行）
   ▼
shelton acp（瘦客户端；不打开 SQLite/profile 锁）
   │ Local API: Unix socket 或回环 TCP + bearer
   ▼
shelton serve（唯一 runtime：actor/tools/approvals/SQLite）
   ▲
   │ Local API（同一 bearer/feature 探测）
浏览器 Dashboard shell（/dashboard/ 静态资源 + /local/* 数据面）
```

- `shelton acp` 与 `shelton attach` 同为 Local API 客户端：只读 profile 配置
  与 token 文件，不打开数据库、不取得 profile 锁、不启动 `serve`。`serve`
  不可达时返回结构化错误，不做自动拉起。
- `serve` 仍是唯一写者；ACP/Web 的每条命令/消息都走现有 Local API 路径，
  因此 §6 的会话串行、审批与路径约束不变。
- 复用端点：
  - `GET /local/health`（feature/版本；v1.2 增加 `workspace` 绝对路径）
  - `POST /local/sessions/{key}/commands`（控制面开启时）
  - `POST/GET /local/sessions/{key}/messages`（v1.3 GET 支持加法参数
    `max_text_bytes`，仅截断响应展示文本）
  - `GET /local/sessions/{key}`、`POST .../stop`、`POST .../new`
  - `GET /local/events`（SSE）
  - `POST /local/approvals/{id}`
- 新增端点：`GET /local/gateway/events`（§27.5）、
  `GET /local/sessions/{key}/exists`（§27.3.7，只读存在性探测）与
  `POST /local/sessions/{key}/open`（§29，按 session 绑定 workspace）。
  `/local/health` 的 `workspace` 为加法字段，旧客户端忽略。
- `workspace` 是 `serve` 解析后的默认本地绝对 workspace（v1.3/M7-08 起是
  `agent.workspace`）；`terminal.backend=ssh` 时不提供（ACP 拒绝），
  `local`/`docker` 提供。`docker` 的 workspace 是宿主路径，可与 ACP `cwd`
  直接比较。每个 session 的实际 workspace 以
  `POST /local/sessions/{key}/open` 与 `GET /local/sessions/{key}` 的
  `workspace` 字段为准（§29）。
- ACP 协议桥实现放在新包 `internal/acp`，只依赖 `config`、`localapi` 客户端
  约定、`model` 与 `observability`；不依赖 `agent`/`store`/`gateway` 具体
  实现，避免形成第二条执行路径。

### 27.3 ACP v1 契约

#### 27.3.1 传输与生命周期

- 目标协议版本 1（稳定）；ACP v2 preview 不支持。JSON-RPC 2.0、UTF-8、
  按行分隔，不发送 JSON-RPC batch；stdout 只写协议帧，日志/诊断写 stderr。
- CLI：`shelton acp [--home ...] [--profile ...] [--config ...]`，并接受与
  `attach` 相同的连接覆盖 `--socket`、`--server`、`--token`、`--token-file`
  （`--socket` 与 `--server` 互斥）。默认连接信息来自 profile 配置（Unix
  socket 或回环 TCP bearer token 文件）；不新增监听参数，不自动启动
  `serve`。
- `initialize` 可离线完成（只读配置/版本）；`session/new`、`session/prompt`
  需要可达的 `serve`，不可达返回 `-32002`（server unavailable），不自动启动
  `serve`。
- 单请求 ≤1 MiB；单条 prompt 文本 ≤64 KiB；超过返回 `-32602`。stdin EOF
  时取消本进程内的活跃 prompt、关闭 Local API 客户端并按 CLI 约定退出；
  SIGINT/SIGTERM 走同一清理路径。
- 允许多个 ACP session 并存；每个 session 同时最多一个 in-flight prompt。
  并发 prompt 返回 `-32000`（busy）；不做隐式排队。
- 输出帧串行写；stdin 读取与请求分发分离；`session/request_permission` 的
  响应按 JSON-RPC id 路由到等待中的 prompt。

#### 27.3.2 initialize 与能力

- 只接受 `protocolVersion=1`；返回：
  - `protocolVersion: 1`
  - `agentInfo: {name: "Shelton", version: <build version>}`
  - `agentCapabilities: {loadSession: true, promptCapabilities: {image:
    false, audio: false, embeddedContext: false}, mcpCapabilities: {http:
    false, sse: false}}`
  - `authMethods: []`
- 不调用 ACP client 的 `fs/read_text_file`、`fs/write_text_file` 或
  `terminal/*`；`clientCapabilities` 仅解析不信任。
- `session/load` 按 §27.3.7 实现；不支持 `session/resume`、`session/set_mode`、
  `session/set_model` 等其他可选方法，返回 `-32601`。

#### 27.3.3 session/new 与 key 映射

> **v1.3/M7-08 起**：一个 `serve` 可服务多个 workspace 的 ACP session，
> `cwd` 不再要求等于 `agent.workspace`。本节原“单 workspace 相等”条款由
> §29 取代；`session/new` 把 `cwd` 交给
> `POST /local/sessions/{key}/open`，由 runtime 按白名单解析并持久化。

- 参数：`cwd` 必须为非空绝对路径；`mcpServers` 必须为空数组或省略。非空
  `mcpServers` 返回 `-32602`（不把 ACP MCP 配置注入 Shelton）。
- `cwd` 做绝对化与符号链接解析后必须是已存在目录；runtime 再校验它等于或
  位于 `agent.workspace`/`agent.workspace_roots` 允许的根内（§29.3）。越界
  返回 `-32602`。`/local/health.workspace` 为空（ssh 后端或旧服务）返回
  `-32001`（unsupported）。错误消息只含规范化路径，不回显文件内容。
- 生成 `sessionId = "acp_" + 32 位小写十六进制`（crypto/rand），对应 Shelton
  key `acp:local:<32 位十六进制>`；该 key 满足 `session.ValidateKey`。调用
  `POST /local/sessions/{key}/open` 创建/确认 runtime session，然后返回：
  - `sessionId`
  - `_meta: {"shelton.sessionKey": "<key>", "shelton.workspace": "<abs>"}`
- sessionId 与 key 一一对应且进程内不再复用；不写入新表。ACP session 的
  历史写入现有 `conversations/sessions/messages/session_bindings`。
- ACP 进程重启后，客户端可用同一 `sessionId` 调用 `session/load` 恢复
  （§27.3.7）；也可用 `shelton attach --session acp:local:<id>` 继续同一
  会话（文档说明）。

#### 27.3.4 prompt、update 与 stopReason

- `session/prompt` 参数：已知 `sessionId`；`prompt` 必须是非空 content block
  数组，且每块 `type=text`。只拼接 text，块间插入 `\n`；缺失/空文本、
  image/audio/resource_link/embedded resource 一律 `-32602`。总文本
  ≤64 KiB。
- 进入前用 `GET /local/sessions/{key}` 检查状态：`idle` 才接受；
  `running`/`compressing`/`queued>0` 返回 `-32000`，由客户端先
  `session/cancel` 或等待。
- 控制面 feature 开启时，所有输入先走 `POST .../commands`：
  - `handled`/`rejected`：把服务端文本作为 `agent_message_chunk` 发出，
    `stopReason=end_turn`；拒绝是正常回复，不是 JSON-RPC error。
  - `message`/`skill`：命令端点自身已经把输入交给 runtime 形成 turn；
    ACP 不再调用 `POST .../messages`（否则同一 turn 会提交两次），直接进入
    流式订阅。`CommandResponse.Text` 不重复发送给编辑器。
  - 控制面关闭（无 feature）：仅允许普通文本，直接 `POST .../messages`；
    斜杠输入返回 `-32001`，提示启用控制面。
- 提交前先 `GET /local/events?session=<key>` 建立 SSE；从 `turn.started`
  记录 turn id，只转发该 session/turn 的事件；`turn.finished` 结束 prompt。
- `session/update` 映射：
  - `model.delta` → `agent_message_chunk`（text）
  - `model.reasoning` → `agent_thought_chunk`（text；无 reasoning 不发）
  - `tool.started` → `tool_call`（`toolCallId`、`title=<tool>`、
    `status="in_progress"`；不发 rawInput）
  - `tool.progress` / `tool.finished` → `tool_call_update`（status
    `in_progress`/`completed`/`failed`，content 为脱敏截断文本 ≤8 KiB）
  - `approval.requested` → `session/request_permission`（§27.3.5）
  - `context.compressed` → `agent_thought_chunk`（固定文案，不带摘要正文）
  - `session.error` → 记录并让 prompt 以 `-32603` 结束（已发送的 update
    不撤回）
- `turn.finished` 状态映射：
  - `completed` → `end_turn`
  - `canceled` → `cancelled`
  - `budget_exceeded` → `max_turn_requests`
  - `failed` → `-32603`（错误摘要脱敏；不伪造 `end_turn`）
  - `max_tokens`/`refusal` 仅在 runtime 提供明确信号时使用；v1.2 不根据
    文本猜测。
- `session/cancel`（notification）：对活跃 prompt 调 `POST .../stop`；prompt
  响应 `stopReason=cancelled`。无活跃 prompt 时为 no-op。取消不删除已持久化
  的 user/tool 消息；与 CLI `/stop` 语义一致。
- 不把 tool 参数、审批命令正文、prompt 正文写日志或审计；沿用既有审计脱敏。

#### 27.3.5 审批

- 收到 `approval.requested` 时，仅当事件属于本 ACP session 的已知 session id
  才发起 `session/request_permission`；参数含 `sessionId`、toolCall
  （id/title）、options：
  - `allow_once` → `once`
  - `allow_always` → `session`（仅本会话内授权，不是跨会话 `always`）
  - `reject_once`/`reject_always` → `deny`
- 客户端选择分别调用 `POST /local/approvals/{id}` 的 `once`/`session`/
  `deny`。不暴露两步 `always`/`confirm`。
- 客户端取消/关闭 session 或超时：调用 `deny`；若 Broker 已超时拒绝则忽略
  “已解决”错误。
- 服务端仍按 `(sessionKey, principalID, approvalID)` 校验；ACP 不能批准其他
  session 的审批。跨 session 请求由服务端拒绝，ACP 只展示脱敏错误文本。
- 审批等待不阻塞其他 ACP session；同一 session 的模型/工具事件在审批期间
  暂停是预期行为。

#### 27.3.6 错误与限制

- JSON-RPC 错误码：
  - `-32600` invalid request
  - `-32601` method not found
  - `-32602` invalid params（含 workspace/mcp/content/超限）
  - `-32603` internal（runtime error、Local API 5xx）
  - `-32000` busy（session 运行中/已有 prompt）
  - `-32001` unsupported（无控制面、ssh 后端、非文本）
  - `-32002` server unavailable（serve 不可达/鉴权失败）
- 错误 data 仅含稳定 code、session key 与脱敏摘要；不含 token、敏感绝对
  路径、prompt/tool 参数。
- 限制：仅文本、无 ACP MCP/客户端文件/终端能力、无多用户；
  `session/load` 的历史重放有界（最近 100 条、每条 ≤4 KiB）。每个 ACP
  session 固定一个 workspace（创建时选定，`session/load` 恢复），同一 key
  不支持中途切换（§29）。

#### 27.3.7 session/load 与历史重放

- 参数：`sessionId`、`cwd`、`mcpServers`。`sessionId` 必填且必须匹配
  `acp_<32 位小写十六进制>`；据此唯一映射到 `acp:local:<hex>`，不接受
  其他 key 或大小写变体（`-32602`）。`cwd`/`mcpServers` 与 `session/new`
  同样校验：绝对路径、符号链接解析后为已存在目录、`mcpServers` 为空。
- workspace 以会话保存值为准（§29）：`GET /local/sessions/{key}` 返回
  `workspace` 时，`cwd` 必须与它相同（符号链接解析后比较），否则
  `-32602`；旧 runtime 不返回 `workspace` 时回退为
  `/local/health.workspace` 比较。恢复后的 session 只在保存的目录中运行。
- 存在性只用 `GET /local/sessions/{key}/exists` 探测；该端点严格只读，
  不创建 conversation/session/binding。未知 id 返回 `-32602`，不得调用
  会创建会话的 `GET /local/sessions/{key}`。连接的 `serve` 过旧（404）时
  返回 `-32001`，提示升级 `serve`。
- 恢复成功后，用 `GET /local/sessions/{key}` 取得当前 active 段的 runtime
  session id，并把它加入本 ACP session 的已知 id，使后续 prompt 的事件
  过滤正常。历史必须在该响应之前通过 `session/update` 重放：
  - `GET /local/sessions/{key}/messages?limit=100&max_text_bytes=4096`；
    `max_text_bytes` 只截断响应展示文本，不修改存储消息；ACP 侧对忽略该
    参数的旧 runtime 再做一次 ≤4 KiB 的 rune 安全截断。
  - `user` → `user_message_chunk`，`assistant` → `agent_message_chunk`；
    `tool` 等非展示角色与空白文本跳过。每帧使用请求的 `sessionId`。
  - 只重放**最近**至多 100 条展示消息；更早/已压缩历史继续由 CLI 与
    `session_search` 提供。工具调用、审批与 usage 不重放。
- 响应为 `{}`。同一 ACP 进程内对同一 id 重复 `session/load`（含
  `session/new` 已注册的 session）直接返回 `{}`，不再次重放。重放写入
  失败返回 `-32002`，且不注册该 session。
- 重放是编辑器界面的有界展示恢复，不是消息级 delivery/ack，也不保证
  断线期间的事件不丢；实时输出仍以 `/local/events` SSE 为准。
- 不新增表、不写入连接/历史状态；`session/load` 不创建空会话，不读取
  其他命名空间的 key。

### 27.4 Web chat shell

- 位置：`web/` 新增 chat 页面/面板，仍由 `go:embed` 提供；静态外壳公开，
  聊天数据全部走 `/local/*` bearer。不新增服务器端渲染、不新增数据库。
- 默认 session key `web:local:default`；允许用户切换 key（服务端
  `ValidateKey`，客户端预校验由 2–20 个 `[A-Za-z0-9._-]` 段组成且 ≤200
  字节）。不同 key 只是本地会话命名空间，不构成授权边界。
- 启动流程：
  1. 用户在 Dashboard 输入 bearer token（仅 `sessionStorage`）。
  2. `GET /local/health` 获取版本/feature/workspace；显示控制面是否可用。
  3. `GET /local/sessions/{key}` + `GET /local/sessions/{key}/messages?limit=100`
     加载状态与历史。
  4. `fetch` 读取 `/local/events?session=<key>` SSE（Authorization header；
     不使用 EventSource）。
- 发送：feature 开启时先 `POST .../commands`；`handled`/`rejected` 直接显示
  文本；`message`/`skill` 已由命令端点提交给 runtime，前端**不再**调用
  `/messages`（避免同一 turn 执行两次），只等待该 turn 的 SSE 事件。feature
  关闭时普通文本直接 `POST .../messages`，斜杠命令提示不可用。输入为空/超
  64 KiB 时客户端拒绝。
- 事件：文本增量渲染到当前 assistant 气泡；工具进度显示为可折叠状态行；
  `approval.requested` 渲染为审批卡片；`turn.finished` 结束流式状态；
  `session.error` 显示脱敏错误。重连后重新拉取 `/messages`，不依赖丢失的
  SSE 帧。
- 审批：按钮 `once`/`session`/`deny`，调用 `POST /local/approvals/{id}`；
  不提供 `always` 两步流程；跨 session 审批由服务端拒绝并显示错误。
- 停止/新会话：`POST .../stop`、`POST .../new`；新会话后重新加载消息。
- 渲染安全：不使用 `innerHTML`/`insertAdjacentHTML`；消息与工具输出用
  `textContent`/`pre`；不渲染任意 HTML/Markdown；不执行模型输出中的脚本/
  链接。CSP 与现有 Dashboard 一致，不引入第三方脚本/CDN。
- 认证/CSRF：token 只存 `sessionStorage`，不放 URL、cookie、localStorage 或
  日志；所有请求同源相对路径，无 CORS；POST 依赖 bearer，跨站页面无法读取
  token。若未来引入 cookie，必须另做 CSRF 设计。
- 边界：Dashboard 原有 cron 操作保留自己的同源/`confirm` 检查；chat 新增写
  操作只限消息/命令/停止/新会话/审批，不新增记忆/技能/配置写入口。

### 27.5 本地 gateway 事件游标

- 端点：`GET /local/gateway/events?session=<key>&cursor=<evt_N>&limit=<1..1000>`，
  bearer 认证；`session` 必填且必须通过 `session.ValidateKey`；`limit`
  默认 100。
- 仅当 `gateway.control_plane.enabled=true` 时挂载；关闭时返回 404（客户端
  按不可用处理），不读取旧事件。
- 复用 `gateway.EventCursor.Read` 语义：`evt_<seq>`、正向 keyset、fresh
  reader 从最老保留事件开始、裁剪/超前/空投影 `Reset`、`HasMore`、
  `OldestSeq`/`LatestSeq`。响应：
  ```json
  {"events":[{"seq":1,"event_id":"gwe_...","type":"gateway.inbound","channel":"telegram","session_key":"...","summary":"...","created_at":"..."}],"cursor":"evt_1","has_more":false,"reset":false,"oldest_seq":1,"latest_seq":1}
  ```
- 投影只含 `seq/event_id/type/channel/session_key/summary/created_at`；不返回
  `principal_id`、`inbox_id`、`outbox_id`、envelope/payload 或原始错误。
  `summary` 已按 §26.14 脱敏/截断。
- 端点不创建 session、不触发 turn、不写数据库；只是 `gateway_events` 观测
  投影的读取面。
- 不是聊天消息重放：SSE 负责在线增量，`/messages` 负责会话历史；游标用于
  运维/客户端追赶 `gateway_events`。v1.2 不实现 local delivery cursor/ack/
  replay。
- 客户端收到 `reset=true` 时丢弃本地事件位置，从返回的 `cursor` 继续；不得
  把事件游标当作消息 id。

### 27.6 Session actor LRU

- 默认：`server.session_cache_size=128`，
  `server.session_idle_timeout_seconds=2700`（45 分钟）。`0` 表示使用默认值；
  size 允许 1–10000，idle 允许 60–86400；其他值配置校验失败。关闭缓存用大值
  而非负数。
- 记账：Runtime 为每个 `runtimeSession` 维护 `lastUsed`，在 `Submit`、
  `Subscribe`、`Status`、`Messages`、`Interrupt`、`NewSession`、命令/审批
  访问时更新；创建时初始化。
- 触发：`session()` 获取/创建后检查容量；后台每分钟 tick 检查 idle。两者都
  只做扫描与移除决策，关闭在锁外执行。
- 可驱逐条件（全部满足）：
  1. actor 状态 `idle`（非 running/compressing/closing）；
  2. `actor.Pending()==0`（无排队消息）；
  3. 事件总线订阅者数为 0（无 attach/Web/SSE 活跃连接）；
  4. 无该 session 段的 pending approval；
  5. 无未完成子 Agent 批次挂在该父 conversation；
  6. 不是当前正在关闭/已从 map 移除的对象。
- 算法：按 `lastUsed` 升序选最旧可驱逐项，直到 `len(sessions) <= size`；
  没有可驱逐项时保留超额并记录 warning/计数（软上限），不阻塞新 session。
  移除时在同一把 `r.mu` 下删除 map 并 `beginClose`，防止新提交进入；锁外
  `close`（actor、审批路由、事件总线）。竞争中的调用若看到 closing，重新
  `session()` 从 SQLite 重开。
- 重开：`openManagedSession` 继续走 `session_bindings`/active segment；历史、
  压缩摘要、prompt 快照按既有恢复逻辑加载；不新建 conversation，不丢消息。
- 关闭/退出：Runtime shutdown 关闭全部 session，LRU ticker 先停；不得与关闭
  并发驱逐。
- 可观测性：`/healthz` 的 `runtime` 检查增加 active session 数、累计驱逐数、
  当前是否超过软上限；只含计数，不含 key。测试覆盖容量、idle、运行中/排队/
  订阅/审批保护、软上限、重开历史、并发 `-race`。
- 与 §4 设计一致：默认 128/45 分钟；这是内存缓存，不是会话生命周期/数据
  保留策略。

### 27.7 数据与迁移边界

- v1.2 **不新增/修改表、列、索引或迁移**；schema 保持 v5。
- ACP/Web 复用现有 canonical 表；ACP key `acp:local:*`、Web key
  `web:local:*` 仅作为命名空间，写入既有
  `conversations/sessions/messages/session_bindings`。
- 命令面可能按现有逻辑写 `gateway_principals`/`gateway_bindings`/
  `gateway_events`；不新增表。
- 事件游标只读既有 `gateway_events`；LRU 纯内存；Windows 修复只改 YAML
  样例/测试。
- 回滚：v1.2 与 v1.1 数据库可直接互开；无降级迁移。若实现中发现必须新增
  表/列，停止实现，回到设计评审并更新本章与 `PLAN.md`；不得临时加迁移。

### 27.8 安全模型

- ACP：
  - 本地 stdio 继承启动者权限；`shelton acp` 不打开 DB/profile 锁，不新增
    网络监听。
  - `cwd` 符号链接解析后必须是已存在目录，并由 runtime 校验位于
    `agent.workspace` 或 `agent.workspace_roots` 白名单内（§29）；白名单
    校验在 `serve` 侧执行，ACP 桥不能绕过。ssh 后端拒绝（health 不暴露
    workspace）。
  - 拒绝 `mcpServers`，不调用客户端 `fs/*`/`terminal/*`；工具一律在 Shelton
    runtime 执行并受既有审批/硬黑名单/PathGuard 约束。
  - 审批只针对本 session；服务端 `(sessionKey, principalID, approvalID)`
    绑定仍是唯一决策点。ACP 的 `allow_always` 映射为 `session`，不产生跨
    会话授权。
  - 不记录 prompt/tool 参数/审批命令正文；错误与 update 文本脱敏并截断。
- Web：
  - bearer 仅 `sessionStorage`；无 cookie、无 localStorage、无 URL 参数；
    同源请求、无 CORS、无第三方脚本。
  - 不用 `innerHTML`；模型/工具输出全部按纯文本渲染。
  - 不直接打开 SQLite；所有读写经 Local API；审批仍由服务端校验 session。
  - Dashboard 静态外壳公开但不含数据；token 错误返回 401，UI 清除 token 并
    提示。
- 游标：bearer + 必填 session 过滤；投影不含 principal/queue id/payload；
  控制面关闭时不可用。
- LRU：不改变认证/绑定/审批；不驱逐有订阅/审批/运行中/排队/子 Agent 的
  session；重开复用同一 binding。
- 本地同步边界不变：ACP/Web 断线后不会自动重放已提交消息；客户端必须重新
  加载历史/重新提交，UI 不得宣称“已持久送达”。

### 27.9 验收标准

1. ACP v1 完成 `initialize`、`session/new`、`session/prompt`、
   `session/update`、`session/request_permission`、`session/cancel` 的契约
   测试；文本流、工具状态、审批、取消与 stopReason 正确；无第二
   runtime/SQLite/锁。
2. ACP 安全：workspace 越界/子目录/符号链接逃逸、非空 mcpServers、
   image/audio/resource、超限、ssh 后端、跨 session 审批、serve 不可达均
   结构化拒绝；日志无 prompt/参数/密钥。
3. Web shell：浏览器通过回环 TCP 完成加载历史→发送→流式→工具状态→审批→
   停止→新会话；token 仅 sessionStorage；无 `innerHTML`；控制面关闭时可
   降级基础聊天；无直接 DB。
4. 事件游标：分页/limit/会话过滤/`Reset`/空投影/裁剪/非法 cursor/无认证/
   控制面关闭行为符合 §27.5；响应不含 principal/queue/payload。
5. LRU：默认 128/45m；容量、idle、运行中/排队/订阅/审批/子 Agent 保护、
   软上限、重开历史与并发 `-race` 通过；`/healthz` 计数可读；内存不再随
   空闲 key 无界增长。
6. 零迁移：v1.1 数据库直接启动 v1.2，schema 仍 v5；备份/恢复与 `doctor`
   通过；v1.2 数据可被 v1.1 打开（无降级迁移）。
7. Windows：`config.example.yaml` 在 Windows 路径插值下可解析，release
   smoke 通过（或 CI 平台限制被明确记录）。
8. 回归与门禁：CLI/attach/Telegram/Webhook/cron/subagent 行为不回归；
   `make check`、`go test -race ./...`、M6 集成 demo、15s soak、安全语料与
   Markdown 检查通过；无已知 P0。
9. 文档：ACP/Web 使用方法、workspace 限制、本地同步边界、LRU 配置、游标
   语义、Windows 修复与已知限制更新；不宣称未实现能力。

### 27.10 非目标

- ACP v2 preview、`session/resume`、ACP 客户端文件/终端能力、
  image/audio/embedded resource、ACP MCP servers、自动启动 `serve`。
  （“单进程多 workspace”在 v1.3/M7-08 经用户确认实现，见 §29。）
- Web 富 Markdown/附件/语音/多用户/RBAC/移动端/离线消息队列。
- 本地消息级 delivery cursor/ack/replay；事件游标仅观测。
- 新消息平台、远程 MCP、legacy 路径删除。预算硬停止、Prometheus
  `/metrics` 与可配置限流/队列阈值留 v1.3，见 §28。
- SSH 后端的 ACP（Web 聊天可用，但工具仍在远端；ACP 在 v1.2 拒绝）。

### 27.11 决策记录

1. **ACP 只做瘦客户端**：附着已有 `serve`，复用 Local API；不嵌入第二套
   runtime，不打开 SQLite/profile 锁。
2. **ACP v1 只支持文本**：拒绝 mcpServers 与 client fs/terminal；避免绕过
   Shelton 的工具审批与路径策略。
3. **ACP session 用确定性 key**：`acp_<hex>` ↔ `acp:local:<hex>`；不新增
   映射表；`loadSession=true` 经只读存在性探测与有界历史重放恢复（§27.3.7），
   未知 id 不创建会话。
4. **Web chat 走 Local API**：默认 `web:local:default`；不直接读 SQLite；
   写范围仅消息/命令/停止/新会话/审批。
5. **事件游标是观测面**：复用 `gateway_events` 与 `EventCursor`；不把游标
   当聊天重放，不做 local ack/replay。
6. **LRU 默认 128/45m**：只驱逐完全空闲且无订阅/审批/排队/子 Agent 的
   actor；软上限，重开从 SQLite 恢复。
7. **零迁移**：schema 保持 v5；需要新表/列时停止并重新评审。
8. **Windows 修复用单引号 YAML**：`config.example.yaml` 中
   `${SHELTON_HOME}` 全部改为单引号，避免 Windows 路径反斜杠被双引号转义。
9. **本地同步边界延续**：ACP/Web 不写 inbox/outbox，不承诺断线重放；外部
   渠道与 internal origin 的持久保证不变。

---

## 28. 架构变更提案：v1.3 可靠运营（M7）

> 状态：2026-12-03 设计冻结，经用户确认。实现任务见 `PLAN.md` M7；本节
> 不改变 v1.2 已发布行为，所有新行为在 M7 任务中落地。

**版本定位**：v1.2 解决了“多入口与本地连续性”，但日常运营仍有三类缺口：
`config.yaml` 中已有的预算上限只展示不执行；会话只能创建与检索，不能安全
清理；运行状态只能通过 `/healthz` 和 Dashboard 轮询，缺少标准指标与可调
阈值。v1.3 不增加新入口、新平台或新 Provider，也不新增数据库迁移，而是把
已有能力变成可依赖的运营面：**预算可停止、会话可清理、状态可采集、阈值可
配置**。

### 28.1 目标、范围与约束

**P0（v1.3 发布阻塞）**：

1. 预算硬保护：执行 `agent.max_tokens_per_turn` 与
   `agent.max_cost_per_session_usd`，覆盖 chat、serve、gateway、cron 与
   subagent。
2. 会话生命周期：`shelton session list/show/delete`；离线、可预演、可审计的
   会话级删除。
3. 指标与可配置限制：`GET /local/metrics` 的 Prometheus 文本暴露；gateway
   限流、队列容量、健康阈值与保留期可配置，默认值不变。

**P1（可在 v1.3 内完成；延期需用户明确同意）**：

4. 保留期与磁盘治理：artifact TTL、审计日志保留、cron run 保留与 `doctor`
   容量报告。
5. 入口命令对齐：attach 增加 `/compact`、`/skills`、`/memory`。

**仅评估、不在 v1.3 实现**：

- 删除 v1.0 本地同步请求/响应路径（legacy path）。v1.3 继续保留，指标用于
  评估真实使用；删除需要单独设计变更与回滚说明。

**补充交付（2026-12-04 用户确认）**：

- ACP `session/load`/历史重放从评估项提前实现，修复编辑器在 ACP 进程重启
  后无法恢复会话的问题；契约见 §27.3.7，零迁移，不改变 Local API 的写路径。

**约束**：

- 零迁移：schema 保持 v5；v1.2 与 v1.3 二进制可互相打开数据库。
- 不新增第三方依赖；Prometheus 文本格式手写，不引入
  `prometheus/client_golang`。
- 单运行时、单写者、会话串行不变量不变；指标采集不得创建会话、触发 turn
  或写数据库。
- 预算、删除与指标不得记录 prompt、消息正文、工具参数或密钥。
- 新配置键只做加法。v1.2 使用严格 YAML 解码，回滚前必须移除 v1.3 专属键；
  数据库无需降级。

### 28.2 预算硬保护

#### 28.2.1 语义与配置

复用已有配置键，不新增预算字段：

- `agent.max_tokens_per_turn`：默认 `120000`，必须 `> 0`。这是每个 turn
  所有模型调用的 token 上限。
- `agent.max_cost_per_session_usd`：默认 `5`，必须 `>= 0`；`0` 表示关闭
  成本上限（只保留 token 上限）。

冻结以下定义：

- **turn**：一次 `Runner.RunTurn`，从用户消息开始，到最终 assistant 消息或
  终止状态结束；包含所有工具迭代。
- **token 消耗**：turn 内所有模型调用（含 preflight/mid-turn 压缩摘要）的
  `Usage.Total()` 之和，即 `InputTokens + OutputTokens`。适配器已把缓存
  读写归一到 `InputTokens`，把 reasoning 归一到 `OutputTokens`；不得再次
  累加 `CacheReadTokens`/`CacheWriteTokens`/`ReasoningTokens`，避免重复
  计数。
- **成本消耗**：逻辑会话（conversation）内所有 turn、所有压缩段的
  `Usage.CostUSD` 之和。键名保留 `max_cost_per_session_usd` 以保持兼容，
  但语义按 conversation 执行：压缩创建的新 session 段仍属于同一
  conversation，预算不因压缩重置；`/new`、cron run 与每个 subagent 任务
  都是新 conversation，从零开始。
- v1.3 不对父 conversation 汇总 subagent 子 conversation 的成本；每个子
  conversation 各受一份预算约束。这是已知限制，树级预算留后续版本。
- 预算检查发生在模型调用边界，不在流式输出中途；单次调用可以越过上限。
  越过之后不得再发起新的模型调用或执行新的工具调用。

#### 28.2.2 执行点与终止语义

预算在 `agent.Runner` 内统一执行，因此所有入口自动覆盖：

1. **turn 开始**：若成本上限 `> 0`，先读取该 conversation 的已累计用量
   （`usage_events` 按 `sessions.conversation_id` 汇总，含压缩段）。读取
   失败时 turn 以存储错误失败，不得按 0 继续。
2. **每次模型调用前**：若 token 或成本已达到/超过上限，立即以
   `budget_exceeded` 终止。此时历史尾部是用户消息或工具结果，追加一条
   确定性的 assistant 预算摘要消息关闭本轮，保证消息序列合法。
3. **每次模型响应后**：先记录 usage，再累加 turn 与 conversation 消耗。
   - 响应无工具调用：这是最终答复，turn 完成（`completed`），同时发出
     预算警告/审计；预算仍对后续 turn 生效。
   - 响应有工具调用且已越界：不执行这些工具；按取消路径持久化 assistant
     tool-call 消息与全部 `CANCELED` 工具结果，再追加预算摘要，turn 以
     `budget_exceeded` 结束。
4. **预算摘要**：确定性英文文本，只含上限类型、已用量与上限，不含任何
   prompt/回复内容。复用已有的 `TurnStatusBudgetExceeded`（原先用于迭代
   上限），不新增 schema 状态。

`max_iterations` 的既有迭代预算保持独立；先触发者生效。

#### 28.2.3 警告、未知定价与审计

- 达到上限的 80%（token 按 turn，成本按 conversation）时发出一次
  `budget.warning` 事件与审计行；每个 turn、每个维度最多一次。事件只含
  dimension/used/limit/percent。
- 越界终止写 `budget.exceeded` 审计行与进程内指标计数；不含正文。
- 模型没有配置 pricing 时，`EstimateCost` 返回 0，成本上限不可信：
  token 上限继续执行；发出 `budget.cost_unknown` 警告（每 turn 最多一次）。
  `shelton doctor` 在成本上限 `> 0` 时检查默认、fallback 与 auxiliary
  模型是否有 pricing，缺失则 warn，不阻断启动。
- 预算状态不落新表；conversation 累计成本每次 turn 从 `usage_events`
  读取，已有 usage 记录是唯一事实源。

#### 28.2.4 验收

- token 上限的精确边界（等于、超过 1 token）、多次模型调用累计、工具
  调用越界后不执行工具且序列合法。
- 成本上限跨 turn、跨压缩段累计；`/new`、cron 与 subagent 各自独立；
  0 表示关闭成本上限。
- 80% 警告每 turn 每维度一次；未知定价降级为 token 保护并有 doctor 警告。
- chat、serve、Telegram/Webhook、cron、subagent 各入口的 app 级测试；
  并发/取消通过 `-race`。
- 审计与事件不含 prompt、回复或工具参数。

### 28.3 会话生命周期

#### 28.3.1 CLI

沿用 `shelton session` 命令组：

```bash
shelton session list [--limit N] [--source S] [--json]
shelton session show <session-id|session-key> [--json]
shelton session delete (--session <session-id|session-key> | --conversation <id>) \
  --yes [--dry-run] [--json]
```

- `list`：默认 20 条，上限 200；输出 session id、conversation id、source、
  model、状态、消息数、tokens、成本、起止时间与绑定 key。不输出消息正文。
- `show`：解析 session id 或绑定 key，输出同一组元数据加 usage 汇总、
  binding 与压缩/子会话血缘；不打印 transcript。
- `list`/`show` 使用只读连接（`OpenReadOnly`），可在 `serve` 运行时执行，
  不取 profile 锁、不写数据库。
- `delete` 必须独占 profile 锁，因此要求先停止 `serve`；锁冲突沿用既有
  PID 提示。缺 `--yes` 时拒绝执行；`--dry-run` 只打印将删除的行数，退出 0
  且不写数据库。
- 退出码沿用 CLI 约定：成功 0，运行错误 1，参数错误 2。

#### 28.3.2 删除级联

删除以 **conversation** 为单位，而不是单个 session 段。解析目标：

- `--session <id>`：由 `sessions.conversation_id` 得到 conversation。
- `--session <key>`：由 `session_bindings` 得到 conversation。
- `--conversation <id>`：直接使用。

在单个写事务内按外键安全顺序执行：

1. 计算受影响的 conversation 集合：目标 conversation，以及通过
   `conversations.parent_conversation_id` 或
   `subagent_jobs.child_conversation_id` 关联的子孙 conversation（当前
   深度为 1）。
2. 检查所有相关的 `subagent_jobs`：任一状态为 `queued` 或 `running` 时
   拒绝删除（返回结构化冲突错误），不产生部分删除。
3. 删除 `approvals`、`tool_audit` 中属于受影响 session 的行；这些是会话级
   操作记录。
4. 删除 `usage_events`、`session_bindings`（按 conversation）、
   `gateway_bindings`（按受影响 session key）。
5. `cron_runs.session_id` 置 `NULL`，保留 run 历史，避免悬空引用。
6. 删除 gateway 队列：受影响 session key 的非终态
   `gateway_inbox`/`gateway_outbox` 行存在时拒绝；终态行随删除一起清理，
   避免 payload/envelope 中的正文残留。
7. 删除 `subagent_jobs` 行（所有相关 job 必须已终态）。
8. 先删除 `messages`（FTS 触发器同步清理
   `messages_fts`/`messages_fts_trigram`），再按会话/压缩血缘从深到浅删除
   `sessions`（满足 `parent_session_id` 自引用外键），最后删除
   `conversations`。
9. 校验受影响行已清零；提交后写 `session.deleted` 审计行（conversation/
   session id、各表删除计数，不含正文）。

保留项：`gateway_principals`、`gateway_events`（仅观测摘要与 session key，
不含 payload/正文）、cron job 本身与 cron run 历史。删除不可恢复；CLI 在
执行前提示可先 `shelton backup`。

#### 28.3.3 安全、并发与零迁移

- `serve` 运行时删除会被 profile 锁拒绝；不做在线删除，避免与 actor、
  队列 worker 和审批竞争。
- 所有选择与删除参数化；会话 key/id 严格校验；`--dry-run` 与删除使用同一
  选择逻辑，防止预演与执行不一致。
- 删除后同一 route 的下一条消息会因 binding 已删除而新建 conversation；
  这是预期行为。
- 全部使用既有表，无迁移；删除后的数据库仍可被 v1.2 打开。

#### 28.3.4 验收

- `list/show` 在 `serve` 运行时只读可用；`delete` 在 `serve` 运行时被拒绝。
- `--dry-run` 不产生任何写入；缺 `--yes` 拒绝。
- 级联正确：消息与 FTS 不再命中、usage 汇总归零、绑定删除、cron run
  session_id 置空、子 Agent 终态可删、非终态拒绝。
- 审计行不含正文；删除后数据库可被 v1.2 二进制打开；备份/恢复不受影响。
- 事务失败无部分删除；并发测试通过 `-race`。

### 28.4 Prometheus 指标

#### 28.4.1 端点与格式

- `GET /local/metrics` 挂在既有 Local API 上，认证与监听方式不变：配置
  token 时要求 bearer（TCP 仅回环；Unix socket 本地部署可无 token，与现有
  端点一致）。Dashboard 不能绕过该认证读取。
- 返回 `text/plain; version=0.0.4; charset=utf-8`，标准 `# HELP`/`# TYPE`
  与 `name{labels} value` 行；手写 exposition，不新增依赖。
- 采集只读：Runtime 内存计数 + `Store` 聚合查询 + gateway 统计；不创建
  session、不触发 turn、不写数据库。每次采集总超时 5 秒。
- 单个数据源失败时跳过该组指标并递增
  `shelton_metrics_collect_errors_total{source}`，仍返回 200；认证失败仍为
  401。进程内计数器在重启后归零，文档明确。

#### 28.4.2 指标集（冻结名称与标签）

| 指标 | 类型 | 标签 | 含义 |
|---|---|---|---|
| `shelton_build_info` | gauge | `version`,`commit` | 恒为 1 |
| `shelton_uptime_seconds` | gauge | — | 进程运行时长 |
| `shelton_sessions_active` | gauge | — | 常驻 actor 数 |
| `shelton_sessions_over_cap` | gauge | — | 超过 LRU 软上限的 actor 数 |
| `shelton_sessions_evictions_total` | counter | — | LRU 驱逐总数 |
| `shelton_turns_total` | counter | `status` | turn 终态计数 |
| `shelton_budget_warnings_total` | counter | — | 80% 警告次数 |
| `shelton_budget_exceeded_total` | counter | — | 预算终止次数 |
| `shelton_gateway_inbox_messages` | gauge | `status` | 持久 inbox 按状态计数 |
| `shelton_gateway_outbox_messages` | gauge | `status` | 持久 outbox 按状态计数 |
| `shelton_gateway_oldest_pending_seconds` | gauge | `queue` | 最老非终态等待时长 |
| `shelton_gateway_channels` | gauge | `channel`,`healthy` | 已启用渠道健康 |
| `shelton_gateway_rate_limited_total` | counter | — | 入站限流次数 |
| `shelton_cron_jobs` | gauge | `state` | active/paused 任务数 |
| `shelton_metrics_collect_errors_total` | counter | `source` | 采集失败次数 |

- 标签值只能是固定枚举、配置枚举或构建信息；禁止 session key/id、
  conversation id、principal id、chat id、消息内容或模型名。状态集合来自
  既有状态机，新增状态时同步指标。
- 控制面关闭时不输出 gateway 指标；其余指标仍可用。cron 关闭时省略
  cron 指标。

#### 28.4.3 验收

- 认证、方法限制、Content-Type 与文本格式可被解析；标签不含用户标识。
- 指标值与真实 store/runtime 状态一致（inbox/outbox 各状态、cron
  暂停/启用、actor 数、turn 计数、预算计数）。
- 控制面/cron 关闭时指标集正确降级；单个采集失败不导致整个 scrape 失败。
- 采集不产生数据库写入或 turn；并发 scrape 通过 `-race`。

### 28.5 可配置限流、容量与保留

新增嵌套配置，默认值等于 v1.2 的硬编码常量：

```yaml
gateway:
  control_plane:
    enabled: true
    limits:
      principal_per_minute: 60
      channel_per_minute: 120
      limiter_max_keys: 10000
      inbox_capacity: 10000
      outbox_capacity: 10000
      backlog_warn: 8000
      oldest_pending_warn_seconds: 300
      inbox_terminal_retention_days: 7
      inbox_unknown_retention_days: 30
      outbox_sent_retention_days: 7
      outbox_terminal_retention_days: 30
      event_retention_days: 7
      event_max_rows: 100000
```

- `0` 表示使用默认值（与既有 config 约定一致）；负数、超出范围（例如
  容量 1–200000、每分钟 1–10000、保留 1–3650 天、`event_max_rows`
  1–1000000）在 `config validate` 拒绝。
- 应用到 `InboundLimiter`、`CreateGatewayInbox/Outbox` 的 capacity、
  `/healthz` 积压阈值与 `RecoveryCoordinator` 的 `RetentionPolicy`。
- 控制面关闭时行为不变：不启用限流、不启动队列 worker、健康检查不新增
  gateway 项。
- v1.2 严格 YAML 会拒绝新键；回滚前移除 `gateway.control_plane.limits`。

### 28.6 保留期与磁盘治理（P1）

- **artifact**：`context.artifact_ttl_days`（默认 30，0 关闭）终于生效。
  `serve` 与 standalone chat 启动后及每 6 小时清理 `<home>/artifacts` 下
  mtime 超过 TTL 的普通文件；跳过符号链接与非普通文件；失败只 warn。
- **审计日志**：新增 `logging.audit_retention_days`（默认 30，0 使用默认）；
  只删除 `audit-YYYY-MM-DD.jsonl` 历史文件，不删除当天文件；启动与每日
  执行。
- **cron run**：新增 `cron.run_retention_days`（默认 90，0 使用默认）；只
  删除已终态 run，保留 job 与最近一次结果；启动与每日执行。
- **doctor**：`shelton doctor` 增加只读容量报告（DB+WAL、artifacts、审计
  日志、checkpoints 的大小与最大目录），超过阈值 warn，不自动删除。
- 所有 prune 使用有界批量（每批 1000 行）与短事务，失败 best-effort 并
  审计；不自动删除 messages、usage_events、sessions 或 MEMORY/USER。

### 28.7 入口命令对齐（P1）

- attach 经既有 `POST /local/sessions/{key}/commands` 增加 `/compact`、
  `/skills`、`/memory`：`/compact` 走 Runtime Actor 的 idle-only 压缩；
  `/skills`/`/memory` 只读返回当前冻结快照摘要。
- 不新增 Local API 端点或 SSE 事件；继续使用 `CommandResponse.text` 展示。
- `/model` 与 `/resume` 涉及切换 session/重建 Runner，v1.3 继续只在
  standalone chat 提供；在文档与 `/help` 中明确。
- ACP 不转发斜杠命令，保持 v1.2 语义。

### 28.8 仅评估项

- **legacy 本地同步路径**：`gateway.control_plane.enabled=false` 的旧路径
  在 v1.3 继续保留，避免一次发布同时改变数据路径与运营面。M7-03 的指标
  与 M7-06 回归用于评估真实使用；删除需要单独设计变更、迁移与回滚说明。
- （已移除）ACP `session/load` 于 2026-12-04 经用户确认提前实现，见
  §27.3.7 与 §28.1 补充交付；不再作为 v1.4 评估项。

### 28.9 验收标准

1. 预算：token/成本上限在所有入口强制执行；边界、累计、压缩段、子
   Agent、未知定价、警告与审计符合 §28.2；越界后不再调用模型或工具。
2. 会话：`list/show` 可在 serve 运行时只读使用；`delete` 离线、需
   `--yes`、支持 `--dry-run`；级联、FTS、绑定、cron、子 Agent 与审计符合
   §28.3；失败无部分删除。
3. 指标：`/local/metrics` 认证、格式、标签基数与降级符合 §28.4；值与真实
   状态一致；采集无写入。
4. 配置：新限流/容量/保留键默认值与 v1.2 行为一致；非法值拒绝；控制面/
   cron 关闭行为不变。
5. P1：artifact/审计/cron run 保留与 doctor 容量报告可用且安全；attach
   命令对齐；若延期，必须在发布说明与 `PLAN.md` 明确记录并经用户同意。
6. 零迁移：schema 仍为 v5；v1.2 与 v1.3 数据库互开；备份/恢复通过。
7. 回归与门禁：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat
   不回归；`make check`、未缓存 `go test -race ./...`、`make m7-gate`、
   15s soak、安全语料与 Markdown 检查通过；无已知 P0。
8. 文档：预算语义、删除级联与不可恢复性、指标名称/标签、新配置键、
   回滚前置条件与未实现项更新；不宣称未实现能力。
9. ACP `session/load`：能力广告、只读存在性探测、workspace/mcpServers
   校验、有界重放、未知 id 不创建会话与旧 `serve` 的 `-32001` 符合
   §27.3.7；`make m6-gate` 与 ACP/attach 回归通过。

### 28.10 非目标

- 新消息平台/Provider、Web 搜索/抓取、多模态输入、远程 MCP、子 Agent
  深度/树级预算、多租户/RBAC、Windows 命名管道。
- 删除 legacy 本地同步路径、ACP 命令转发、`session/resume`。
- serve 运行期间的在线会话删除、自动删除用户消息/usage/记忆。
- Prometheus 服务端、pushgateway、OpenTelemetry 或新第三方依赖。
- 新的数据库表、列、索引或迁移。

### 28.11 决策记录

1. **执行既有预算键，不新增预算配置**：`max_tokens_per_turn` 按 turn，
   `max_cost_per_session_usd` 按 conversation（压缩不重置）；`0` 关闭成本
   上限，token 上限不可关闭。
2. **模型调用边界检查**：允许单次在途调用越过上限，但越界后不得再调用
   模型或执行工具；最终答复可完成，工具越界以 `budget_exceeded` 终止。
3. **复用 `budget_exceeded` 状态**：不新增 schema 状态；预算摘要是确定性
   assistant 消息，保证序列合法。
4. **会话删除以 conversation 为单位且仅离线**：避免与 actor/队列竞争；
   预演与执行共享选择逻辑；删除不可恢复，审计不含正文。
5. **指标手写、低基数、部分成功**：不引入 Prometheus 依赖；无用户标识
   标签；单源失败只跳过该组并计数，不使整个 scrape 失败。
6. **限制配置零值即默认**：保持现有硬编码默认值不变；非法/越界值拒绝
   启动；回滚需移除新键。
7. **P0 阻塞发布，P1 可经确认延期**：保证 v1.3 的核心承诺不被运营打磨
   拖累。
8. **零迁移**：所有新能力复用既有表；需要新表/列时停止并重新评审。
9. **legacy 删除延后，ACP `session/load` 提前**：legacy 路径 v1.3 只评估；
   ACP `session/load` 因编辑器重启不可恢复的缺陷于 2026-12-04 经用户确认
   提前实现（§27.3.7），仅复用只读 Local API，不改变写路径。
10. **per-session workspace 为后续补充**：单进程多 workspace 与
    `session/load` 按保存目录恢复在 v1.3 经用户确认实现（§29），不改变
    ACP 瘦客户端、Local API 写路径与零迁移约束。

---

## 29. 架构变更提案：per-session workspace（M7-08）

> 状态：2026-12-05 经用户确认设计并实现。用户选择：workspace 边界采用
> **配置白名单**（`agent.workspace_roots`，默认仅 `agent.workspace`）；
> 切换语义采用 **按 session 固定 + `session/load` 恢复**（session 内不支持
> 中途改 cwd）。零迁移，schema 保持 v5。

### 29.1 目标与边界

**目标**（借鉴 Hermes 的 per-session cwd）：一个 `shelton serve` 进程同时
服务多个 ACP session，每个 session 以自己的工作目录运行文件/终端工具；
cwd 随 session 持久化、在 `session/load` 与运行时重启后恢复，并在同一
session 的后续 prompt 中保持不变。

**边界**：

- workspace 只影响文件工具、终端/进程工具、项目上下文发现与 checkpoint
  根；不改变模型、记忆、技能、MCP 配置或 gateway 身份。
- workspace 必须在 `serve` 启动时配置的白名单内；ACP 编辑器不能指定任意
  目录，也不能把 `serve` 变成可读写整台机器的代理。
- 一个 session（conversation）的 workspace 创建后固定；`/new` 为同一 key
  创建新 conversation 时沿用该 key 当前 workspace。跨 session 的切换由
  编辑器新建/加载不同 ACP session 完成。
- 不实现 `terminal` 工具的 `cd` 持久化、每 session MCP、每 session 记忆/
  技能或远程（SSH）workspace。

### 29.2 配置与解析

```yaml
agent:
  workspace: "/srv/shelton/workspace"   # 默认 workspace，始终允许
  workspace_roots:                      # 额外的允许根（绝对路径）
    - "/home/me/projects"
    - "/srv/work"
```

- `agent.workspace_roots` 为新增可选列表，默认空；每项必须是绝对路径
  （`config validate` 拒绝相对路径/空项）。`agent.workspace` 始终隐含在
  白名单中。
- 解析规则：请求值必须非空绝对路径；`filepath.Clean` → `EvalSymlinks` →
  `Stat` 必须为目录 → `Abs/Clean`。解析后的路径必须等于某个允许根或位于
  其子目录（路径组件边界比较，非字符串前缀）。
- 空请求选择默认 workspace。相对路径、不存在路径、普通文件、符号链接
  逃逸到白名单外一律拒绝（`INVALID_INPUT`）。
- 启动时对白名单做宽松规范化（可解析则折叠符号链接）；目录缺失不阻止
  启动，但使用时会 fail closed。
- Windows 下路径比较按大小写不敏感处理（与文件系统语义一致）。

### 29.3 持久化与生命周期

- 复用 `conversations.metadata`（既有 JSON/键值列）保存
  `"workspace": "<canonical absolute path>"`；零迁移。无该键的旧
  conversation 视为默认 workspace，保持向后兼容。
- `Runtime.OpenSession(ctx, key, workspace)` 是唯一按 workspace 创建会话的
  入口：
  - key 未绑定：在请求 workspace（空则默认）创建 conversation/session，
    写入 metadata，并返回 `SessionStatus.Workspace`。
  - key 已绑定且请求为空或与保存值相同：按保存 workspace 重开。
  - key 已绑定且请求不同：返回 `CONFLICT`（HTTP 409），不移动会话。
- 重开时重新校验保存值：若目录已删除或不再位于白名单，返回
  `INVALID_INPUT` 并 fail closed，不静默退回默认目录。
- `NewSession`（`/new`、ACP 对已有 key 的 `session/new`）沿用该 key 当前的
  workspace（驻留 actor 或持久 binding 的 conversation metadata），避免
  `/new` 静默切回默认目录。
- LRU 驱逐后重开、`serve` 重启后恢复均走同一 metadata；历史消息不因
  workspace 变化迁移或复制。

### 29.4 每 workspace 工具栈

- 每个规范化 workspace 拥有独立工具栈：执行环境（local/docker）、
  checkpoint manager、process manager、工具 registry 与冻结 `tool.Set`。
  Docker 后端因此为每个 workspace 维护自己的容器。
- 默认 workspace 复用 `serve` 启动时构建的工具栈（共享、不参与引用计数，
  `Runtime.Close` 最后统一关闭）。
- 非默认栈按 canonical path 缓存并引用计数：第一个 session 创建，后续
  session 共享；最后一个 session 关闭/被 LRU 驱逐时立即关闭进程管理器与
  执行环境（容器）。并发构建同一 workspace 时只有一个栈胜出，另一个被
  关闭回收。
- MCP server 是进程级资源：非默认栈注册共享的 MCP manager，不重复启动
  server；`Runtime.Close` 只关闭一次。
- 运行时重启后栈按需重建；checkpoint 目录按 workspace key 隔离，回滚只
  影响该目录。
- 已知限制：subagent、cron 与 standalone chat 仍运行在默认 workspace；
  ACP session 的 `cwd` 不改变它们。每 session MCP 与远程 workspace 不在
  本变更内。

### 29.5 Local API 与 ACP 契约

- 新增 `POST /local/sessions/{key}/open`，body `{"workspace": "<abs>"}`：
  - 成功 200 返回与 `GET /local/sessions/{key}` 相同的 `SessionStatus`
    （新增加法字段 `workspace`）。
  - 越界/非法路径 `400`；已绑定不同 workspace `409`；未知 JSON 字段
    `400`；认证与既有 Local API 相同。
- `GET /local/sessions/{key}` 的 `SessionStatus` 增加 `workspace`（加法
  字段，旧客户端忽略）；`/local/health.workspace` 仍表示默认 workspace。
- ACP `session/new`：
  - 校验 `cwd` 为绝对、可解析、`mcpServers` 为空后，调用
    `POST /local/sessions/{key}/open`。
  - 成功时返回的 `_meta["shelton.workspace"]` 使用 runtime 解析后的规范
    路径。
  - 连接的旧 `serve` 无该端点（404）时，只有当 `cwd` 等于
    `/local/health.workspace` 才降级接受；否则返回 `-32001`（不支持
    per-session workspace），不静默忽略 `cwd`。
- ACP `session/load`：
  - `cwd` 仍须为绝对、可解析、`mcpServers` 为空；存在性探测后读取
    `SessionStatus.Workspace`（旧 runtime 无该字段时回退 health workspace）。
  - `cwd` 与保存 workspace 不一致返回 `-32602`（不得把一个项目的历史
    静默运行在另一个目录）。
  - 恢复后的 session 使用保存的 workspace，而不是编辑器当前目录。
- 其他入口：CLI/chat/attach/gateway 继续使用默认 workspace；本地同步边界
  （§26.18.9）不变。

### 29.6 安全模型

- 白名单由 operator 在 `config.yaml` 配置，`serve` 侧强制执行；ACP 桥只做
  路径可用性预检，不能放宽边界。
- 符号链接先解析再比较；白名单内的符号链接别名指向白名单外时拒绝。
- 只接受已存在的目录；不接受相对路径（避免依赖 `serve` 进程 cwd）。
- 持久化 workspace 在每次重开时重新校验；目录被移出白名单或删除时
  fail closed，不自动回退。
- `terminal.backend=ssh` 不暴露本地 workspace，ACP 继续返回 `-32001`。
- workspace 只在进程内与 conversation metadata 中出现；不写日志正文、
  不含密钥；工具参数与文件内容仍按既有审批/硬黑名单/PathGuard 处理。
- 每 workspace 的 checkpoint/审计仍使用既有脱敏与配额规则。

### 29.7 验收标准

1. 白名单：默认根、允许根、子目录、符号链接别名可用；白名单外、相对
   路径、缺失目录、普通文件、符号链接逃逸均结构化拒绝。
2. 单进程多 session：同一 `serve` 的两个 session 在各自目录执行
   `terminal`（如 `pwd`），得到不同结果且共享同一 runtime。
3. 持久化与恢复：workspace 写入 conversation metadata；`serve` 重启后
   `SessionStatus.Workspace` 与工具执行目录不变；旧 conversation 回退默认。
4. 固定语义：`/new` 沿用 workspace；对已绑定 key 请求不同 workspace 返回
   conflict；持久保存值失效时 fail closed。
5. 资源：默认栈共享；非默认栈按 workspace 复用、最后一个 session 释放时
   关闭；LRU 驱逐后栈被清理并可重建；并发构建无泄漏；`-race` 通过。
6. ACP：`session/new` 使用 editor `cwd`，`session/load` 要求 cwd 与保存
   workspace 一致，旧 `serve` 的降级路径明确报错；无 ACP 侧白名单绕过。
7. 零迁移：schema 仍 v5；v1.2/v1.1 数据库直接可用；备份/恢复与 `doctor`
   通过。
8. 回归与门禁：CLI/attach/gateway/cron/subagent/Web chat 行为不回归；
   `make check`（含全量 `-race`）、`make m6-gate`、安全语料与 Markdown
   检查通过；文档不宣称每 session MCP/subagent/cron workspace。

### 29.8 非目标

- session 内 `cd`/切换 workspace、跨 key 共享可写状态或自动迁移历史。
- 每个 workspace 独立的模型、记忆、技能、MCP server 或 gateway 身份。
- cron/subagent/standalone chat 的 workspace 选择；SSH 后端的 ACP。
- 新表/列/索引/迁移；Windows 命名管道或远程 ACP。
- 把 workspace 当作授权边界以外的安全沙箱：同一 OS 用户仍可访问其有权限
  的路径，白名单只是 Agent 的工具根约束。

### 29.9 决策记录

1. **白名单而非任意 cwd**：编辑器可指定目录，但必须在 operator 配置的
   根内；默认只有 `agent.workspace`，保持既有安全默认值不变。
2. **按 session 固定、`load` 恢复**：避免会话中途换目录导致文件历史与
   checkpoint 混淆；编辑器通过新建/加载不同 session 切换项目。
3. **metadata 持久化而非新表**：`conversations.metadata` 已存在且随
   conversation 级联；零迁移、旧数据库直接兼容。
4. **每 workspace 工具栈、进程级 MCP**：执行环境/checkpoint/进程管理器
   必须随目录隔离，否则容器与后台进程会串项目；MCP server 启动昂贵且
   与目录无关，保持进程级共享。
5. **默认 workspace 栈共享**：保持 CLI/gateway 等既有入口零行为变化，
   避免为默认目录重复建环境。
6. **冲突而非自动迁移**：已绑定 key 请求不同 workspace 返回 409；
   持久值失效 fail closed，绝不静默把历史搬到别处。
7. **零迁移**：需要新表/列时停止并重新评审。

---

## 30. 架构变更提案：v1.4 会话连续性与统一入口（M8）

> 状态：2026-12-06 经用户确认设计。范围选择 P0+P1 全做；外部渠道内容型
> 命令仅限私聊；在线删除使用显式 `--online`；会话标题默认确定性回退，
> 配置 `auxiliary.title` 时再用辅助模型优化。零迁移，schema 保持 v5；
> 零新增配置键。

### 30.1 目标与边界

**目标**：不改变 Agent 内核与安全默认值，把已有会话能力在所有入口上
对齐。

- 只读操作不阻塞运行中的 `serve`。
- attach、ACP、Web chat 与外部 gateway 共享同一命令语义。
- 补齐会话恢复、模型切换、技能重载与在线删除。
- 外部渠道按聊天类型收敛内容暴露。
- 提供 gateway 事件的只读 SSE 流。
- 为交互会话生成稳定标题，改善会话列表可读性。

**边界**：

- 不增加渠道、Provider、工具或 MCP 能力。
- 不新增表、列、索引或迁移，不新增配置键。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径约束与密钥处理。
- 不实现运行中删除、带订阅者删除、排队消息持久化或轮次间后台压缩。

### 30.2 版本约束与兼容

- schema 保持 v5；v1.2/v1.3/v1.4 数据库直接互开。
- 唯一激活的既有配置项是 `auxiliary.title`；其余功能不需要新配置。
- Local API 只做加法；`session list/show` 增加可选 `title` 字段。
- CLI 只做加法：`attach --resume`、`session delete --online`。
- 行为变化仅三处，必须写入 CHANGELOG 与 limitations：
  1. `session search` 在 serve 运行时只读可用；
  2. 外部群聊拒绝 `/memory`、`/skills`、`/skills reload`、`/model`；
  3. 在线删除仅在显式 `--online` 时使用。
- v1.3 二进制可打开 v1.4 profile：忽略标题元数据；回滚无需删除配置键。

### 30.3 只读会话检索

`SessionSearchCLI` 改为只读路径，与 `session list/show` 一致：

- `config.Load`（不做完整校验，provider 密钥临时缺失不影响检索）；
- `sqlite.OpenReadOnly`（`mode=ro` + `query_only`）；
- 不取 profile 锁、不调用 `EnsureDirs`、不写数据库。

查询语义、FTS/trigram/LIKE 路由、过滤、游标、排序、`--json` 与退出码
不变。serve 持锁期间可直接搜索；数据库损坏仍 fail-closed。

### 30.4 统一命令面与 attach 恢复

#### 30.4.1 会话解析端点

```http
GET /local/sessions/resolve?session_id=<session-id>
Authorization: Bearer <token>
```

- 200：`{session_id, session_key, source, status, active}`；`session_id`
  为跟随压缩后的 active 段 ID。
- 404：会话不存在。
- 409：会话存在但没有可附着的 active binding（已结束或不可恢复）。
- 400：缺少或非法 `session_id`。
- 只读：不创建 actor、不创建会话、不写 binding、不产生 turn。
- 复用 `Store.ShowSession` 的 id/key 解析与 Runtime 的 active 段跟随；
  session key 必须以渠道前缀开头，因此字面量路径 `resolve` 不会与合法
  key 冲突。

#### 30.4.2 `attach --resume`

- 新增 `shelton attach --resume <session-id>`，与 `--session` 互斥。
- 启动时经 resolve 端点解析当前 key，之后沿用既有 SSE、审批、重连与
  session key 保持逻辑。
- serve 不可达：提示先启动 `shelton serve`，退出 1。
- 404/409：退出 1，不创建新会话。
- attach 仍不打开 SQLite、不取 profile 锁。

#### 30.4.3 `/model`

本地命令面新增 `/model [name]`，attach、ACP、Web chat 与外部私聊继承：

- 无参数：显示当前 session model。
- 有参数：仅 idle 且无排队；目标必须能通过 `router.Resolve`；重建该
  session 的 Runner 并重启空闲 Actor，把目标写入当前 active 段的
  `sessions.model`；下一轮生效。
- 不重建系统 prompt 快照，不改变历史、fallback 链或工具集。
- 失败（未知模型、非 idle、重建失败）返回稳定拒绝文本，状态不变。
- 审计 `session.model.changed`，只含 from/to 模型名与 session id。
- 实现通过 Runtime per-session 生命周期锁串行化；切换期间新的 Submit
  返回 conflict，不排队到旧 Actor。

#### 30.4.4 `/skills reload`

- 仅 idle 且无排队；经 `Runner.ReloadPrompt` 重建并持久化 prompt 快照；
  下一轮生效。
- 不改变历史、工具集或审批状态；非 idle 返回既有 idle-only 拒绝。
- 与 turn 通过 per-session 生命周期锁串行化。
- attach、ACP、Web chat 与外部私聊继承；standalone chat 行为不变。

#### 30.4.5 渠道命令策略

外部渠道按 `content.metadata.chat_type` 收敛；本地、ACP 与 Web chat 不受
限制：

| 命令 | 本地/ACP/Web | 外部私聊 | 外部群聊 |
|---|---|---|---|
| `/new` `/stop` `/status` `/queue` `/approve` `/deny` `/help` | 允许 | 允许 | 允许（现状） |
| `/compact` | 允许（idle） | 允许（idle） | 允许（idle） |
| `/skills` | 允许 | 允许 | 拒绝 private-only |
| `/memory` | 允许 | 允许 | 拒绝 private-only |
| `/skills reload` | 允许（idle） | 允许（idle） | 拒绝 private-only |
| `/model` | 允许（切换需 idle） | 允许（切换需 idle） | 拒绝 private-only |
| `/resume` | 仅 standalone chat | — | — |

判定在共享 `localCommandPlane` handler 内执行，不信任渠道自报身份。
`/resume` 不进入 attach 命令面；attach 用启动参数 `--resume` 恢复。

#### 30.4.6 继承关系

- ACP 与 Web chat 在控制面开启时已把所有斜杠命令转发到
  `POST /local/sessions/{key}/commands`，新增 handler 自动继承。
- 外部 gateway 控制面开启时共享同一 `localCommandPlane`，策略统一生效；
  控制面关闭时的 legacy Router 行为不变（仍不提供这些命令）。
- standalone chat 继续使用自己的命令实现，语义保持一致。

### 30.5 在线安全删除

#### 30.5.1 端点

```http
POST /local/sessions/{key}/delete
Authorization: Bearer <token>
Content-Type: application/json

{"confirm": true, "dry_run": false}
```

- serve 运行期间始终可用，不依赖 gateway 控制面开关。
- `dry_run=true`：调用既有 `PreviewSessionDelete`，零写入，返回同一
  结构；不需要 `confirm`。
- 真实删除要求 `confirm=true`；`--yes` 由 CLI 负责。
- 200：`{deleted, dry_run, counts, session_ids}`；计数与离线删除一致。

#### 30.5.2 前置条件与生命周期

全部满足才执行：

- actor 不存在或 idle；
- 无排队消息；
- 无 SSE 订阅者（attach/ACP/Web 连接期间拒绝）；
- 无 pending approval；
- 无未完成子 Agent 批次；
- 无非终态 gateway inbox/outbox 行（沿用 store 级联规则）；
- 该 key 没有正在进行的删除。

执行顺序：

1. Runtime 在 key 状态上标记 `deleting` 并从 session cache 移除 actor；
2. 新的 Submit/Subscribe/Command 对该 key 返回 `SESSION_DELETING`
   （HTTP 409 / 结构化错误）；
3. 调用既有单事务级联删除；
4. 逐表验证零残留；
5. 提交后写 `session.deleted` 审计（仅 ID 与计数，无正文）；
6. 清除标记。

失败时事务回滚、清除标记、惰性重建 actor，返回结构化错误，不留半删
状态。删除完成后，同一 key 的下一条消息创建全新会话。

#### 30.5.3 CLI

- `shelton session delete <session-id|key> --online [--dry-run] [--json]`：
  - 经配置的本地 API 地址（Unix socket 或回环 TCP + token 文件）调用
    端点；id → key 使用只读 `session show` 解析；
  - `--dry-run` 不需要 `--yes`；真实删除仍要求 `--yes`；
  - serve 未运行时提示改用离线模式。
- 不带 `--online` 保持离线行为：取独占 profile 锁，serve 运行中失败并
  提示停止 serve 或使用 `--online`。
- 不自动路由，避免误删运行中的会话。

### 30.6 Gateway 事件 SSE（P1）

```http
GET /local/gateway/events/stream?session=<key>&cursor=evt_<seq>
Authorization: Bearer <token>
Accept: text/event-stream
```

- 仅控制面开启时注册；关闭时 404。
- 先经既有 `EventCursor` 回放游标之后的事件，再增量跟随；内部每
  500ms–1s 轮询一页（最多 100 条）。
- 投影与 REST 完全一致：`seq/event_id/type/channel/session_key/summary/
  created_at`；不含 principal、inbox/outbox id、payload、附件或正文。
- `id: <seq>`、`event: gateway.event`，data 为 JSON；每 15 秒发送
  `: heartbeat` 注释。
- 游标被裁剪或超前时发送 `event: reset`，data 含 `oldest_seq/latest_seq`。
- 支持 `Last-Event-ID`，query `cursor` 优先。
- 只读、零写入；并发连接上限 16，超过返回 429；请求取消或 serve 关闭
  时连接结束。

### 30.7 自动会话标题（P1）

**生成**

- 触发：交互会话第一次成功产生最终 assistant 文本后；仅 `SourceCLI`
  （覆盖 CLI/ACP/Web/gateway 附着会话），排除 cron/subagent。
- 已存在非空 `conversations.metadata["title"]` 时绝不覆盖。
- `auxiliary.title` 已配置：取首条 user 与首条 assistant 文本（各截断
  2 KiB，复用既有清洗），调用辅助模型，要求单行 ≤40 rune；15 秒超时、
  不重试。
- 未配置或调用失败：确定性回退——首条 user 消息第一行，去控制字符，
  截断 40 rune；为空则跳过。
- 模型输出清洗：去换行/控制字符/引号，上限 60 rune；非法输出回退。
- 异步、每 conversation 单飞、best-effort；失败只记日志，不影响 turn。
- turn 以 `budget_exceeded` 结束时跳过，避免预算越界后继续调用。
- 若发生模型调用，usage 记入该会话（辅助 provider/model 定价），成本
  可见并计入后续 conversation 预算；未定价模型沿用 `budget.cost_unknown`
  语义。

**存储与展示**

- 写入 `conversations.metadata["title"]`，零迁移。
- `session list` 增加 title（文本列与 `--json` 字段）；`session show`
  增加 `title` 行/字段；Dashboard sessions 表增加标题列。
- v1.3 二进制忽略该元数据，不影响互开。

### 30.8 数据、配置与 API 汇总

| 项目 | v1.4 变化 |
|---|---|
| schema | 保持 v5 |
| 表/列/索引 | 无新增 |
| 持久化扩展 | `conversations.metadata["title"]` |
| 配置 | 无新增键；激活既有 `auxiliary.title` |
| Local API | `GET /local/sessions/resolve`、`POST /local/sessions/{key}/delete`、`GET /local/gateway/events/stream`；两个新命令 |
| CLI | `attach --resume`、`session delete --online`；`session list/show` 增加 title |

### 30.9 安全模型

- 新端点全部继承 Local API Bearer 认证，只监听既有 Unix socket 或回环
  TCP；不扩大网络暴露面。
- 在线删除是破坏性操作：端点要求 `confirm=true`，CLI 要求 `--yes`；
  有活跃 turn、订阅者、审批或非终态队列时整体拒绝；提交后写无正文审计。
- 外部渠道内容型命令仅私聊可用；群聊拒绝不泄漏记忆、技能或模型配置。
- SSE 只输出固定观测投影，不含正文、principal 或队列 payload。
- 标题生成与压缩摘要同属辅助模型信任边界：对话内容会发送到配置的
  `auxiliary.title` Provider；未配置时不产生模型调用。
- 所有命令输出继续按既有 64 KiB 清洗/截断规则投递。

### 30.10 验收标准

1. serve 持锁时 `session search` 返回结果，且不产生数据库写入。
2. `attach --resume` 能解析压缩后的 active 子段并继续对话；未知 id 不
   创建会话；serve 不可达时明确报错。
3. `/model`：运行中拒绝；空闲切换后下一次 provider 请求使用新模型；
   serve 重启后仍生效；未知模型拒绝；切换失败不改变原状态。
4. `/skills reload`：空闲重建快照并在下一轮 prompt 生效；运行中拒绝。
5. 外部群聊 `/memory`、`/skills`、`/skills reload`、`/model` 被拒绝；
   外部私聊、本地、ACP 与 Web chat 允许。
6. 在线删除：dry-run 零写入；真实删除后 transcript/FTS/绑定/usage 等
   按 §28.3.2 级联清零，审计只含计数；运行中/有订阅/非终态队列时 409
   且无副作用；删除后新消息创建新会话。
7. Gateway SSE：实时事件可达、游标回放、裁剪 reset、未认证 401、控制面
   关闭 404、serve 关闭时连接结束；投影无正文。
8. 标题：首次成功 turn 生成一次；第二次 turn 不重复；未配置
   `auxiliary.title` 时确定性回退；预算越界跳过；标题出现在
   `session list/show` 与 Dashboard。
9. 零迁移：schema 仍 v5；无新表/列；`doctor` 无 error；v1.3 二进制对
   v1.4 profile 的 `doctor`/`session search`/`backup` 通过，v1.4 `restore`
   后数据仍可检索。
10. 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不回归；
    `make check`、未缓存全量 `-race`、`make m8-gate`、15s soak、安全语料
    与 Markdown 检查通过；无已知 P0。

### 30.11 非目标

- 新渠道、Provider、工具（含 web search/fetch）、多模态。
- HTTP/SSE MCP、MCP resources/prompts、MCP 热刷新。
- 子 Agent 深度 >1、层级编排。
- PTY/终端会话持久化、session 内 `cd`。
- legacy gateway 路径删除。
- 排队消息持久化（需要新表，违反零迁移）。
- 在线会话内消息编辑、运行中删除、带活跃订阅者的删除。
- 轮次间后台压缩：`context.gateway_threshold` 默认 0.85，而 preflight
  0.50 已在模型调用前压缩，0.85 实际不可达；要启用必须先定义新语义，
  留 v1.5 评估。
- `server.auto_start`、daemon 管理、Windows 命名管道、Prometheus
  server/OTel、多租户/RBAC。
- 任何新配置键、新表或新迁移。

### 30.12 决策记录

1. **只读优先**：检索与列表不取 profile 锁、不写库，serve 常驻期间也能
   使用；破坏性操作仍走显式路径。
2. **统一命令面而非复制实现**：attach/ACP/Web/gateway 共享
   `localCommandPlane`，避免入口语义漂移。
3. **模型切换写回 active 段**：只有 `sessions.model` 持久化后，serve 重启
   与压缩段跟随才能保持一致；不新增表。
4. **在线删除显式 `--online`**：不为“方便”自动切换删除路径；误删不可
   恢复，保持操作者显式意图。
5. **群聊私聊分级**：内容型命令只对私聊开放，复用已有 `chat_type`
   元数据，不引入新授权模型。
6. **标题零配置可用**：确定性回退保证未配置辅助模型时也有标题；辅助
   模型只是优化，且每会话最多一次调用。
7. **零迁移、零新配置键**：需要新表/列或新键时停止并重新评审。
8. **不启用 gateway_threshold 后台压缩**：现有 preflight 阈值已覆盖压缩
   时机，激活一个不可达阈值只会制造误导；留待重新定义语义。

---

## 31. 架构变更提案：v1.5 联网与互操作（M9）

> 状态：2026-12-07 经用户确认设计并实现（M9-00..M9-05）。P0 为 Web
> 读取/检索与 SSRF 底线，P1 为 MCP Streamable HTTP/SSE。Web 默认关闭；
> 零迁移，schema 保持 v5；新增 `web` 配置与 MCP transport 字段；不引入
> 新的第三方依赖。

### 31.1 目标与边界

**目标**：让 Agent 能在受控 egress 下读取公开网页、执行 Web 搜索，并能
接入远程 MCP server，同时不改变现有 Agent 循环、审批与审计边界。

- 默认关闭：只有显式 `web.enabled=true` 才注册 Web 工具并允许 egress。
- 统一网络底线：所有模型可控 URL 都经过同一 NetGuard（SSRF、DNS
  rebinding、重定向、大小与超时）。
- 工具面只增不改：新增 `web_extract`、`web_search`；现有工具、工具集与
  预设语义不变。
- MCP 保持 stdio 兼容，新增 Streamable HTTP；工具命名、审批、过滤与
  结果处理不变。

**边界**：

- 不增加消息渠道、模型 Provider 或数据库表/列/索引。
- 不实现浏览器自动化、JS 执行、登录态、Cookie、文件下载、PDF/OCR、
  图像/音频处理。
- 不实现 MCP resources/prompts/sampling、MCP 热刷新、MCP OAuth 或 MCP
  server 模式。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径约束与密钥处理。

### 31.2 版本约束与兼容

- schema 保持 v5；v1.4 数据库直接互开；无迁移。
- 新增配置键集中在 `web.*` 与 `mcp.servers.<name>.transport/url/headers`。
- v1.4 使用严格 YAML 解码；回滚前必须删除上述新键，否则启动失败。
  该限制写入 CHANGELOG、release notes 与 limitations。
- `web.enabled=false` 时不在注册表注册 Web 工具、不读取搜索密钥、不发
  任何网络请求；配置中的其他 `web.*` 值仍参与校验。
- `security.ssrf_protection=false` 与 `web.enabled=true` 不能同时出现，
  `config validate` 报错；NetGuard 基线不提供关闭开关。

### 31.3 网络访问安全底座（NetGuard）

新增 `internal/security/netguard.go`，供 `web_extract` 与搜索 provider
共用；它是 Web 工具的唯一 HTTP 出口。

#### 31.3.1 URL 与 DNS

- 仅允许 `http`/`https`；拒绝缺失 host、userinfo、片段以外的异常形式；
  URL 总长度上限 2048 字节；host 只接受 ASCII/ punycode，拒绝非 ASCII
  原始域名。
- 解析 A/AAAA；拒绝零地址、loopback、RFC1918/ULA 私网、link-local、
  multicast、unspecified、IPv4-mapped/compatible IPv6，以及
  `169.254.169.254` 等 metadata 地址。解析结果中只要有一个非公网地址即
  整体拒绝。
- 每次请求/hop 解析一次，最多固定 8 个 IP；自定义 `DialContext` 只拨该
  次解析得到的 IP，避免 DNS rebinding 与“校验后再解析”。
- 禁用环境代理（`Proxy=nil`）；TLS 使用系统根证书并校验主机名，不允许
  `InsecureSkipVerify`。
- 允许任意合法端口；需要收紧时使用域名 allowlist。

#### 31.3.2 重定向与响应限制

- 仅 GET；不发送 Cookie、Authorization 或自定义凭据头。
- 手动跟随重定向，最多 5 跳；每跳重新校验 URL、DNS 与域名策略；拒绝
  非 http/https、userinfo 与跨协议跳转。
- 单次请求总超时来自 `web.timeout_seconds`（默认 20s，1–120）；连接、
  TLS、响应头各有有界子超时。
- 响应 body 最多 `web.max_bytes`（默认 2 MiB，64 KiB–8 MiB）；有
  `Content-Length` 时提前拒绝，未知时读取到上限 +1 字节后返回
  `RESPONSE_TOO_LARGE`。gzip 由 `http.Transport` 自动处理。
- 响应不写入 artifacts 或日志；只交给工具做有界文本提取。

#### 31.3.3 域名策略

- `web.allowed_domains` 为空表示允许任意公网 host；非空时 host 必须
  精确匹配条目或是其后缀（`example.com` 匹配 `example.com` 与
  `*.example.com`）。
- `web.denied_domains` 优先于 allow；两者都只作用于 `web_extract` 的
  模型可控 URL，不作用于用户配置的搜索 provider 端点。
- 条目为小写 host/后缀，不含 scheme、端口、路径或通配符；非法条目在
  `config validate` 拒绝。
- 重定向后的 host 必须重新满足策略。

#### 31.3.4 错误

NetGuard 使用类型化错误区分：非法 URL、被 SSRF/域名策略拒绝、DNS/
连接失败、超时、超大响应、过多重定向。Web 工具再把它们映射为稳定的
工具错误码；错误消息不含响应 body、查询参数或 DNS 结果明细。

### 31.4 Web 工具

#### 31.4.1 配置

```yaml
web:
  enabled: false
  timeout_seconds: 20       # 1–120
  max_bytes: 2097152        # 64 KiB–8 MiB
  max_chars: 20000          # 1000–100000，web_extract 默认截断
  allowed_domains: []       # 空 = 任意公网 host
  denied_domains: []        # 优先于 allowed
  search:
    provider: ""            # "" | searxng | brave
    base_url: ""            # SearXNG 实例根地址
    api_key_env: ""         # Brave（以及需要鉴权的 SearXNG）
    timeout_seconds: 10     # 1–60
    max_results: 5          # 1–10
```

校验规则：

- `web.enabled=true` 要求 `security.ssrf_protection=true`。
- `timeout_seconds`、`max_bytes`、`max_chars` 与 `max_results` 越界拒绝。
- `provider` 为空时不注册 `web_search`；`searxng` 要求 `base_url`；
  `brave` 要求 `api_key_env`，`base_url` 为空时使用
  `https://api.search.brave.com/res/v1/web/search`。
- `searxng` 的 `base_url` 允许 loopback `http`，其他 host 必须 `https`；
  `brave` 必须 `https`。密钥只从 profile `.env`/进程环境读取，错误只报
  环境变量名。

#### 31.4.2 `web_extract`

工具 schema：`{"url": string(1..2048), "max_chars": integer(1000..100000)?}`，
`additionalProperties=false`；toolset `web`。

行为：

- 经 NetGuard GET；只接受 `text/html`、`application/xhtml+xml`、
  `text/plain`、`application/json`、`application/xml` 与 `text/*`；其他
  content-type 返回 `UNSUPPORTED_CONTENT`。
- charset 依次取 BOM、Content-Type、HTML `<meta charset>`；支持 UTF-8/
  ASCII/ISO-8859-1；其他 charset 以 UTF-8 替换解码并标记
  `charset_unsupported=true`。
- HTML 提取使用标准库实现的有界提取器：移除注释、`script`/`style`/
  `noscript`/`template`/`svg` 等不可见内容，保留 `<title>`，块级标签转换
  为换行，解码实体并折叠空白；不做可读性评分或 DOM 重排。不引入
  `golang.org/x/net/html`。
- 结果 JSON 包含 `untrusted:true`、`url`、`final_url`、`status`、`title`、
  `content_type`、`charset`、`charset_unsupported`、`truncated`、
  `injection_warnings`（仅命中类别）与 `content`；内容超过
  `max_chars` 时截断并标记。
- 大结果沿用 registry 的 artifact/头尾预览机制；`web_extract` 自身不写
  文件。
- 不发送 Cookie/Authorization，不执行 JS，不下载非文本 body。

错误码：`INVALID_URL`、`URL_REJECTED`、`FETCH_FAILED`、`HTTP_ERROR`、
`UNSUPPORTED_CONTENT`、`RESPONSE_TOO_LARGE`、`TIMEOUT`。

#### 31.4.3 `web_search`

工具 schema：`{"query": string(1..500), "count": integer(1..10)?}`，
`additionalProperties=false`；toolset `web`。

- provider 抽象只实现 SearXNG 与 Brave；返回统一
  `{title, url, snippet, source}`，仅保留 http/https URL，按 URL 去重，
  数量截断到 `count`（默认 `web.search.max_results`）。
- 查询经 URL 编码；SearXNG 使用实例根地址 + `/search`，Brave 使用
  `X-Subscription-Token` 头。响应上限 2 MiB、无重定向、单请求超时来自
  `web.search.timeout_seconds`。
- provider 错误映射为 `SEARCH_UNAVAILABLE`、`SEARCH_RATE_LIMITED`、
  `SEARCH_AUTH`、`SEARCH_INVALID_RESPONSE`；密钥、查询与响应原文不写
  日志或错误。
- 返回 `{untrusted:true, provider, query, results, truncated}`；未配置
  provider 时工具不注册。

#### 31.4.4 工具集与入口

- 新工具 toolset 为 `web`；`readonly` 预设包含 Web 工具；`subagent` 与
  `cron` 预设默认继承（不额外排除），`telegram`/`cli` 与 attach/ACP/
  Web chat 共享同一 Runtime 工具快照。
- `web.enabled=false` 时 Registry 中不存在这两个工具，prompt/tool schema
  与 v1.4 字节一致。
- Web 工具为只读网络工具，不触发审批；SSRF/域名策略、默认关闭与
  `untrusted` 包装是控制边界。cron/subagent 继承时同样适用。

#### 31.4.5 审计与隐私

- `web_extract` 的工具事件 `args_preview` 与审计 `ArgsRedacted` 只记录
  规范化 host + path，去掉 query/fragment；结果摘要只记录状态码、内容
  长度与是否截断，不写正文。
- `web_search` 的审计只记录 provider、结果数与状态，不写 query 或
  snippet。
- 日志不记录完整 URL 查询、响应 body、搜索密钥或 MCP HTTP header 值。
- Web 内容按不可信数据处理：做注入扫描并只返回命中类别，不拼入 system
  prompt，不自动写入记忆/技能。

### 31.5 MCP Streamable HTTP（P1）

#### 31.5.1 配置

```yaml
mcp:
  servers:
    docs:
      enabled: true
      transport: http          # 空/stdio | http
      url: https://mcp.example.com/mcp
      headers:
        Authorization: 'Bearer ${MCP_TOKEN}'
      timeout_seconds: 60
      tools:
        include: []
        exclude: []
```

- `transport` 为空或 `stdio` 时保持现有 `command/args/env` 语义；
  `http` 时 `url` 必填，禁止 `command/args/env`。未知 transport 拒绝。
- `url` 必须 `https`；仅 loopback（`127.0.0.1`/`::1`/`localhost`）允许
  `http`。拒绝 userinfo 与 fragment；不跟随 HTTP 重定向。
- `headers` 最多 16 个，名称合法、值 ≤4 KiB；值中的 `${VAR}` 在配置加载
  时解析；禁止 `Host`、`Content-Length`、`Connection`、
  `Transfer-Encoding` 与 `Mcp-Session-Id`（由客户端管理）。header 值
  永不写日志。
- 既有 `timeout_seconds`（默认 60s）继续约束单次请求。

#### 31.5.2 传输与生命周期

- HTTP transport 使用 Streamable HTTP：POST JSON-RPC 到单端点，
  `Content-Type: application/json`，`Accept: application/json,
  text/event-stream`；响应可以是 JSON 或 SSE（逐 `data:` 解析，忽略
  `event:` 与通知）。
- 初始化协议版本为 `2025-06-18`（Streamable HTTP）；服务端返回的版本
  被接受并记录；stdio 继续使用 `2024-11-05`。不实现 2024-11-05 的旧
  HTTP+SSE 双端点 transport。
- 首次 `initialize` 后发送 `notifications/initialized`；随后
  `tools/list`（支持 cursor 分页）与 `tools/call`。服务端返回
  `Mcp-Session-Id` 时后续请求携带；会话失效（404/400）时仅对
  initialize/list 重新初始化一次，`tools/call` 返回错误由模型决定是否
  重试，避免自动重放副作用。
- 网络错误、5xx、429 按 250ms→30s 指数退避重连；单次工具调用不自动
  重试。响应大小上限 8 MiB，与 stdio 帧上限一致。
- 不发起 GET SSE，不接收服务端主动通知，不实现 `tools/list_changed` 热
  刷新、resources/prompts/sampling/roots。

#### 31.5.3 安全与兼容

- HTTP MCP 服务器由用户显式配置，不是模型可控 URL；仍要求 TLS、禁用
  重定向、限定 header，避免凭据被转发。
- 现有审批、工具 include/exclude、结果截断、`mcp__<server>__<tool>`
  命名与 toolset `mcp:<server>` 不变。
- stdio 行为、进程环境白名单、崩溃重启与测试保持不变；HTTP 与 stdio
  共享 Manager 生命周期与工具包装。

### 31.6 数据、配置与 API 汇总

| 项目 | v1.5 变化 |
|---|---|
| schema | 保持 v5 |
| 表/列/索引 | 无新增 |
| 配置 | 新增 `web.*`；`mcp.servers.<name>` 增加 `transport/url/headers` |
| 工具 | 新增 `web_extract`（`web`）、`web_search`（`web`） |
| Toolset/预设 | 新增 `web`；`readonly` 包含 Web 工具 |
| Local API | 无变化 |
| CLI | 无新增命令；`config check` 校验新键 |
| 审计 | Web 工具 URL/query 与 MCP header 脱敏规则扩展 |

### 31.7 安全模型

- Web 默认关闭；启用是显式 egress 授权。默认无搜索 provider 时
  `web_search` 不存在。
- NetGuard 基线始终执行；`security.ssrf_protection=false` 不能与
  `web.enabled=true` 共存。域名 allow/deny、DNS 固定、逐跳重定向校验、
  响应大小/超时构成主要边界。
- Web 工具不携带用户凭据；搜索密钥只从 `.env`/进程环境读取。网页内容
  视为不可信数据，注入扫描结果只作为提示，不改变 system prompt。
- 残余风险：模型可把数据放入公开 URL 的 query/path 造成外带；用户应
  使用 `web.allowed_domains` 收紧，审计只记录 host/path。该风险写入
  limitations。
- MCP HTTP header 值可能是凭据；只从 `.env`/配置引用解析，不写日志、
  不随重定向转发；非 loopback 必须 TLS。
- cron/subagent 继承 Web 工具时不进入审批前端；其边界与交互入口相同，
  仅受配置与 NetGuard 约束。

### 31.8 验收标准

1. `web.enabled=false` 时 Registry 无 `web_extract`/`web_search`，不读取
   搜索密钥，不产生网络请求；tool schema/prompt 与 v1.4 一致。
2. NetGuard 拒绝 loopback/私网/link-local/multicast/unspecified/
   metadata/IPv4-mapped IPv6/十进制 IP，拒绝 DNS rebinding、userinfo、
   非 http(s)、超长 URL、超过 5 跳重定向与超大/超时响应。
3. `web_extract` 正确处理 HTML、纯文本、JSON/XML、gzip、UTF-8/ASCII/
   Latin-1、标题、正文、实体、脚本样式剔除、截断、artifact 与
   `untrusted`；不支持 content-type 返回结构化错误。
4. `web_search` 在 SearXNG/Brave fake 下返回归一化结果；未配置 provider
   时工具不可用；429/5xx/畸形响应/超时映射为稳定错误；密钥不泄漏。
5. `web.allowed_domains`/`denied_domains` 与重定向后的 host 策略生效；
   deny 优先。
6. MCP HTTP 可完成 initialize/list/call；`Mcp-Session-Id`、JSON/SSE
   响应、会话失效重初始化、断线退避与 header 脱敏符合 §31.5；stdio
   回归通过。
7. Web 工具审计只含 host/path、状态与计数，不含 query、正文或 snippet；
   日志/错误无密钥。
8. 零迁移：schema 仍 v5；v1.4 二进制对 v1.5 profile 的 `doctor`/
   `session search`/`backup` 通过；回滚前删除新配置键后可启动 v1.4。
9. 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不回归；
   `make check`、未缓存全量 `-race`、`make m9-gate`、15s soak、安全语料
   与 Markdown 检查通过；无已知 P0。
10. 文档明确默认关闭、egress/隐私边界、SSRF 限制、搜索 provider 配置、
    MCP HTTP 配置与回滚步骤，不宣称未实现能力。

### 31.9 非目标

- 浏览器自动化、JS 渲染、Cookie/登录态、文件下载、PDF/OCR、图像/音频
  处理、网页截图。
- Google/DuckDuckGo 等 HTML 抓取式搜索；仅 SearXNG/Brave provider。
- 向量数据库、embedding 检索、网页缓存或站点爬虫。
- MCP 2024-11-05 旧 HTTP+SSE transport、MCP resources/prompts/
  sampling/roots、`tools/list_changed` 热刷新、MCP OAuth、MCP server 模式。
- 新消息平台、新模型 Provider、多模态输入输出。
- 新数据库表/列/索引或迁移。
- `security.ssrf_protection` 的关闭开关；Web 工具必须经过 NetGuard。

### 31.10 决策记录

1. **默认关闭**：Web 是显式 egress 授权；未启用时零网络、零工具、零
   密钥读取。
2. **NetGuard 不可关闭**：基线写在代码中；`ssrf_protection=false` 与
   `web.enabled=true` 组合被拒绝。
3. **不引入 HTML 依赖**：使用标准库有界提取器，接受无 readability 评分
   的取舍，避免新增第三方依赖。
4. **搜索 provider 先做两个**：SearXNG 保持自托管/本地优先，Brave 提供
   托管搜索；其余 provider 后续追加。
5. **Web 工具不审批**：只读网络工具不打断每次调用；以默认关闭、域名
   策略、NetGuard 与审计控制，残余外带风险写入 limitations。
6. **MCP HTTP 协议分离**：stdio 继续 `2024-11-05`，Streamable HTTP 使用
   `2025-06-18`；接受服务端返回版本，不实现旧 HTTP+SSE。
7. **HTTP MCP 只允许 TLS**：loopback 例外；header 从环境解析且不写
   日志，不跟随重定向。
8. **工具调用不自动重试**：仅连接/初始化退避重连；`tools/call` 失败交
   由模型决定，避免副作用重放。
9. **零迁移**：不新增表/列；配置键为加法，回滚需删除新键并写入文档。

---

## 32. 架构变更提案：v1.6 模型与上下文韧性（M10）

> 状态：2026-12-07 经用户确认设计并实现（M10-00..M10-06）。P0 为模型
> 目录/元数据、Provider 超时与重试、模型诊断；P1 为上下文使用量可见与
> 轮次间后台压缩。零迁移，schema 保持 v5；新增 `model.metadata` 与
> Provider 超时/重试配置键。

### 32.1 目标与边界

**目标**：不改变 Agent 循环、工具集或存储模型，提升模型元数据、网络
韧性与上下文使用的可解释性：

- 让内置目录覆盖当前常用模型，并允许按 model spec 覆盖上下文窗口、输出
  上限与能力标记。
- 让流式请求有明确的总超时与流空闲超时；在可见输出前对可恢复错误做
  有界重试，再进入 fallback。
- 让 `doctor` 正确展示解析后的模型元数据，并能诊断 thinking 模型。
- P1：展示当前会话的估算上下文占用；为 gateway turn 提供 idle 后台压缩。

**边界**：

- 不新增消息渠道、Provider、工具或 MCP 能力。
- 不新增表、列、索引或迁移；不改变消息/prompt 持久化格式。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径约束与密钥处理。
- 不实现自动模型发现、动态定价、模型自动路由或工具调用重试。

### 32.2 版本约束与兼容

- schema 保持 v5；v1.5 二进制可直接读取 v1.6 数据库。
- 新增配置键：
  - `model.metadata`；
  - `providers.<name>.timeout_seconds`；
  - `providers.<name>.stream_idle_timeout_seconds`；
  - `providers.<name>.retry.{max_attempts,initial_backoff_ms,max_backoff_ms}`。
- v1.5 使用严格 YAML 解码；回滚前必须删除上述新键。该限制写入
  CHANGELOG、release notes 与 limitations。
- 默认值保持 v1.5 行为：
  - `timeout_seconds=120`（0 取默认，范围 1–900）；
  - `stream_idle_timeout_seconds=120`（0 取默认，范围 1–600）；
  - `retry.max_attempts=1`（1 表示不重试，范围 1–5）；
  - `retry.initial_backoff_ms=500`（范围 1–60000）；
  - `retry.max_backoff_ms=5000`（范围 1–300000，且不小于 initial）。
- `context.gateway_threshold` 保持默认 0.85；`0` 表示关闭后台压缩
  （P1）。该键从“不可达”改为有明确 post-turn 语义。

### 32.3 模型目录与元数据覆盖

#### 32.3.1 内置目录

- 补充当前 Claude 5 家族（Opus/Sonnet/Haiku/Fable）到
  `internal/provider/catalog.go`；现有 OpenAI/DeepSeek 条目保留。
- 具体 context/output 值以 provider 官方当前值为准，并在 catalog 测试中
  冻结；未确认的模型不得用猜测值冒充 `Known=true`。
- `ModelInfo` 增加来源标记（`builtin`/`config`/`conservative`），
  `Known` 对内置与配置覆盖为 true，保守回退为 false。
- 未知模型仍使用 `ConservativeModelInfo`（32k/8k），doctor 继续告警。

#### 32.3.2 配置覆盖

```yaml
model:
  metadata:
    anthropic/claude-sonnet-5-5:
      context_window: 200000
      max_output_tokens: 64000
      supports_tools: true
      supports_vision: true
      supports_reasoning: true
      supports_streaming: true
```

- 键为 model spec：`provider/model`、裸模型 id 或 alias；Router 解析目标后
  按“目标 provider/model → 目标裸 model → alias/原始 spec”查找并合并。
- `context_window`/`max_output_tokens` 为 0 表示继承；能力字段使用
  `*bool`，省略继承、显式 false 覆盖。
- 合并顺序：Conservative → 内置目录 → 配置覆盖。配置覆盖可把未知模型
  变为 `Known=true`。
- 校验：窗口/输出非零时必须为正；合并后输出不得超过窗口；spec 必须能
  解析；非法条目在 `config validate` 拒绝。
- 不改变 `model.pricing`；定价仍按 model spec 独立配置。

### 32.4 Provider 超时与重试

#### 32.4.1 配置

```yaml
providers:
  anthropic:
    timeout_seconds: 120
    stream_idle_timeout_seconds: 120
    retry:
      max_attempts: 1
      initial_backoff_ms: 500
      max_backoff_ms: 5000
```

#### 32.4.2 超时

- `timeout_seconds` 是单次模型请求（含流式）的总上限；默认 120s。
- `stream_idle_timeout_seconds` 是 SSE 相邻事件/字节的空闲上限；每次收到
  数据重置。超时取消请求并归类为可重试 `timeout`。
- 非流式请求只受总超时约束；连接/TLS/首字节子超时沿用现有 transport。

#### 32.4.3 重试

- 仅当尚未产生可见文本、推理或工具调用时允许重试；已产生任何可见输出
  后立即停止重试。
- 可重试：超时、连接中断、429、408、5xx、`unavailable`。
- 不可重试：取消、上下文溢出、鉴权/权限、非法/参数错误、不可恢复的
  provider 错误。
- 每次重试使用指数退避 + jitter，封顶 `max_backoff_ms`；429/503 的
  `Retry-After` 优先，但不超过 `max_backoff_ms`。
- `max_attempts` 按单个 Provider target 计算；耗尽后由 fallback 路由器
  尝试下一个目标。重试只重放模型请求，不重放工具调用。
- 适配器内部的“流失败后单次非流式回退”保留；执行顺序为：适配器回退 →
  重试包装 → fallback 链。

### 32.5 模型诊断

- `doctor` 新增只读 `model` 检查，展示：
  - 解析后的 provider/model 与来源（builtin/config/conservative）；
  - `context_window`、`max_output_tokens`、是否 Known；
  - 是否配置 `model.pricing`；未知元数据/未定价为 warn，不阻断。
- `doctor --connectivity`：
  - 探测请求 `MaxTokens=256`、总超时 30s；
  - 接受有效完成响应中的文本或 reasoning；仅有 reasoning、没有文本时也
    视为连通成功（thinking 模型不会因 8-token 探测误报）；
  - 错误只报 provider/model 与脱敏错误，不含密钥、prompt 或响应正文。
- 不改变 `doctor` 退出码语义：provider 失败仍为 error，未知元数据/未
  定价仍为 warning。

### 32.6 上下文使用量可见（P1）

- `session show` 文本/JSON 增加只读 `context` 信息：
  `estimated_tokens`、`context_window`、`max_output_tokens`、
  `percent` 与 `estimate_source`。
- `attach`/本地命令面的 `/status` 增加当前会话的估算上下文占用。
- 估算来源：持久化 `PromptSnapshot.EstimatedTokens` + 当前段消息的
  token 估算/记录值；为空会话或未知窗口时显示“unknown”，不写数据库。
- 明确这是估算值，不改变 prompt、压缩阈值或计费。

### 32.7 轮次间后台压缩（P1）

- 仅对 `SourceGateway` 会话生效；CLI/ACP/Web 继续使用现有 preflight。
- turn 成功结束后，若：
  - 该 turn 未执行 preflight 压缩；
  - 估算上下文达到 `context.gateway_threshold` × 上下文窗口；
  - actor idle、无排队消息；
  则在后台异步执行一次压缩。
- 复用现有 `Actor.Compact`/`Runner.Compact` 与 `CompactSession`：创建子段、
  刷新 binding、清理旧段审批、发 `context.compressed`（reason=`background`）。
- 新 turn 到达时跳过/取消后台任务；失败 best-effort，不影响下一轮。
- `context.gateway_threshold=0` 关闭；后台压缩不改变 preflight 阈值，
  也不重复压缩同一 turn。

### 32.8 数据、配置与 API 汇总

| 项目 | v1.6 变化 |
|---|---|
| schema | 保持 v5 |
| 表/列/索引 | 无新增 |
| 配置 | 新增 `model.metadata`、provider 超时/重试字段；`gateway_threshold=0` 关闭后台压缩 |
| Provider API | 新增重试包装与流空闲 watchdog；适配器契约不变 |
| CLI | `doctor` 增加 model 检查；`session show`/`/status` 增加只读 context 信息 |
| 存储 | 无迁移；上下文信息为即时估算 |

### 32.9 安全模型

- 模型元数据与定价是配置数据，不是密钥；不得把 `.env` 内容写入日志。
- 重试只重放模型请求，且在可见输出前；不得重放工具调用或审批。
- `Retry-After` 与退避有上界，避免无限等待或请求风暴。
- `doctor`/日志/错误只输出模型标识、窗口/输出数值与非敏感状态；不输出
  prompt、响应正文、API key 或 header。
- 后台压缩只读现有历史并通过既有 Store 单事务写入；不改变审批、沙箱、
  gateway 或路径安全边界。

### 32.10 验收标准

1. 内置目录包含 Claude 5 家族；已知元数据与 provider 官方值一致。
2. `model.metadata` 按 spec 覆盖生效，alias/裸模型/`provider/model` 都能
   命中；未知模型仍保守回退并告警；非法值被配置校验拒绝。
3. `timeout_seconds`/`stream_idle_timeout_seconds` 生效；停流请求在空闲
   超时后返回可重试 `timeout`。
4. 可见输出前的 429/5xx/超时可重试，尊重 `Retry-After` 与退避上限；
   已输出、取消、上下文溢出、鉴权错误不重试；耗尽后进入 fallback。
5. `doctor` 正确显示模型来源/窗口/输出/定价状态；thinking-only 响应不再
   误报，未知元数据/未定价为 warn。
6. P1：`session show`/`/status` 显示估算上下文；gateway 后台压缩在阈值
   达到且 idle 时执行，新 turn 到达时跳过。
7. 零迁移：schema 仍 v5；v1.5 二进制删除新配置键后可读 v1.6 数据库；
   `doctor` 无 error。
8. 回归：CLI/attach/Telegram/Webhook/cron/subagent/ACP/Web chat 不回归；
   `make check`、未缓存全量 `-race`、`make m10-gate`、15s soak、安全语料
   与 Markdown 检查通过；无已知 P0。
9. 文档明确元数据覆盖、超时/重试、诊断、上下文可见性与回滚步骤，不
   宣称未实现能力。

### 32.11 非目标

- 新 Provider/平台/工具、浏览器/多模态、子 Agent 深度、MCP resources/
  prompts、OAuth、热刷新。
- 自动模型发现/目录刷新、动态定价、模型自动路由或按任务选模型。
- 工具调用重试、已输出流重试、跨进程共享熔断/冷却状态。
- 新表/列/索引或迁移。
- 向量检索、记忆重构、Dashboard 大改。
- 后台压缩扩展到 CLI/ACP/Web；P1 只覆盖 gateway 会话。

### 32.12 决策记录

1. **配置覆盖优先**：内置目录只是默认值；用户可通过 `model.metadata`
   修正未知或新模型，避免被 32k/8k 固定拖累。
2. **未知模型不猜**：没有显式元数据时继续保守回退并告警；不把猜测值
   标记为 Known。
3. **重试默认关闭**：`max_attempts=1` 保持 v1.5 行为；用户显式提高后才
   启用重试，避免静默增加成本与延迟。
4. **重试在可见输出前**：只重放模型请求，不重放工具；已产生文本/推理/
   工具调用后不再重试。
5. **分层超时**：总超时与流空闲超时分离；空闲 watchdog 解决长流挂死，
   total 仍防止无限请求。
6. **诊断接受 thinking-only**：连通性探测关注 API 是否有效，不强制一定
   有可见文本；只有有效响应才计入成功。
7. **上下文可见是只读估算**：不写库、不改 prompt/压缩/计费；未知窗口
   显示 unknown。
8. **后台压缩 gateway-only、阈值 0 关闭**：不改变 CLI/ACP/Web 的
   preflight 语义，不重复压缩已 preflight 的 turn。
9. **零迁移**：所有能力复用现有表和配置加法；回滚需删除新键。

---

## 33. 架构变更提案：v1.7 多模态输入与附件工作流（M11）

> 状态：2026-12-07 经用户确认范围并开始实现（M11-00..M11-08）。P0 为统一
> 附件存储、TurnInput/Provider 能力、CLI/Telegram/Web chat/ACP 入口与门禁；
> P1 为 PDF 文本提取、附件保留/清理与图片元数据剥离。零迁移，schema 保持
> v5；新增 `attachments.*` 配置与 profile `attachments/` 目录。

### 33.1 目标与边界

目标：用户可以把图片和文本文件作为一条 user message 的一部分交给 Agent，
模型按自身能力接收；附件只存本机 profile，可备份、可审计、可拒绝。

P0 只支持：

- 图片：PNG、JPEG、GIF；单条消息最多附件数默认 4；单图默认 10 MiB；
- UTF-8 文本文件：默认 1 MiB，包装为不可信文本；
- CLI、Telegram、Web chat、ACP 四个入口。

不在 v1.7 P0：PDF/OCR、音频/视频、SVG/HTML、远程 URL 附件、图片生成、
图片编辑、附件向量化、新消息平台/Provider/工具。

### 33.2 附件契约

复用 `model.ContentPart`，新增可选字段：

```go
type ContentPart struct {
    Type     ContentType
    Text     string
    URL      string
    Data     string
    Path     string
    Ref      string // 内部附件引用：att_<sha256>
    MIMEType string
    Name     string
}
```

持久化的 user message 只存 `Ref` 与文本/名称/MIME，不把图片 base64 写入
SQLite。Provider 调用前由 Runner 通过 `AttachmentResolver` 把 `Ref` 解析为
`Data`（base64），adapter 仍拒绝直接读取本地 `Path`。

`TurnInput` 增加 `Attachments []model.ContentPart`；文本可以为空当且仅当有
附件。纯文本调用保持原语义。

### 33.3 附件库

`<home>/attachments/` 是内容寻址库：

- 文件名 `att_<sha256>`，原始字节；目录 `0700`、文件 `0600`；
- 导入使用临时文件 + 原子 rename；同 hash 去重；
- 侧车元数据 `att_<sha256>.json` 记录 MIME、原始名、大小、创建时间、来源
  类别（cli/web/telegram/acp），不含内容；
- 导入前校验 MIME/扩展/大小/图片尺寸（`image.DecodeConfig` 上限 8192×8192）；
- `<home>/attachments` 纳入 `EnsureDirs`、备份 managed paths、`doctor capacity`；
- P0 不自动删除附件；P1 按消息引用清理孤儿 blob 与可配置保留期。

### 33.4 配置

```yaml
attachments:
  enabled: true
  max_per_message: 4
  max_image_bytes: 10485760
  max_file_bytes: 1048576
  max_total_bytes: 2147483648
  allowed_image_types: [image/png, image/jpeg, image/gif]
```

零值取默认；`enabled=false` 时所有入口拒绝新附件，历史消息仍可读取。
`max_total_bytes` 是导入时的库容量上限，超出返回结构化错误，不隐式删除。

### 33.5 能力与历史降级

- 目标模型 `supports_vision=false`：新图片在调用模型前返回
  `UNSUPPORTED_CONTENT`；文本附件仍可用。
- 历史含图片但当前目标不支持视觉：Runner 把图片 part 替换为
  `[image omitted: model does not support vision]`，保留消息序列合法；
  不删除持久化数据。
- 压缩摘要默认剥离图片（即使摘要模型支持视觉也不发送），避免额外成本与
  摘要模型能力差异。
- 未知窗口/未知视觉能力按 `supports_vision=false` 处理；显式配置可覆盖。

### 33.6 入口

- **CLI**：`shelton chat --image <path>` / `--file <path>` 可重复；交互式
  `chat` 支持 `/attach <path>`，下一条消息带上附件。`attach` 继续使用
  Local API；附件上传接口在控制面开启时可用。
- **Telegram**：沿用 `PrepareInboundAttachments` 的下载/限额/脱敏，但把
  成功下载的图片导入附件库并返回 image part；文本文件转为有界文本 part。
  控制面与 legacy Router 共享同一导入实现。
- **Web chat**：`POST /local/sessions/{key}/attachments`（bearer）接收
  base64 JSON 上传，返回附件引用；Web 端增加文件选择/预览/移除，提交时带
  `attachments` 字段。
- **ACP**：`promptCapabilities.image=true`；接受 ACP image content block
  （base64 或 data URI），导入附件库；`session/load` 不重放图片。

### 33.7 Local API

`POST /local/sessions/{key}/messages` 增加可选：

```json
{"text":"describe this","queue":false,"attachments":["att_..."]}
```

附件引用必须由本 profile 的附件库解析；未知/已删除引用返回 400。
上传接口返回 `{ref,name,mime_type,size}`，不返回绝对路径。

### 33.8 安全

- 只接受本机路径/上传字节，不接受远程 URL 作为附件来源；CLI/Web/Telegram
  的错误信息只含附件名（脱敏）与大小/类型，不含内容。
- 图片不解码像素，只用 `DecodeConfig` 校验尺寸/格式；拒绝 SVG/HTML/PDF
  （P0）与超限文件。
- 文本附件以明确的 untrusted 块进入 user message，不进入 system prompt；
  仍经过注入/凭据扫描，扫描失败只记录计数，不把内容写入日志。
- 审计记 `attachment.imported` / `attachment.rejected`，只含 hash、MIME、
  大小、来源类别、错误码；不记文件名原文/内容/路径。
- 备份包含 `attachments/`；恢复前按现有 archive 校验规则验证，不跟随
  符号链接。

### 33.9 验收标准

1. CLI/Telegram/Web/ACP 的图片能进入同一 user message，fake vision
   provider 收到 image part；非视觉模型得到结构化拒绝。
2. 文本附件以不可信文本进入历史；超限/类型不符/SVG/路径逃逸全部拒绝。
3. 历史图片在切换到非视觉模型时降级为占位符，不破坏序列；压缩摘要不
   携带图片。
4. 附件库去重、原子写、0600/0700；`doctor capacity` 统计；备份恢复后
   图片仍可解析。
5. 无新表/列/索引，schema 仍 v5；v1.6 二进制可读取 v1.7 数据库（附件目录
   可忽略）；回滚需删除 `attachments.*` 配置。
6. `make check`、未缓存全量 `-race`、`make m11-gate`、v1.6 互开、15s soak、
   安全语料与 Markdown 检查通过；无已知 P0。

### 33.10 非目标

- PDF/OCR、音频/视频、远程附件、图片生成/编辑、附件向量化；
- 新 Provider/平台/工具、MCP resources/prompts、审批策略重构；
- 把附件写入 system prompt、改变 prompt 冻结或压缩保护尾部语义；
- 自动删除用户附件（P1 才有显式保留策略）。

### 33.11 决策记录

1. **内容寻址而非数据库 BLOB**：保持 schema v5、SQLite 轻量，附件可备份与
   去重；代价是引用完整性由 Runner/Store 边界保证。
2. **provider 前解析引用**：adapter 不读本地文件，路径安全仍集中在 app/
   security 层。
3. **能力 fail-closed**：不支持视觉的模型不静默丢图；历史降级为占位符。
4. **摘要剥离图片**：摘要模型能力不确定，避免重复发送大图与额外计费。
5. **P0 不自动清理**：先保证历史可重放；P1 再做显式引用扫描/保留期，避免
   误删仍在消息中的附件。
6. **零迁移**：消息 JSON、现有备份格式与文件目录足以承载；回滚需删除新
   配置键。

---

## 34. 架构变更提案：v1.8 持久自动化与恢复（M12）

> 状态：2026-12-07 经用户确认范围，M12 规划中。首次引入迁移 0006；schema
> 升至 v6。目标是让本地排队消息跨重启恢复、后台压缩覆盖交互式入口，并
> 明确中断 turn 的 at-most-once 语义。

### 34.1 目标与边界

- 本地 actor 的排队 user 消息持久化；正常关闭保留 `queued`，崩溃后恢复。
- `dispatched`/运行中消息不重放，标记 `interrupted`，避免重复模型/工具副作用。
- 后台压缩从 gateway-only 扩展到 Runtime CLI/ACP/Web 交互式会话；standalone
  chat 作为 P1 目标，cron/subagent 保持现有 preflight/手动语义。
- 不改变 gateway inbox/outbox 的既有边界：本地同步请求/响应仍直接返回；
  新增的 `session_queue` 只承载 actor 排队消息。

### 34.2 数据模型（迁移 0006）

```sql
CREATE TABLE session_queue (
  id TEXT PRIMARY KEY,
  session_key TEXT NOT NULL,
  conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  text TEXT NOT NULL DEFAULT '',
  attachments TEXT NOT NULL DEFAULT '[]',
  source TEXT NOT NULL DEFAULT 'local',
  state TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 50,
  created_at INTEGER NOT NULL,
  dispatched_at INTEGER,
  completed_at INTEGER,
  attempts INTEGER NOT NULL DEFAULT 0,
  error_code TEXT NOT NULL DEFAULT '',
  error_summary TEXT NOT NULL DEFAULT ''
);
```

状态：`queued → dispatched → completed|canceled|interrupted|failed`。

- `queued`：等待 actor 执行；重启时重新装载。
- `dispatched`：已出队/开始 turn；崩溃后转 `interrupted`，不重放。
- 终态按 `agent.queue_retention_days`（默认 30，0 取默认）清理。
- 容量与 actor mailbox 上限一致；入队在同一 Store 写路径内检查。

### 34.3 Actor 与 Runtime 接线

- `session.Actor` 增加可选 `QueueStore`：Enqueue、Claim、Finish；nil 时保持
  现有内存 mailbox 行为（测试/独立使用）。
- `Runtime` 为每个 resident session 构造带 session key/conversation 的队列
  store；`SubmitContent` 落盘后才计入 actor queue；出队 claim，turn 完成/取消/
  失败写终态。
- `newRuntimeSession` 启动时读取该 key 的 `queued` 行并恢复；`dispatched` 行由
  Store 启动恢复统一转 `interrupted`。
- `/new`、session delete 与 retention 不留下可执行孤儿：`/new` 取消旧 key 的
  queued 行；delete 级联 `session_queue`。
- 附件 `Ref` 计入 retention 扫描，避免清理 queued 行的附件。

### 34.4 后台压缩

- `context.gateway_threshold` 保留键名，语义扩展为“交互式会话后台压缩阈值”。
- Runtime session（CLI/ACP/Web）在成功 turn 后、actor idle 时异步压缩；
  `queued` 新消息或新 turn 优先，取消后台压缩。
- 仍复用 `Actor.CompactWithReason("background")` 与既有段切换/binding/审批清理。
- standalone chat 的 actorless 顺序模式列为 P1（需要 runner 级安全取消）。

### 34.5 配置与 API

- 新增 `agent.queue_retention_days`（默认 30，范围 0–3650；0 取默认）。
- `GET /local/sessions/{key}/queue` 只读返回 queued 条目数量/摘要（不含正文或
  仅返回长度）；`shelton session queue list|clear` 通过 Local API/离线只读路径。
- `Submitted` 可选增加 `queue_id`，向后兼容。

### 34.6 安全与恢复语义

- 队列正文/附件引用不写日志；审计只记录 id/source/state/附件数/错误码。
- 重启恢复不做模型/工具重放；`interrupted` 需要用户重新提交。
- 审批仍不可绕过；队列恢复不改变审批、硬黑名单、gateway 默认拒绝与路径约束。
- 回滚 v1.7 需要 v1.7 备份；v1.8 数据库 schema v6 不被旧二进制接受。

### 34.7 验收标准

1. 运行中提交的排队消息在 SIGKILL 后重启恢复并执行一次；`dispatched` 不重放。
2. 并发 submit/claim/finish 幂等；queue 满、关闭、`/new`、delete 行为稳定。
3. 附件 ref 不被 retention/prune 误删；备份恢复包含队列。
4. Runtime CLI/ACP/Web 后台压缩达到阈值生效，新 turn 取消；cron/subagent 不变。
5. `make check`、全量 `-race`、`make m12-gate`、迁移 0006、doctor schema 6、
   15s soak、Markdown 与安全语料通过；无已知 P0。

### 34.8 非目标

- 不重放中断中的模型调用/工具副作用；
- 不实现进程/PTY 跨重启恢复、远程 Local API/TLS、多设备、审批策略引擎、
  加密备份；
- 不改变本地同步请求/响应边界或 gateway 持久队列语义。

---

## 35. 架构变更提案：v1.9 安全治理与数据主权（M13）

> 状态：2026-12-07 经用户确认范围，M13 规划中。P0 不新增表/列；P1 持久
> 授权若需迁移将单独评审。

### 35.1 目标与边界

- 审批策略可配置：tool、command prefix/glob、cwd prefix 的
  `allow/deny/require` 规则；硬黑名单仍最先执行且不可绕过。
- 审计可查询/导出：复用已脱敏的 `tool_audit`/`approvals`，不输出正文。
- 备份可加密：使用 age（X25519）加密整个归档，密钥文件 0600；恢复校验。
- 数据治理：doctor 报告安全态势；导出/擦除默认非破坏，P1 完成。
- 不改变 gateway 默认拒绝、路径/SSRF、审批超时与硬黑名单。

### 35.2 审批策略

配置：

```yaml
approvals:
  mode: manual
  policy:
    - name: allow-git-status
      tool: terminal
      command_prefix: "git status"
      action: allow
    - name: deny-shelton-cwd
      tool: terminal
      cwd_prefix: "/home/me/.shelton"
      action: deny
    - name: require-mcp-write
      tool: "mcp__*"
      action: require
```

- `tool` 必填，支持精确名或 `path.Match` glob；`command_prefix` 与
  `command_glob` 二选一可省略；`cwd_prefix` 必须是绝对路径。
- 匹配顺序：硬黑名单 → 任一 `deny` → 任一 `require` → 任一 `allow` →
  既有 mode/allowlist/headless 逻辑。
- `allow` 只能放行未被硬黑名单命中的命令；`deny` 对安全命令也生效；
  `require` 强制走审批，headless/`off` 下无法提示时 fail-closed。
- policy 只对 shell 命令与 tool 名称可见信息生效；文件工具的具体路径策略
  由 PathGuard 继续负责，不能以此绕过路径限制。

### 35.3 审计查询与导出

- 只读 Store 查询 `tool_audit`/`approvals`，过滤 session/tool/status/time；
- CLI `shelton audit query`：表格/`--json`/`--export`，导出 JSONL；
- 不返回 prompt/回复/参数原文；审计日志仍为事实源，DB 为索引视图。

### 35.4 加密备份

- 引入 `filippo.io/age`（BSD-3，纯 Go）。
- `shelton backup --encrypt-to <age-recipient>` 输出 `<archive>.age`；
  `shelton restore --identity <age-identity>` 解密后按现有校验恢复。
- 可选 `shelton backup keygen --out <identity>` 生成 X25519 identity；
  recipient 从 identity 派生或单独指定。
- identity/recipient 文件 0600，不打印、不写日志；错误只报类别。
- 未加密备份继续可用；`doctor` 提示明文备份/附件风险。

### 35.5 P1

- 持久 session/always 授权与安全恢复；若 approvals 表信息不足，不伪造审批，
  再评审迁移 0007。
- 数据导出/擦除：session/profile 导出、dry-run、擦除前备份与二次确认。
- 文本/PDF 附件敏感内容扫描，记录 finding 类型而非正文。

### 35.6 验收与非目标

`make check`、`make m13-gate`、策略矩阵、审计脱敏、age 备份/篡改/错误
identity、doctor 无密钥输出、v1.8 互开通过；无安全默认放宽。
非目标：多租户/RBAC、远程 API/TLS、TUI/Web 大改、SQLite 全库加密、子
Agent 预算树。

---

## 36. 架构变更提案：v1.10 可观测性与自动化收尾（M14）

> 状态：2026-12-08 经用户确认方向 A，M14 规划中。零迁移，schema 保持 v6。
> P0 完成 v1.8/v1.9 遗留的队列可观测、子 Agent 预算树、附件扫描、延迟指标
> 与长稳压测；P1 评估 always/tool 授权与 profile 数据导出/擦除。

### 36.1 目标与边界

- 把“能运行”提升为“可观察、可解释、可长期运行”：队列/预算/工具/定时任务
  状态在 Dashboard、doctor、Prometheus 与审计中一致可见。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF 与本地同步边界。
- 不新增数据库迁移；复用 `session_queue`、`usage_events`、`tool_audit`、
  `sessions.parent_session_id` 与现有 sidecar。
- 指标/队列面板/doctor 只输出计数、状态、时长与脱敏标识，不输出正文、
  prompt、命令原文、principal 或 session id 作为标签。
- 72h soak 仍为发布前人工门禁；CI 跑 15s/60s 缩放版与故障注入。

### 36.2 队列可观测性（完成 M12-04）

- 复用现有 `GET /local/sessions/{key}/queue`、`shelton session queue list/clear`
  与 doctor `session_queue` 检查；不新增写路径。
- Dashboard sessions 数据增加只读 `queue` 投影：`queued`、`dispatched`、
  `interrupted`、`terminal` 与最老 queued 的年龄；不包含消息正文。
- Dashboard 会话表显示队列计数与最老等待时间；排队项为空时显示 `-`。
- doctor 输出 queued/dispatched/interrupted/terminal 计数与最老 queued 年龄；
  查询失败只降级为 warn，不阻止启动。
- 所有查询必须能在 serve 持锁时只读执行，不创建 actor、不触发 turn、不写库。

### 36.3 子 Agent 预算树（完成 M12-07）

- 预算树根为触发委派的父 conversation；子 Agent conversation 通过
  `sessions.parent_session_id` 归属根。树的 usage 聚合 `usage_events`，包含
  已完成子 Agent；独立 cron conversation 不进入任何父树。
- 根 Runner 与所有子 Runner 共享一个树级预算对象：
  - token 上限按树累计，子 turn 与父 turn 都在每次模型调用前预留/结算；
  - 成本上限按根 conversation 及其后代的 `usage_events` 聚合；
  - 子 Agent 可配置更低上限，但不得超过根剩余预算；
  - 根预算耗尽时取消未完成子 Agent 批次，已产生工具结果保留，未执行工具写
    `CANCELED`，不重放。
- 预算事件沿用 `budget.warning`/`budget.exceeded`/`budget.cost_unknown`，
  detail 只含 dimension/used/limit/percent 与 tree root，不含 prompt/命令。
- 树级取消与父会话 `/stop`、`/new`、删除、gateway 断连和子 Agent 正常完成
  的语义一致；不改变子 Agent 固定深度 1。
- 不以新增表实现树关系；若现有 `sessions` 血缘不足，才单独评审迁移 0007。

### 36.4 Prometheus 延迟与错误指标（M14-04）

在现有只读 `GET /local/metrics` 快照上增加低基数 histogram/counter：

- `shelton_turn_duration_seconds{source,status}`；
- `shelton_provider_request_duration_seconds{provider,status}`；
- `shelton_tool_call_duration_seconds{tool,status}`；
- `shelton_queue_wait_seconds{source}`；
- `shelton_cron_run_duration_seconds{status}`；
- `shelton_metrics_collect_errors_total{source}` 保持既有语义。

约束：

- 标签只使用固定枚举、已知工具名/渠道名；不使用 session、principal、命令、
  job id、URL 或模型输出作为标签。
- histogram bucket 固定；单次 scrape 仍 5s 超时；单源失败只递增
  `collect_errors` 并返回其余分组。
- 指标只增不减；重启后清零；不持久化、不写数据库。
- Dashboard 不直接抓取 Prometheus；仅展示队列/预算摘要。

### 36.5 长稳与故障注入门禁（M14-05）

- 新增 `scripts/m14-gate.sh` 与 `make m14-gate`：
  - 组件测试：队列、预算树、附件扫描、指标、doctor/Dashboard 投影；
  - 真实二进制 demo：真实 `serve` + fake provider，覆盖排队、预算树耗尽、
    附件 finding、Dashboard 队列面板与 `/local/metrics`；
  - 15s/60s soak：复用现有 soak harness，断言 0 失败、WAL 0、RSS/线程有界；
  - 故障注入：provider 500/超时、metrics 单源失败、队列恢复；
  - 72h soak 通过 `SOAK_DURATION=72h make soak` 人工执行并记录报告。
- 门禁不启动真实 Telegram/外部网络；不执行破坏性命令。

### 36.6 P1：授权与数据治理收尾

- always/tool 授权：默认关闭；显式 `approvals.persist_always` 才允许 shell
  `always` 跨重启，带 TTL 与撤销；tool `always` 默认仍进程内。只存哈希，
  不存命令原文；损坏/过期时 fail-closed 忽略。不自动恢复 pending 审批。
- profile 数据导出/擦除：导出只含用户可读数据，排除 `.env`/密钥/运行 token；
  擦除默认 dry-run，必须先备份、独占 profile 锁并二次确认；不改变
  `session delete` 语义。
- 若需要新增表/列，先单独评审迁移；v1.10 P0 不依赖 P1。

### 36.7 验收与非目标

验收：`make check`、全量 `-race`、`make m14-gate`、15s soak、Markdown 与
安全语料通过；Dashboard/doctor/指标无正文与密钥；预算树取消/超限/独立 cron
矩阵通过；附件 finding 只记录类型；无已知 P0。

非目标：多租户/RBAC、远程 API/TLS、TUI/Web 大改、SQLite 全库加密、向量
数据库、72h soak 自动化到 CI、工具调用级全链路 tracing（P2）。

---

## 37. 架构变更提案：v1.11 CLI 与 Paseo 交互增强（M15）

> 状态：2026-12-09 经用户请求整理为下一版本重点，M15 规划中。零迁移，
> schema 保持 v6；不新增第三方依赖。

### 37.1 目标与边界

- 把 `shelton` CLI 和 ACP/Paseo 桥接从“能调用”提升为“可发现、可诊断、
  可解释”：用户能知道命令、当前会话、预算、压缩与错误原因。
- Paseo 的 `shelton acp` 仍是瘦客户端：不打开 SQLite、不取 profile 锁、
  不启动第二个 runtime；所有命令继续走 Local API 统一命令面。
- 不改变审批、硬黑名单、gateway 默认拒绝、路径/SSRF 与本地同步边界。
- 不新增数据库迁移；命令元数据从 `internal/command` 注册表生成。
- 不在 Paseo 中显示正文、prompt、命令原文、principal 或密钥。

### 37.2 ACP 就绪检查与 Paseo 诊断

- `shelton acp --ensure-serve`：启动 ACP 前检查 Local API `/healthz`；
  未运行时不进入 JSON-RPC 循环，向 stderr 输出结构化错误和 systemd 提示。
- 默认不自动启动 `serve`，避免并发启动/profile 锁冲突；可显式提供
  `--start-serve`，但必须在启动失败时 fail-closed。
- `shelton paseo doctor`：只读检查 Paseo provider 配置中的 `shelton` 命令、
  二进制版本、serve 健康、profile 锁和 ACP 版本；不修改 Paseo 配置。
- Paseo 未安装/未配置只报类别，不读取或输出无关 token。

### 37.3 命令发现与 ACP 广告

- 从 `command.Registry` 生成稳定命令元数据：名称/别名、usage、summary、
  idle-only、是否接受附件。
- `shelton acp --print-commands --json` 输出上述元数据，供 Paseo 或脚本使用。
- ACP `session/new` 后优先发送 `available_commands_update`（若 Paseo 支持
  ACP 该扩展）；否则发送一条简短的 `/help` 提示，不污染普通回复。
- `/help` 的文本和 `--print-commands` 必须同源，避免两套命令列表漂移。
- 未知斜杠命令仍拒绝且不进入模型；命令元数据不包含隐藏参数或密钥。

### 37.4 会话与预算可见性

新增运行时命令（ACP、attach、Web/本地命令面共用）：

- `/session`：ACP session id ↔ Shelton session id、conversation id、session key、
  workspace、model、状态、context 估算、queue 计数。
- `/budget`：本 turn token/cost 使用量、配置上限（`0` 显示 disabled）、
  最近一次 stop reason、最近一次压缩方式（模型/确定性 fallback）。
- `/compact`：输出压缩前后 token 估算、summarized messages、旧/新 segment、
  fallback 原因（仅错误类别，不输出 provider 原文）。
- `/status` 保留现有 turn/queue/审批信息，并增加 runtime version 与 ACP key。

### 37.5 附件与命令路由

- 斜杠命令必须在附件处理之前分流：`/status` 等命令始终走命令面。
- 不接受附件的命令返回稳定拒绝：
  `/<command> does not accept attachments`；不得调用模型。
- 只有普通消息才解析图片/文本附件；保持现有附件上限、扫描和审计。
- 命令路径不写附件引用，不把附件内容带入命令输出。

### 37.6 CLI 运行态与错误可读性

- 新增只读 `shelton status`：版本、serve 状态、profile lock、schema/WAL、
  queue、活跃 sessions、预算与最近错误摘要；不重启服务。
- 新增只读 `shelton logs [--lines N] [--json]`：默认最新每日文本日志的
  脱敏尾部；不跟随、不输出密钥；`--follow` 留 P1 并需 TTY 限制。
- 顶层 CLI 和运行时 `/help` 统一描述；提供 bash/zsh/fish completion。
- `shelton paseo setup`（P1）：打印/校验 provider 配置建议，不自动改
  用户文件；用户显式 `--write` 才写入并先备份。

### 37.7 P1 与 P2

P1：

- `/doctor`：只读显示 config、DB/schema、provider、serve、队列摘要。
- `/find <query>`、`/sessions [limit]`：复用只读会话检索，不打印 transcript。
- `/resume <session-id>`：在 ACP 会话内切换/重新绑定到已有 Shelton 会话；
  需要明确“当前 ACP session 与新 Shelton session”的映射。
- `shelton logs --follow`、`shelton paseo setup --write`。

P2：

- ACP `mcpServers` 支持（或明确保持不支持并提供说明）。
- `session/load` 重放工具调用摘要与截断可见提示。
- Paseo 命令补全的端到端适配（依赖 Paseo 版本）。

### 37.8 验收与非目标

验收：Paseo 在 serve 停止时得到可操作错误；`--print-commands` 与 `/help`
同源；`/session`/`/budget` 信息与日志一致；带附件的 `/status` 不进入模型；
`shelton status` 只读、无正文/密钥；`make check`、全量 `-race`、
`make m15-gate`、Markdown 与安全语料通过；schema 保持 v6。

非目标：远程 API/TLS、多租户/RBAC、Bubble Tea TUI 重写、数据库迁移、
自动修改 Paseo 配置、把 Paseo MCP 变成 Shelton MCP。

---


## 38. 架构变更提案：会话恢复、分支与归档（M17）

> 状态：2026-12-13 经用户确认；M17-00..M17-04 已实现，schema v7，M17-06
> 门禁与发布进行中。目标是保留 Shelton 的
> session-key + 多入口 + Actor 串行模型，补齐 Codex 风格的
> Resume / Fork / Archive 语义，不引入 rollout 文件或事件溯源存储。

### 38.1 目标与非目标

目标：

- 用户可以从 Dashboard、CLI、attach、ACP 继续过去的对话；
- 同一任务可以用同一 session key 在多个入口共享；
- 同一 session 同一时刻只有一个 running turn；
- 可以从历史 conversation 派生独立分支；
- 可以隐藏历史 conversation 而不删除；
- 旧 session segment 保持不可变，避免原地改写历史。

非目标：

- 不引入 Codex 的 per-session rollout JSONL；
- 不引入 append-only SessionEvent 存储；
- 不把 messages 改为事件投影；
- 不改变压缩产生新 segment 的现有模型；
- 不做多租户/RBAC；
- 不做跨机器单会话文件复制。

### 38.2 领域模型

```text
conversation
  ├─ session segment A
  ├─ session segment B（压缩）
  └─ session segment C（resume 续写）

session key
  └─ session_bindings → conversation + active segment
```

新增语义：

| 动作 | 对象 | 结果 |
|---|---|---|
| Resume | conversation | 绑定 key 到 active segment，或创建续写 segment |
| Fork | conversation + boundary | 新 conversation，复制历史 |
| Archive | conversation | 隐藏，不删除 |
| Unarchive | conversation | 恢复可见 |
| Continue | compressed segment | 跟随 active child |

旧 session segment 不可变；Resume 不重新打开旧 segment，而是：

- 有 active segment：直接绑定；
- interrupted：Reactivate；
- ended：在同一 conversation 下创建新的 active 续写 segment；
- compressed：跟随 active child。

### 38.3 Resume

API 输入：

```text
session id 或 conversation id
target session key
switch（是否允许从其他 conversation 切换 key）
```

规则：

- key 未绑定：绑定目标 conversation；
- key 已绑定目标 conversation：切到 active segment；
- key 绑定其他 conversation：
  - `switch=false` → `SESSION_KEY_CONFLICT`；
  - `switch=true` → 结束旧段（`end_reason=resumed_other`）后绑定；
- 当前 key 有 running turn、排队消息、pending approval 或未完成子 Agent：
  默认拒绝；不静默取消；
- archived conversation 默认拒绝，要求先 unarchive；
- 返回 `followed_compression` 和实际 active session id；
- 审计 `session.resumed`，不记录正文。

### 38.4 Fork

Fork 从源 conversation 的已完成 turn 边界复制历史，创建新 conversation。

规则：

- 默认边界为最后一个完整 turn；
- 禁止在 running turn、未完成 tool call、无对应 tool result 的 assistant
  tool-call 处切分；
- 复制 messages（role/content/tool_calls/tool_call_id/reasoning/extras），
  重新分配 seq 与 session id；
- 复制 workspace metadata；
- 不复制 usage、approvals、tool audit、排队消息、gateway binding；
- 新 conversation 记录 `parent_conversation_id` 和
  `metadata.forked_from_session_id`/`forked_from_message_id`；
- 新 session `source=fork`，`parent_session_id` 指向源最后 segment；
- 新 key 必须不同，或显式 `replace_key=true`；
- 审计 `session.forked`。

### 38.5 Archive / Unarchive

Archive 以 conversation 为单位：

- 要求无 running turn、无排队消息、无 pending approval；
- 不删除 messages/FTS/usage/audit；
- 默认从 Sessions/list/recent 隐藏；
- Chat 解析 archived key 返回 `CONVERSATION_ARCHIVED`；
- `include_archived=true` 可查询；
- Unarchive 恢复可见，但不自动 Resume；
- Delete 保持现有永久级联删除语义，与 Archive 分离。

### 38.6 Turn-level ownership

保留 Actor，不采用 Codex 的 thread-level owner。

```text
多个入口可以连接同一 session key
同一时刻只有一个 running turn
turn 结束后任何授权入口都可以继续
```

约定：

- idle 时任何入口可 Submit；
- running 时按消息策略：interrupt、queue 或 reject；
- `/stop`、`/approve` 任意授权入口可执行；
- approval 结果广播给所有订阅者，重复决定返回已处理；
- 事件可携带 `turn_id`、`entry_kind`、`client_id` 供展示；
- 不阻止客户端连接，只串行化 turn。

### 38.7 数据模型（schema v7）

conversations 新增：

```text
archived_at
archive_reason
forked_from_conversation_id
```

sessions 复用：

```text
parent_session_id
status
end_reason
source
metadata
```

Resume 续写段：

```text
source = resume
parent_session_id = 上一段 session id
status = active
```

Fork 新 conversation 使用新 conversation/session id；旧数据不改。

新增索引：

```text
conversations(archived_at)
sessions(conversation_id, status)
sessions(parent_session_id)
```

迁移前自动备份；v7 不兼容旧二进制，回滚需恢复 v6 备份。

### 38.8 Local API

新增：

```text
POST /local/sessions/{id}/resume
POST /local/sessions/{id}/fork
POST /local/sessions/{id}/archive
POST /local/sessions/{id}/unarchive
GET  /local/sessions?include_archived=true
GET  /local/sessions/{id}/lineage
```

请求示例：

```json
{"key":"web:local:default","switch":true}
```

```json
{"key":"web:local:fork-1","before_message_id":"msg-...","title":"分支"}
```

错误码：

```text
CONVERSATION_ARCHIVED
SESSION_KEY_CONFLICT
SESSION_RUNNING
SESSION_QUEUE_NOT_EMPTY
SESSION_APPROVAL_PENDING
FORK_INVALID_BOUNDARY
FORK_MID_TURN
```

所有写操作要求 Bearer 认证；Dashboard 写操作还要求现有 CSRF 头、同源
校验与 `confirm`。

### 38.9 Runtime

新增：

```text
ResumeSession
ForkConversation
ArchiveConversation
UnarchiveConversation
```

Runtime 负责：

- 解析 session/conversation；
- 校验 archived/running/queue/approval；
- 找 active segment 或创建续写 segment；
- 结束旧 key 绑定（switch）；
- 更新 binding；
- 复用/重建 Actor；
- 清理旧审批与队列；
- 审计；
- 与 `createMu`/lifecycle 锁协调。

同一 profile 仍只允许一个 Runtime；同一 conversation 不允许两个 active
segment；同一 key 的 turn 仍由 Actor 串行。

### 38.10 CLI

新增：

```bash
shelton session resume <id> --key <key> [--switch]
shelton session fork <id> --key <new-key> [--before <message-id>] [--title ...]
shelton session archive <id>
shelton session unarchive <id>
shelton session list --include-archived
```

P1：

```bash
shelton chat --resume <id>
shelton attach --resume <id>
shelton chat --continue
shelton chat --last
```

离线 Resume 需停 serve 并持有 profile 锁；在线 Resume 走 Local API。

### 38.11 Dashboard

Sessions 详情增加：

```text
Resume in Chat
Fork
Archive
Unarchive
```

行为：

- Resume 切换 Chat key 并打开目标 active segment；
- Fork 要求新 key/标题，创建后打开新会话；
- Archive 确认后隐藏；
- archived filter；
- Recent 排除 archived；
- Chat header 显示 conversation/session/key；
- 移动端操作放入详情操作区；
- 所有写请求沿用现有 CSRF 与审计。

### 38.12 ACP / Gateway

P0：

- 保持现有 ACP `acp_<32hex>`/`acp:local:<hex>` 行为；
- ACP session/load 不回归；
- ACP 会话仍可通过 `attach --session acp:local:<hex>` 继续。

P1：

- 评估 `shelton acp --session-key <key>` 或 ACP 扩展，使 Paseo 可加载任意
  Shelton session；
- 必须校验 workspace、单 writer、有界历史重放；
- gateway `/resume` 需要 principal/scope 校验；
- cron/subagent 默认不可 Resume/Fork；
- archived conversation 不参与新 gateway binding。

### 38.13 安全与审计

- Fork 复制敏感历史，认证边界与原 conversation 相同；
- 不复制 pending approval/queued message；
- Archive 不等于 Delete；
- 审计 `session.resumed`/`session.forked`/`session.archived`/
  `session.unarchived`，只含 ID/来源/结果，不含正文；
- 多入口共享时 UI 明示 Stop/Approve 会影响所有连接；
- 不在日志、错误或 URL 中输出 token、session key 正文或消息内容。

### 38.14 测试与验收

Store：

- v6→v7 迁移与备份；
- archive 过滤/unarchive；
- resume active/interrupted/ended/compressed；
- fork 复制 messages/FTS/counts，不复制 usage/approvals/queue；
- key 冲突/切换；
- 事务回滚、并发、race。

Runtime/API：

- 同 key 多入口；
- running/queued/approval 时 resume 拒绝；
- switch 结束旧段；
- approval 竞争；
- archived key 拒绝；
- CSRF/认证/错误码。

Dashboard/CLI/ACP：

- Resume/Fork/Archive/Unarchive；
- archived filter；
- 移动端；
- ACP 现有 load 不回归；
- 浏览器 smoke。

验收：

- 旧 conversation 可继续且旧 segment 不变；
- Fork 后原 conversation 字节不变，新 conversation 独立；
- Archive 默认隐藏、可恢复、不可直接 Chat；
- 压缩段 Resume 跟随 active child；
- 同 session 不出现两个 active segment；
- `make check`、全量 `-race`、m17-gate、浏览器 smoke 通过。

### 38.15 分阶段任务

```text
M17-00 设计冻结
M17-01 schema v7 + Store Resume/Fork/Archive
M17-02 Runtime + Local API + turn ownership
M17-03 CLI
M17-04 Dashboard
M17-05 ACP/Gateway 适配
M17-06 集成门禁与发布
```

### 38.16 关键决策

| 问题 | 决策 |
|---|---|
| Resume ended session | 创建续写 segment，不重开旧段 |
| Resume 压缩段 | 跟随 active child |
| Fork 边界 | 最后一个完整 turn |
| Archive 范围 | conversation 级 |
| archived 能否 Chat | 默认拒绝 |
| key 切换 | 显式 `switch=true`，结束旧段 |
| 多入口 writer | turn-level，不是 thread-level |
| 存储 | 保留 SQLite messages，不引入 rollout |
| ACP 跨入口 | P1 评估，不阻塞 P0 |

---

## 附录 A：配置示例

```yaml
config_version: 1
profile: default

server:
  # serve 模式监听本地 Unix socket；默认不监听 TCP
  socket: '${SHELTON_HOME}/run/shelton.sock'
  auto_start: false

model:
  default: openrouter/anthropic/claude-sonnet-4.6
  fallbacks:
    - openrouter/deepseek/deepseek-chat
  max_output_tokens: 8192
  temperature: 0.7

providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
  anthropic:
    type: anthropic_messages
    api_key_env: ANTHROPIC_API_KEY
  local:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key: "local"

auxiliary:
  compression:
    model: local/qwen3-8b
  title:
    model: local/qwen3-4b
  approval:
    model: local/qwen3-8b

agent:
  max_iterations: 200
  max_tokens_per_turn: 120000
  max_cost_per_session_usd: 5
  interrupt_behavior: interrupt   # interrupt | queue
  workspace: "."

context:
  preflight_threshold: 0.50
  gateway_threshold: 0.85
  protect_last_n: 20
  micro_compact_chars: 50000
  artifact_ttl_days: 30

memory:
  memory_limit_chars: 2200
  user_limit_chars: 1375
  auto_curate: false

skills:
  external_dirs: []
  index_token_budget: 3000
  allow_agent_create: true

terminal:
  backend: local                 # local | docker | ssh
  timeout_seconds: 180
  max_output_chars: 50000
  env_passthrough: []
  docker:
    image: debian:bookworm-slim
    read_only_root: true
    network: none
  ssh:
    host: ""
    port: 22
    user: ""
    key: ""                 # local private key path; empty uses ssh-agent/defaults
    known_hosts: ""         # local known_hosts; empty uses OpenSSH defaults
    workspace: ""           # absolute existing remote directory

approvals:
  mode: manual                   # manual | smart | off
  timeout_seconds: 300
  command_allowlist: []

gateway:
  enabled: true
  default_deny: true
  pairing:
    enabled: true
  telegram:
    enabled: false
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users: []
    allow_all_users: false
  webhook:
    enabled: false
    listen: "127.0.0.1:8787"
    shared_secret_env: WEBHOOK_SECRET

cron:
  enabled: true
  max_parallel_jobs: 2
  default_timeout_seconds: 1800
  catch_up_grace_seconds: 3600

delegation:
  enabled: true
  max_concurrent_children: 3
  max_iterations: 50
  max_spawn_depth: 1
  model: ""                      # 空 = 继承父模型

mcp:
  servers: {}
  # filesystem:
  #   command: npx
  #   args: ["-y", "@modelcontextprotocol/server-filesystem", "/home/me"]
  #   env: {}
  #   tools: { include: ["*"], exclude: [] }

security:
  scan_context_files: true
  scan_skills: true
  scan_memory: true
  redact_secrets: true
  ssrf_protection: true
  protected_paths:
    - "~/.ssh"
    - "~/.shelton/.env"
    - "/etc"

logging:
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
  audit_file: '${SHELTON_HOME}/logs/audit.jsonl'
```

---

## 附录 B：SKILL.md 示例

```markdown
---
name: fix-go-test
description: 定位并修复 Go 项目中的失败测试，遵循最小改动原则
version: 1.0.0
metadata:
  shelton:
    tags: [go, testing]
    category: engineering
    requires_tools: [terminal, read_file, patch]
---

# Fix a Failing Go Test

## When to Use

当用户要求修复 Go 测试失败，或 CI 报告测试失败时。

## Procedure

1. 运行 `go test ./...`，记录第一个失败包与用例。
2. 读取失败用例与相关源码，确认失败是断言、编译错误还是数据问题。
3. 写一个最小复现；优先修复根因，不修改测试来掩盖问题。
4. 运行目标测试，再运行包级测试，最后运行全量测试。
5. 总结修改文件、失败原因、验证命令。

## Pitfalls

- 不要用 `t.Skip` 或删除断言来“修复”失败。
- 注意测试缓存：必要时使用 `-count=1`。
- 并发测试失败可能与 `-race` 有关，先复现再改。

## Verification

- 目标测试通过；
- 包级测试通过；
- `go vet ./...` 无新增问题；
- 如果项目有 `make test`，执行它。
```

---

## 附录 C：系统 Prompt 结构示意

```text
[block 1: identity]
You are Shelton, a personal agent running on the user's machine.
... SOUL.md content ...

[block 2: operating rules]
- Use tools when they are more reliable than guessing.
- Ask for clarification only when necessary.
- Keep responses concise unless the user asks for detail.
- Never expose secrets; never write them to memory.
- Save durable facts with the memory tool.
- Create a skill after a complex, reusable workflow.

[block 3: memory snapshot]
MEMORY (your personal notes) [42% — 924/2,200 chars]
...
USER PROFILE [30% — 412/1,375 chars]
...

[block 4: skills index]
Available skills (use skills_list/skill_view to load):
- fix-go-test: 定位并修复 Go 项目失败测试
- telegram-briefing: 每日摘要投递
...

[block 5: project context]
# Project Context
## AGENTS.md
... (scanned; truncated) ...

[block 6: tool guidance]
- Prefer read_file/patch over terminal for file edits.
- Use terminal for builds/tests.
...

[block 7: model guidance]
...

[transient: budget warning]
Context usage is high; prefer compact tool output.
```

---

## 附录 D：与 Hermes 的功能映射

| Hermes 能力 | Shelton 设计 | 优先级 |
|---|---|---|
| AIAgent 统一循环 | `agent.Runner` + `SessionActor` | P0 |
| 3 种 API 模式 | Provider adapters | P0/P1 |
| 70+ tools / 28 toolsets | ~20 核心工具 + MCP + toolset 预设 | P0/P1 |
| 终端 7 种后端 | local P0；docker/ssh P1 | P0/P1 |
| SQLite + FTS5 + trigram | 同构 | P0 |
| MEMORY.md / USER.md | 同构，简化为 `§` 分隔 | P0 |
| session_search | 同构 | P0 |
| Skills 渐进披露 | 同构 | P0 |
| Agent 自建技能 | `skill_manage` | P0 |
| 上下文压缩/缓存 | 同构 + 微压缩 | P0 |
| 子 Agent 委派 | `delegate_task` + 后台结果事件 | P1 |
| Cron | 同构 + 脚本模式 | P1 |
| Gateway 20+ 平台 | Telegram + Webhook + 接口 | P0/P1 |
| 授权/配对 | 同构 | P1 |
| MCP client | 同构 | P1 |
| 插件系统 | MCP + hook 子进程 | P1 |
| Profiles | 多 home 目录 + 运行时锁 | P1 |
| 审批/硬黑名单 | 同构 | P0 |
| 容器沙箱 | Docker P1；SSH P1 | P1 |
| Web Dashboard | 本地 Web UI | P1 |
| Desktop/语音/RL | 非目标 | — |

---

## 参考资料

- Hermes Agent 官方架构文档：<https://hermes-agent.nousresearch.com/docs/developer-guide/architecture>
- Hermes Agent 官方 Agent Loop 文档：<https://hermes-agent.nousresearch.com/docs/developer-guide/agent-loop>
- Hermes Agent 官方工具运行时文档：<https://hermes-agent.nousresearch.com/docs/developer-guide/tools-runtime>
- Hermes Agent 官方记忆文档：<https://hermes-agent.nousresearch.com/docs/user-guide/features/memory>
- Hermes Agent 官方 Skills 文档：<https://hermes-agent.nousresearch.com/docs/user-guide/features/skills>
- Hermes Agent 官方 Gateway 文档：<https://hermes-agent.nousresearch.com/docs/developer-guide/gateway-internals>
- Hermes Agent 官方会话存储文档：<https://hermes-agent.nousresearch.com/docs/developer-guide/session-storage>
- Hermes Agent 官方委派文档：<https://hermes-agent.nousresearch.com/docs/user-guide/features/delegation>
- Hermes Agent 官方 Cron 文档：<https://hermes-agent.nousresearch.com/docs/user-guide/features/cron>
- Hermes Agent 官方安全文档：<https://hermes-agent.nousresearch.com/docs/user-guide/security>
- Hermes Agent 官方上下文文件文档：<https://hermes-agent.nousresearch.com/docs/user-guide/features/context-files>
- Hermes Agent 仓库：<https://github.com/NousResearch/hermes-agent>
- SQLite FTS5：<https://www.sqlite.org/fts5.html>
- modernc.org/sqlite：<https://pkg.go.dev/modernc.org/sqlite>
