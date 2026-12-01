# Shelton 当前架构总结

> 基线：2026-12-02，M0–M2-10、M3-01 与 M3-02 已完成。
>
> 本文描述**仓库中已经实现并通过测试的架构**，不是路线图。设计意图与取舍以 [`design.md`](./design.md) 为唯一事实来源；执行状态以 [`PLAN.md`](./PLAN.md) 为准。两者与本文冲突时，先修正本文。
>
> ACP 尚未实现，不属于当前架构；M3-01 Docker 与 M3-02 SSH 执行后端已完成，下一项计划任务是 `PLAN.md` 的 **M3-03 Anthropic Messages Adapter**。

---

## 1. 一句话架构

Shelton 是一个**本地优先、自托管、单二进制的 personal agent**。它采用 Go 编写的**模块化单体**：CLI/TUI、常驻网关、cron、本地 HTTP API 都只是入口适配器，共享同一套 `Runtime`、`AgentRunner`、工具、Provider、SQLite 与安全策略；一个 profile 同一时间只有一个运行时进程、一个 SQLite 写者。

```text
一个二进制 shelton
├─ CLI / REPL / attach
├─ 常驻 serve：Local API + Gateway + Cron
├─ 离线命令：cron / pairing / session search / usage / doctor
└─ 全部复用：Agent 核心 + 工具 + Provider + Store + 安全
```

技术基线：

| 项目 | 当前实现 |
|---|---|
| 语言 | Go 1.25.0，`CGO_ENABLED=0` |
| module | `shelton` |
| 直接第三方依赖 | `gopkg.in/yaml.v3`、`modernc.org/sqlite`（纯 Go，含 FTS5） |
| 持久化 | SQLite WAL + FTS5；Markdown 记忆/技能；文件 artifacts |
| 进程模型 | 一个 profile 一个运行时；CLI 可通过 Unix Socket / 回环 TCP attach |
| 前端 | 纯 REPL（尚未引入 Bubble Tea TUI） |
| 执行环境 | `local`；`docker` 单容器后端与 `ssh` 远端后端已实现 |

---

## 2. 设计原则与硬不变量

1. **模块化单体**：所有模块编译进一个二进制，通过 Go interface 和进程内事件总线协作；不为未来拆分预埋网络调用。
2. **单一事实来源**：会话、任务、用量、审批、审计在 SQLite；人格、记忆、技能在 Markdown；大输出在 artifacts；配置在 YAML。
3. **平台无关的 Agent 核心**：CLI、Telegram、Webhook、cron、subagent 都调用同一个 `agent.Runner`，不复制模型循环。
4. **Prompt 稳定优先**：系统 prompt 在无显式操作时保持字节级稳定；记忆、技能索引、项目上下文在会话内冻结。
5. **会话串行**：同一 session key 同时只有一个运行中的 turn，由 `SessionActor` 独占内存历史，禁止并发修改。
6. **持续落盘**：user/assistant/tool 消息产生后尽快写入 SQLite；压缩不删除历史，而是创建新的 session 段。
7. **默认安全**：gateway 默认拒绝未知用户；危险操作默认审批；硬黑名单不可绕过；路径限制与进程边界始终生效。
8. **有界资源**：并发工具、子 Agent、cron job、输出大小、附件大小、token 上下文都有上限。
9. **显式装配**：`internal/app` 是唯一 composition root，显式注册 provider、工具、平台；不使用 `init()` 副作用。
10. **可观测性内建**：日志、审计、用量、健康检查是核心路径的一部分，不是后加功能。

---

## 3. 部署与进程模型

### 3.1 运行形态

| 形态 | 命令 | 启动内容 | profile 锁 | 说明 |
|---|---|---|---|---|
| 常驻运行时（推荐） | `shelton serve` | Runtime、Local API、已启用的 Gateway、Cron | 持有至退出 | 唯一推荐的长期运行形态 |
| 瘦客户端 | `shelton attach` | 无 DB、无模型调用 | 不持有 | 通过 HTTP/JSON + SSE 附着到 `serve` |
| 独立前台会话 | `shelton chat` | 独立最小 Runtime、一个 CLI 会话 | 持有至退出 | 不启动 gateway/cron/local API，与 `serve` 互斥 |
| 离线管理命令 | `shelton cron/pairing/session/usage/doctor` | 仅所需组件 | 视命令而定 | 与常驻运行时冲突时明确报错 |
| 一次性管道 | `shelton chat -q` | 同上 | 持有至退出 | 从 stdin 读一轮，无审批前端时 fail-closed |

**单运行时/profile** 由 `run/runtime.lock` 强制：同一 profile 的 `serve` 与 standalone `chat` 不能同时运行；需要独占访问 StateDB 的离线命令同样会获取相应锁并在冲突时明确报错，提示停掉 `serve` 或改用 `attach`。

### 3.2 常驻形态

```text
                 ┌─────────────────────────────────────────────┐
                 │ shelton serve（唯一运行时，持有 profile 锁）│
                 │                                             │
  Telegram ─────▶│ Gateway Router ─┐                           │
  Webhook  ─────▶│                 │                           │
                 │ Local API ──────┼──▶ Runtime / SessionActor  │
  attach   ◀────▶│ (Unix/TCP,SSE)  │        │                   │
                 │ Cron Engine ────┘        ▼                   │
                 │                     AgentRunner              │
                 │                          │                   │
                 │        ProviderRouter / ToolSet / Memory      │
                 │                          │                   │
                 │                    SQLite + Files             │
                 └─────────────────────────────────────────────┘
```

- `serve` 在启动时打开 SQLite、执行恢复、构造全局工具快照，然后启动 Local API、Gateway、Cron；SIGINT/SIGTERM 触发有序退出。
- `attach` 不打开数据库，只调用 Local API；断线后指数退避重连，并保持 session key。
- Windows 当前使用回环 TCP + bearer token；命名管道留待后续。

### 3.3 启动与退出顺序

启动：

1. 加载配置与 profile（flags > 进程环境 > `.env` > `config.yaml` > 默认值）。
2. 确保目录存在，获取 profile 锁。
3. 打开 SQLite，执行迁移；`Store.Recover` 做 WAL checkpoint、`quick_check`，把崩溃时残留的 running turn 标为 `interrupted`，恢复 cron 遗留状态。
4. 构造 Provider Router、审计 sink、审批 Broker、记忆/技能管理器、全局工具集/MCP、子 Agent 管理器。
5. 构造 Runtime；按配置启动 Gateway，再启动 Cron。
6. 启动 Local API，进入信号监听。

退出：

1. 停止接收新请求，关闭 Local API / Gateway / Cron。
2. 取消运行中的 turn，等待 Actor 落盘。
3. 关闭工具、MCP、子 Agent、Store（TRUNCATE checkpoint）。
4. 释放 profile 锁。

---

## 4. 逻辑分层

```text
┌──────────────────────────────────────────────────────────────┐
│ 入口层                                                       │
│  CLI/REPL   Local API + attach   Telegram   Webhook   Cron   │
└───────────────┬───────────────────────┬──────────────────────┘
                │                       │
┌───────────────▼───────────────────────▼──────────────────────┐
│ 装配与运行时                                                 │
│  internal/app：Runtime / Serve / Chat / Gateway / Cron       │
│  session.Actor：会话串行、邮箱、中断、压缩                    │
└───────────────┬──────────────────────────────────────────────┘
                │
┌───────────────▼──────────────────────────────────────────────┐
│ Agent 核心                                                   │
│  agent.Runner：turn 循环、工具调度、预算、事件、用量          │
│  prompt：系统 prompt 快照；ctxmgr：估算/压缩/artifacts        │
└───────┬──────────────────┬──────────────────┬────────────────┘
        │                  │                  │
┌───────▼────────┐ ┌───────▼─────────┐ ┌──────▼───────────────┐
│ Provider       │ │ Tool + Env      │ │ 状态与能力            │
│ Router         │ │ Registry/Set    │ │ Store / Memory       │
│ openai_chat    │ │ local / MCP     │ │ Skills / Approval    │
└───────┬────────┘ └───────┬─────────┘ └──────┬───────────────┘
        │                  │                  │
┌───────▼──────────────────▼──────────────────▼───────────────┐
│ 基础设施                                                     │
│  SQLite(WAL/FTS5) · 文件系统 · PathGuard · 注入扫描 · 脱敏   │
│  slog · 审计 JSONL · 用量/成本 · doctor · healthz             │
└──────────────────────────────────────────────────────────────┘
```

依赖方向整体为：

```text
cmd → app → agent / gateway / cron / subagent
    → provider / tool / store / memory / skill / session
    → model / config / security / observability
```

`internal/model` 只依赖标准库；`store` 不依赖 `agent`；`provider` 不依赖 `tool`/`session`；`agent` 只依赖抽象接口。`internal/app` 是唯一允许同时依赖所有实现包的包。

---

## 5. 模块职责

| 包 | 职责 |
|---|---|
| `cmd/shelton` | 仅解析参数、调用 `internal/app`；无业务逻辑 |
| `internal/app` | composition root：Runtime/Chat/Serve、工具与 MCP 装配、Gateway/Cron/Subagent 接线、审计、健康检查 |
| `internal/config` | YAML、`.env`、profile、路径、严格字段校验、默认值 |
| `internal/model` | Message/ToolCall/Usage/Session/Event/Error 等纯类型与消息序列校验 |
| `internal/agent` | `Runner.RunTurn`：模型循环、工具执行、取消、迭代预算、事件、用量记录 |
| `internal/prompt` | 固定顺序系统 prompt、SOUL/项目上下文、快照与哈希、缓存边界 |
| `internal/ctxmgr` | token 估算、预检压缩、结构化摘要、微压缩/artifacts |
| `internal/provider` | Provider 接口、模型目录、Router、定价 |
| `internal/provider/factory` | 从配置构造并显式注册 provider |
| `internal/provider/openai_chat` | 唯一已实现的模型 adapter（OpenAI-compatible Chat Completions） |
| `internal/tool` | Tool 接口、JSON Schema 校验、Registry、toolset/preset、冻结快照、结果脱敏/截断 |
| `internal/tool/builtin` | terminal/process/file/memory/session_search/skills/cronjob/delegate |
| `internal/env/local` | 本地进程执行：进程组、超时、环境白名单、有界输出；文件读写受 PathGuard 约束 |
| `internal/security` | 注入/凭据扫描、`PathGuard`、脱敏基础能力 |
| `internal/memory` | `MEMORY.md`/`USER.md` 的条目、上限、原子写、目录锁 |
| `internal/skill` | `SKILL.md` 发现/校验/索引/正文读取/管理 |
| `internal/session` | `Actor` 状态机、有界 mailbox、turn 串行、中断/压缩/关闭 |
| `internal/store/sqlite` | SQLite 迁移、单写路径、会话/消息/FTS/cron/subagent/usage/audit |
| `internal/localapi` | HTTP/JSON + SSE、Unix/TCP 认证、客户端 |
| `internal/gateway` | 平台适配器接口、授权、路由、投递、配对 |
| `internal/gateway/platform/telegram` | Telegram long polling、消息规范化、发送、附件 |
| `internal/gateway/platform/webhook` | HMAC 签名入站/回调、幂等、重试映射 |
| `internal/cron` | 调度解析、Engine、Service、run 恢复 |
| `internal/subagent` | worker pool、批次、子 Agent 生命周期、通知 |
| `internal/mcp` | stdio JSON-RPC MCP client、工具发现、命名空间、懒启动 |
| `internal/approval` | 硬黑名单、审批 Broker、决策/超时/session grant |
| `internal/command` | 斜杠命令注册表、别名/唯一前缀、运行策略 |
| `internal/observability` | slog handler、脱敏、审计辅助 |

---

## 6. Runtime 装配与资源所有权

### 6.1 常驻 Runtime

`app.OpenRuntime` 的核心顺序：

```text
LoadAndValidate
  → EnsureDirs
  → acquireProfileLock
  → NewLogger
  → sqlite.Open
  → Store.Recover
  → factory.NewRouter
  → auditSink
  → approval.Broker
  → memory.Manager
  → cron.Service + 无头 approval.Broker
  → newChatTools（local env、builtins、MCP）
  → skill.Manager
  → subagent.Manager
  → tool.Registry.Freeze（全局冻结工具快照）
  → Runtime
```

### 6.2 资源所有权

| 资源 | 所有者 | 生命周期 |
|---|---|---|
| profile 锁 | `Runtime` | `OpenRuntime` 获取，`Close` 释放 |
| SQLite Store | `Runtime` | 全进程共享，唯一写路径 |
| Provider Router | `Runtime` | 全进程共享 |
| 全局 `tool.Set` | `Runtime` | 启动时冻结，所有常驻 session Runner 共享 |
| 本地执行环境 / 进程管理器 / MCP Manager | `chatTools` | Runtime 关闭时统一关闭 |
| Memory / Skills Manager | `Runtime` | 全进程共享 |
| 审批 Broker | `Runtime` | 全局；按 approval/session 路由事件 |
| Cron Service / 子 Agent Manager | `Runtime` | 全进程共享 |
| 事件总线、Runner、Actor、审批路由 | `runtimeSession` | 每个 session key 一份，关闭时清理 |
| 子 Agent 工具集 | `subagentExecutor` | 每个子 Agent 独立 local env/registry，结束即清理 |

关键实现事实：

- **Runtime 只有一个全局工具集和一个全局 workspace**：`Runtime.toolSet` 在启动时冻结，所有 runner 共享；文件工具和本地终端都 rooted 在 `agent.workspace`。
- 每个 session 的 `runtimeSession` 拥有自己的事件总线、`agent.Runner`、`session.Actor`、审批路由；关闭 session 不会关闭全局工具。
- `Runtime` 用 `createMu` 串行化 session 创建，用 `sessions map` 保存活跃 Actor；同一 key 不会创建多个 Actor。
- `session_bindings` 把外部 key 绑定到 conversation + active session segment；压缩后 binding 重定向到子段。
- `app.Chat` 是独立的 composition 路径：同样自己加载配置、获取 profile 锁、打开 Store、构造工具与 Actor，但不启动 gateway/cron/local API。它不是 `serve` 的客户端。

> **架构含义**：当前 Runtime 不能天然支持“同进程内多个会话使用不同 cwd、不同 MCP 集合、不同工具集”。子 Agent 已经展示了 per-child 工具集的做法；若未来引入需要每会话隔离 workspace/MCP 的入口（例如 ACP），必须先补这一层能力，而不是直接复用全局 `toolSet`。

---

## 7. 会话、Actor 与并发

### 7.1 标识层级

```text
session key（外部路由键）
  └─ conversation（逻辑会话）
       └─ session segment（压缩代际，parent_session_id 链）
            └─ message（append-only，seq 单调）
```

- session key 由入口决定：Local CLI、gateway 的 `gw:<platform>:...`、cron、subagent 等。
- `session.ValidateKey` 约束格式；`Runtime.session` 首次访问时查找 binding，没有则创建 conversation + session。
- segment 状态只有 `active`、`ended`、`interrupted`。运行中的 turn 不改变 session 状态，而是在 `state_meta` 写 `runtime.running_turn.<turnID>` 标记。
- 崩溃恢复把带标记的 active segment 标为 `interrupted`；下次访问或 `--resume` 时用原 session id `ReactivateSession`，保留历史。
- 压缩创建新的 active 子段；旧段 `ended/compressed`，消息与 FTS 记录保留。

### 7.2 Actor 状态机

```text
             Submit / SubmitQueued
   idle ───────────────────────────▶ running
     ▲                                  │
     │        turn finished             │ Compact（仅 idle）
     └──────────────────────────────────┤
     │                                  ▼
     │                            compressing
     │                                  │
     └─────────────── Close ────────────┴──▶ closing
```

- 状态：`idle`、`running`、`compressing`、`closing`。审批等待不会改变 Actor 状态，审批响应绕过 Actor mailbox。
- mailbox 有界；同一 session 同时只有一个 turn。
- 运行中收到普通消息：默认**取消当前 turn 后排队新消息**；`SubmitQueued` / `/queue` 只排队不取消。
- `Interrupt` 取消当前 turn 的 context；取消后先持久化 assistant tool-call 与 `CANCELED` 工具结果，不写入部分 assistant 文本。
- `Compact` 仅 idle 可用；成功后 Actor 切换到新的子 session id，前端通过事件与 status 获知新 id。
- `Close` 停止接收、取消 turn、等待落盘，不阻塞其他 session。
- 每个 Actor 的 outcome 经内部转发通道交给监听者，不阻塞 turn 循环。

### 7.3 事件

Agent 事件通过 `EventBus` 推送到 SSE/attach、CLI 渲染和 gateway。当前事件类型：

```text
turn.started        model.started       model.delta
model.reasoning     model.usage         tool.started
tool.progress       tool.finished       approval.requested
approval.resolved   context.compressed   turn.finished
session.error
```

事件缓冲区有界；慢客户端会丢失可丢弃的进度事件，不阻塞 turn。

---

## 8. Agent 核心循环

`agent.Runner.RunTurn` 是唯一的模型执行路径：

```text
1. 追加 user message（持久化）
2. 获取/构建会话 PromptSnapshot（新会话读取记忆/技能索引；resume 兼容则复用）
3. 加载活跃段历史，ValidateSequence / Repair
4. 估算 token；必要时预检压缩（ctxmgr）
5. 构造 provider 请求：system blocks + 历史 + 工具定义
6. 流式调用 provider，发出 model.* 事件
7. assistant 返回 tool_calls：
     - 同批并行执行（上限 8）
     - interactive 工具整批串行
     - 结果按原始调用顺序落盘
     - 继续模型循环
8. 最终 assistant 文本落盘，发出 turn.finished
9. 记录 usage、tool audit、审批关联
```

Turn 终态：

| 状态 | 含义 |
|---|---|
| `completed` | 正常完成 |
| `canceled` | 被用户/gateway/关闭取消 |
| `budget_exceeded` | 达到单 turn 模型调用迭代预算，写入预算摘要 |
| `failed` | 模型/工具/内部错误 |

- 迭代预算默认 200 次模型调用；跨会话成本预算硬停止尚未实现。
- 每次模型调用记录 usage（含压缩摘要调用），成本按可选 `model.pricing` 估算。
- 每次工具调用记录 `tool_audit`：turn/tool call、参数/结果摘要、状态、耗时、审批 id。
- 大工具结果写 artifacts，模型只看到头尾预览；路径净化、`0600`、containment 校验。
- 所有工具结果都经过统一脱敏；对模型返回结构化错误 JSON，而不是 panic/未处理字符串。

---

## 9. Prompt 与上下文

### 9.1 系统 Prompt 固定顺序

实际实现为 9 个可选/必有块，顺序固定；空层省略：

```text
identity           身份 + SOUL.md
operating_rules    操作约束
memory             MEMORY.md / USER.md 冻结快照
skills             技能 L0 索引冻结快照
context_summary    压缩段的确定性/模型摘要（如有）
project_context    AGENTS.md、.shelton.md、CLAUDE.md、.cursor/rules 等
tool_guidance      工具使用总则
model_guidance     模型特有约束
transient          子 Agent 完成通知等（唯一不可缓存层）
```

- 所有层除 `transient` 外标记为可缓存；Provider 使用缓存边界。
- `SOUL.md` 追加到 identity；项目上下文有 20k rune 头尾截断。
- 系统 prompt 不包含时间戳、随机数、session id、实时 token 数。
- 记忆与技能索引只在**新建 prompt 快照**时读取；会话内冻结。`/skills reload` 才会重建并持久化快照。
- 快照包含内容哈希、模型信息、工具 schema 哈希；resume 时仅在兼容条件下复用。
- 记忆、技能索引、项目上下文在进入 prompt 前经过注入/凭据扫描。

### 9.2 上下文压缩

```text
预检（每次模型调用前）
  ├─ 估算 token 超过窗口 50% → 压缩
  ├─ 输入 + 预期输出超过 80% → 压缩
  └─ 手动 /compact（仅 idle）
        │
        ▼
保护最后 N 条消息，不拆 tool call/result 对
        │
        ├─ 用主 provider 生成结构化摘要
        └─ 失败时使用确定性摘要兜底
        │
        ▼
创建子 session segment（parent_session_id）
旧消息与 FTS 保留；binding 重定向；Actor 切换 session id
```

- 压缩摘要以 `context_summary` 块进入新段 prompt。
- 大工具结果在压缩前可先微压缩为 artifact + 头尾预览。
- `/compact` 与自动压缩走同一套计划；失败回滚，不丢历史。
- 压缩后发出 `context.compressed` 事件；attach 可跟随 active 子段。

---

## 10. Provider 层

```text
config.model.default
      │
      ▼
factory.NewRouter
      ├─ openai_chat         → provider/openai_chat.Client
      ├─ openai_responses    → 注册为 unavailable（未实现）
      └─ anthropic_messages  → 注册为 unavailable（未实现）
      │
      ▼
provider.Router.Resolve("provider/model")
```

- 当前唯一可用的 adapter 是 `openai_chat`，通过 OpenAI-compatible `/chat/completions` 工作；OpenAI、OpenRouter、DeepSeek、Ollama、llama.cpp 等只要兼容该协议即可配置。
- 原生 Anthropic Messages 与 OpenAI Responses adapter **未实现**；配置它们会得到明确的 unavailable 错误，而不是静默回退。
- API key 优先从 `api_key_env` 指定的环境变量读取；本地端点允许配置 literal key。密钥不进入日志、prompt、记忆或审计原文。
- 默认请求 SSE 流式响应；仅在尚未输出可见文本时，流式失败会回退一次非流式请求。
- Provider 选择是“按模型规格路由”；跨 provider 自动 fallback / credential pool 尚未实现。
- 定价表可选；usage 与成本按每个模型调用记录，cache read/write token 单独扣除。

---

## 11. 工具、执行环境与 MCP

### 11.1 工具契约

- 每个工具实现 `tool.Tool`：名称、描述、JSON Schema、toolset、可用性、执行函数。
- Registry 在注册和冻结时严格校验：名称、toolset、schema 根必须为 object 且 `additionalProperties=false`。
- `tool.Set` 是**不可变冻结快照**：启动时确定工具定义与 schema 哈希，模型看到的顺序稳定。
- 参数按 schema 严格校验；错误以结构化 JSON 返回模型；未知/不可用工具不执行。
- 结果统一脱敏；超限结果写 artifacts 并返回头尾预览；写失败时截断返回。

工具集与预设：

```text
toolsets: core, agent, memory, skills, mcp:<server>
presets:  cli, telegram, cron, subagent, readonly
```

### 11.2 已实现工具

| 类别 | 工具 |
|---|---|
| 终端/进程 | `terminal`、`process` |
| 文件 | `read_file`、`write_file`、`patch`、`search_files` |
| 记忆/检索 | `memory`、`session_search` |
| 技能 | `skills_list`、`skill_view`、`skill_manage` |
| 任务 | `cronjob`、`delegate_task` |
| MCP | `mcp__<server>__<tool>` |

- 子 Agent 预设会移除 `delegate_task`、`clarify`、`send_message`、`cronjob`、`code_execution`、`memory`、`skill_manage`，并继承父当轮冻结工具名中的 MCP 工具。
- cron 预设排除 `cronjob`、`memory`、`delegate_task`；readonly 预设排除写操作。
- `session_search` 注册在 memory toolset，但 cron 按工具名排除 memory 预设，因此仍可用。

### 11.3 执行环境

`env.Environment` 统一抽象 `Exec`/`Start`/文件操作；`app.newExecutionEnvironment` 按 `terminal.backend` 选择后端，并在每个组合根位置创建：

- **Runtime/standalone chat**：所有常驻会话共享同一个环境与进程管理器。
- **cron**：每个 run 创建独立环境，脚本与 Agent 任务的工具共用，结束时先关闭 process manager 再关闭环境。
- **subagent**：每个子 Agent 独立环境，结束时清理自己的后台进程与容器。

`local` 后端：

- 子进程使用进程组；取消时杀死整个进程组；超时终止；输出有界。
- 环境变量只传白名单（PATH/HOME/temp/locale 等）+ 显式配置；不继承全部环境。
- cwd 与文件工具 rooted 在 `agent.workspace`；`PathGuard` 做路径规范化、符号链接解析、workspace containment、保护路径检查。

`docker` 后端（M3-01）：

- 单个长生命周期容器；`--read-only`、`--cap-drop=ALL`、`--security-opt=no-new-privileges`、`--pids-limit=256`、`--init`、默认 `--network=none`，`/tmp` 为受限 tmpfs；workspace 以宿主绝对路径 bind mount 到容器内同一路径。
- 默认 `--user <宿主 uid>:<gid>`，避免 bind mount 产生 root 属主文件；镜像必须包含 `/bin/sh`。
- workspace 必须是项目目录；`/`、`/proc`、`/sys`、`/dev`、`/etc`、`/run`、`/boot`、`/var/lib/docker`、`/var/lib/containerd` 及系统级顶层目录会被拒绝，防止把宿主系统状态或 Docker 数据目录挂进容器。
- `terminal`/`process` 命令通过 `docker exec --workdir ... /bin/sh -c ...` 执行；环境变量沿用白名单，`HOME=/tmp`、`TMPDIR=/tmp`、`PWD` 由容器本地提供。
- 文件工具在 bind mount 的宿主侧复用 `local.Local`，保持 `PathGuard`、原子写、二进制检测与错误分类完全一致；容器内进程看到同一 workspace。
- 容器后端跳过宿主的危险命令审批（容器是边界），但硬黑名单仍先执行；启动超时、命令超时、取消与退出清理都有界。启动失败会 `docker rm -f` 清理。真实集成测试在 Docker daemon/镜像不可用时 skip。
- 限制：Windows 宿主不支持；后台命令的句柄是 docker CLI 进程，强杀不保证向容器内进程发信号。

`ssh` 后端（M3-02）：

- 使用系统 OpenSSH，每个环境一个 multiplex master（`-M -N -S` + 私有 `0700` control socket），启动时 `ssh -O check`，关闭时 `ssh -O exit` 并兜底 kill；连接复用，主机密钥严格校验，`BatchMode=yes`，可选 `known_hosts` 与私钥路径。
- 远端 workspace 必须是绝对已存在目录；握手用 `realpath -e` 解析，拒绝 `/`、系统目录与 `$HOME/.ssh`、`$HOME/.shelton`、`/etc` 内的路径。
- `Exec`/`Start` 通过 master 执行 `cd <cwd> && <command>`；超时/取消杀死本地 ssh 客户端进程组，输出有界。
- 文件工具由远端 POSIX 辅助脚本完成：`realpath` containment + 保护路径检查、有界读取（8 MiB、offset/limit）、`mktemp`+`chmod`+`mv` 原子写、GNU/BSD `stat`、`find -print0` 列表 + 本地 `path.Match`/Go `regexp`；固定退出码映射结构化错误。
- SSH 不是一次性沙箱，因此保留宿主审批与硬黑名单；`env_passthrough` 不支持并给 warning。远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离；cron workdir 仍按本地解析。
- 限制：无 SFTP/端口转发/远端 PTY；Glob/Grep 候选按 `find` 前 5000 个文件截断，Grep 逐文件往返；杀死本地客户端不保证同步终止远端进程；真实集成测试需 opt-in 远端环境。

### 11.4 审批

```text
tool request
  → 硬黑名单（永远拒绝）
  → 无头策略（cron/subagent：deny 或 allow_safe）
  → approvals.mode=off？放行（黑名单仍优先）
  → allowlist / session grant？放行
  → 发布 approval.requested，阻塞等待
       ├─ once / session / deny / timeout
       └─ always 需要二次确认
```

- 审批不经过 Actor mailbox，前端/TUI/gateway 直接调用 Broker。
- `smart` 模式目前是预留：启动时会 warning 并回退为 `manual`，不会静默降低安全性。
- 超时默认拒绝；session grant 只对同一 session 生效。
- shell 命令走 `Broker.Request`；MCP 等非 shell 工具走 `Broker.RequestTool`。
- 非 shell 工具的 `allow_safe` 只放行带 `readOnly` 注解的 MCP 工具；其余仍拒绝。
- 无前端（管道、one-shot、cron deny）时危险操作 fail-closed。
- 硬黑名单不可被 `off`、审批结果或 allowlist 绕过。

### 11.5 MCP

- 当前只支持 **stdio JSON-RPC 2.0**（协议 `2024-11-05`）。
- 按需懒启动；`initialize` → `notifications/initialized` → 分页 `tools/list` → `tools/call`。
- 工具命名 `mcp__<server>__<tool>`，toolset 为 `mcp:<server>`；支持 include/exclude 精确过滤。
- 子进程只传安全基线 env + 显式 env；stderr 有界；崩溃后指数退避重启。
- 结果视为不可信数据，包装为 `untrusted: true` envelope；文本/结构化结果有长度上限；blob 仅返回 MIME 与长度。
- MCP 工具注册到父 Agent、子 Agent、cron 的相应 registry；Runtime/Chat 关闭时统一清理。
- 仅 tools 能力；HTTP MCP、工具列表热刷新、Windows 子进程树清理尚未实现。

---

## 12. 持久化与数据模型

### 12.1 SQLite

- 路径：`<profile>/state.db`。
- 打开即设置 WAL、`foreign_keys=ON`、`busy_timeout`、`synchronous=NORMAL`。
- 迁移使用 `go:embed` + `schema_version`；当前 0001–0004。
- 所有写通过 Store 的串行写路径；所有 SQL 参数化。
- 退出时 TRUNCATE checkpoint；异常启动先 checkpoint 再 `quick_check(1)`。
- 只读工具 `OpenReadOnly` 使用 `mode=ro` + `query_only`，供 `usage`/`doctor` 只读取数。

实际表：

```text
conversations       逻辑会话族谱
sessions            session 段（压缩代际）
session_bindings    外部 key → conversation/active session
messages            append-only 消息
messages_fts        unicode61 FTS
messages_fts_trigram trigram FTS（CJK/子串）
state_meta          运行时标记（running turn 等）
cron_jobs / cron_runs
subagent_jobs       批次、任务、结果、投递状态
usage_events        每次模型调用
approvals           审批摘要
tool_audit          工具调用审计
```

- 时间统一 Unix 秒（UTC）。
- 消息保持严格角色交替；tool_call/tool_result 成对；并行工具结果按原始顺序落盘。
- `Store.Recover` 负责 WAL、完整性、崩溃 turn、cron run、子 Agent 的恢复标记。
- FTS 路由：纯 ASCII 用 `messages_fts`；每词 ≥3 rune 的非 ASCII 用 trigram；短 CJK 词回退参数化 `LIKE ... ESCAPE`。
- `session_search` 支持时间/来源/会话过滤、上下文窗口、不透明双向游标；查询词加引号，FTS 运算符不会进入语法。

### 12.2 文件与目录

```text
<profile>/
├─ config.yaml           配置（不含密钥）
├─ .env                  密钥，0600
├─ state.db              SQLite
├─ memories/
│  ├─ MEMORY.md
│  └─ USER.md
├─ skills/               本地技能
├─ skill-bundles/        技能包
├─ artifacts/            大工具输出
├─ gateway/pairings.json 配对状态（0600）
├─ logs/                 日志 + 每日 audit JSONL
└─ run/                  运行时锁、socket、PID、TCP token
```

默认 profile 直接位于 `~/.shelton`；命名 profile 位于 `<home>/profiles/<name>/`。

---

## 13. 记忆与技能

### 13.1 记忆

- `MEMORY.md` 与 `USER.md` 是 Markdown；条目以独立行 `§` 分隔。
- 默认上限：MEMORY 2200 rune，USER 1375 rune（按 Unicode code point 计）。
- 支持 add/replace/remove；唯一子串匹配；重复/超限返回当前状态而非静默覆盖。
- 原子写、`0600`、目录级跨 Manager 进程锁。
- 写入前做注入/凭据/不可见字符扫描；`ScanMemory` 额外叠加持久化后门检测。
- `MemorySnapshot` 按设计格式生成标题与百分比，只在新 prompt 快照构建时读取。
- `memory` 工具返回实时 entries/usage；cron/subagent/readonly 预设排除该工具。

### 13.2 技能

- 技能由 `SKILL.md` YAML frontmatter + Markdown 正文组成；严格校验。
- 发现本地 `skills/` 与只读 external 目录，深度 4；跳过隐藏/符号链接目录；本地同名优先。
- 平台/工具条件过滤；按类别 + 名称稳定排序；L0 索引受 token 预算限制。
- 支持 L2 正文与受支持目录的 L3 文件读取；每个技能独立 PathGuard。
- 拒绝符号链接逃逸、二进制内容、恶意扫描命中。
- `skill_manage` 支持六种动作；外部技能只读；patch 要求唯一匹配；原子 `0600` 写入；目录逐级防符号链接。
- `skills_list`/`skill_view`/`skill_manage` 返回结构化错误。
- Runner 仅在新 prompt 快照时读取技能索引；resume 复用。
- CLI/gateway 的 `/<skill> [args]` 展开为带 `<skill>` 块的 user 消息，system prompt 字节不变。

---

## 14. 入口适配器

### 14.1 Local API 与 attach

传输：Unix Socket（目录 `0700`、socket `0600`）或回环 TCP（随机 bearer token，token 文件 `0600`、不打印）。

| 方法 | 路径 | 作用 |
|---|---|---|
| `GET` | `/local/health` | 基础健康 |
| `GET` | `/local/events?session=<key>` | SSE 事件流 |
| `POST` | `/local/sessions/{key}/messages` | 提交消息，可 queue |
| `GET` | `/local/sessions/{key}/messages` | 有界历史页 |
| `GET` | `/local/sessions/{key}` | Actor/session 状态 |
| `POST` | `/local/sessions/{key}/stop` | 中断当前 turn |
| `POST` | `/local/sessions/{key}/new` | 重建 conversation |
| `POST` | `/local/approvals/{id}` | 审批决定 |
| `GET` | `/healthz` | 免认证健康报告（DB/迁移/锁/gateway/cron/runtime） |

- SSE 每 15 秒心跳；断线后 attach 指数退避重连。
- `/healthz` 只在总体 `error` 时返回 503；其他状态返回 200。
- attach 支持 `/help`、`/new`、`/stop`、`/status`、`/queue`、`/approve`、`/deny`、`/exit`、`/<skill>`；`/compact`、`/model`、`/resume`、`/skills`、`/memory` 继续使用 standalone chat。

### 14.2 Gateway

```text
平台事件
  → Adapter 规范化 MessageEvent
  → Authorizer
       平台全放行 → DM 配对 → 平台 allowlist → 全局 allowlist
       → 全局全放行 → 默认拒绝（未知群组静默）
  → Router：命令 / 运行中守卫 / Submit / 事件订阅
  → Actor 执行
  → Delivery：分片/代码块保护/降级/重试/媒体
```

- Telegram：long polling、`getMe`、私聊/群组/forum topic、文本/caption/photo/document/audio/video、群组 mention 过滤、附件大小限制、发送错误脱敏。
- Webhook：`POST application/json`，HMAC-SHA256 覆盖 `timestamp\nrequest-uri\nbody`，时间窗 ±5 分钟，64 KiB 上限，严格 JSON，按 route+message_id 10 分钟幂等。
- Webhook 出站签名到 `callback_url`，不跟随重定向；429/408/5xx/网络错误映射为可重试，由 Delivery 有界重试。
- Webhook 的 HMAC 共享密钥本身就是凭证，因此该 adapter 使用 `AllowAllUsers`，绕过用户 allowlist/配对；只应监听回环地址或置于受保护的反向代理之后。
- 入站附件写入 workspace 内 `.shelton/gateway-inbox`（`0700`/`0600`，拒绝符号链接逃逸）。
- 平台 token/共享密钥只从 profile `.env` 读取；缺失时只报环境变量名，不写日志。

### 14.3 Cron

- 支持五段 cron、`every`、`every 1d at HH:MM`、RFC3339 `at`；IANA 时区。
- `cron_jobs`/`cron_runs`；Engine 每秒 tick；同 job 重叠记 `skipped_overlap`；全局并发上限。
- `ClaimCronRun` 以旧 next 值为条件原子抢占；暂停/一次性任务正确处理。
- catch-up grace 内补跑一次，超出记 `missed`。
- 每次 run 创建独立 conversation/session；脚本模式绕过 LLM；prompt 模式按序注入技能正文，固定 workdir。
- cron 工具预设排除 `cronjob`/`memory`/`delegate_task`；无头审批 `deny` 或 `allow_safe`（allow_safe 额外放行 command_allowlist，硬黑名单始终优先）。
- 结果可按 job 投递 gateway；`shelton cron ...` 提供离线管理。

### 14.4 子 Agent

- `delegate_task` 支持单任务 `goal/context` 或 `tasks` 批量，立即返回 handle。
- 固定 worker pool（默认并发 3）、有界队列、单批最多 10 任务；`goal` 4000 / `context` 20000 rune 上限。
- 每个子 Agent 新建独立 `conversation(kind=subagent)` + `session(source=subagent)`；无父历史、不加载 SOUL、注入项目上下文与只读记忆快照。
- 继承父当轮冻结工具名，减去禁用工具；重建独立本地工具，并注册父冻结工具名中的 MCP 工具；迭代预算默认 50。
- 模型优先级：`delegation.model` → 请求模型 → 父 session → 默认。
- 完成后按 `batch_id` 汇总，按 `task_index` 排序，仅在父会话下一轮构建 prompt 前投递一次；通知是 user 消息 + 合成 assistant 确认。
- `/stop`、`/new`、`/resume`、Runtime 关闭会取消对应父会话的子批次。
- 当前固定深度 1（`max_spawn_depth` 预留但未启用多级委派）。

---

## 15. 安全模型

当前实现的七层防御：

| 层 | 实现 |
|---|---|
| 用户授权 | gateway 默认拒绝；DM 配对；平台/全局 allowlist；未知群组静默 |
| 危险操作审批 | `manual`（默认）/`smart`（当前回退 manual）/`off`；超时拒绝；无前端 fail-closed；session grant 隔离 |
| 硬黑名单 | 永远拒绝最危险命令，不受 mode/allowlist/审批结果影响 |
| 执行边界 | 本地进程组、超时、env 白名单、有界输出；可选 Docker 加固容器（只读 root、cap-drop、no-new-privileges、pids limit、默认无网络）或 SSH 远端主机（OpenSSH multiplex、严格主机密钥、远端路径 containment） |
| 内容安全 | 记忆/技能/上下文文件注入扫描；凭据检测；不可见字符检测；MCP/工具结果标记为不可信 |
| 路径边界 | `PathGuard`：Clean + EvalSymlinks + workspace containment + 保护路径 |
| 审计与观测 | 工具/审批/错误结构化审计；密钥脱敏；审计只存摘要 |

补充约束：

- 密钥只从 `.env`/进程环境读取；`.env` `0600`，profile 目录 `0700`。
- 日志、错误、审计、prompt、memory 都不写入真实密钥。
- SQL 全部参数化；所有写走 Store 单写路径。
- 外部内容（工具输出、网页、技能、记忆、MCP）视为数据，不拼成系统指令。
- 子 Agent/cron 继承相同安全策略，不能通过委派绕过审批或路径限制。
- 当前没有 web/browser 工具，因此 SSRF 防护尚未进入实际工具路径；新增网络工具时必须先实现设计中的 SSRF 策略。

**重要限制**：shell 静态模式匹配无法完备；审批不是沙箱。执行不可信代码时应显式启用 `terminal.backend: docker`；容器内仍保留硬黑名单以防误操作，但它不是完备的命令过滤器。SSH 后端隔离的是执行位置，不降低远端账号权限，也不跳过宿主审批。

---

## 16. 可观测性与运维

- **日志**：统一 `slog`；字段化 component/session/turn/tool；handler 做密钥脱敏；文件 `0600`、目录 `0700`。
- **审计**：SQLite `tool_audit`/`approvals` + 每日 `logs/audit-YYYY-MM-DD.jsonl`；事件包括 session/turn/tool/approval/compression/cron/subagent/gateway denied；best-effort，失败只 warn。
- **用量**：每次模型调用写 `usage_events` 并原子更新 session 聚合；`shelton usage` 支持 `--today/--session/--model/--since/--until/--json`，可在 serve 运行时只读聚合。
- **成本**：可选 `model.pricing` 按百万 token 估算；cache read/write 单独扣除；预算预警/硬停止尚未实现。
- **诊断**：`shelton doctor` 检查 profile、配置、`.env` 权限、DB 完整性、schema/迁移、文件锁、磁盘（Unix），可选 `--connectivity`；退出码 0/1/2，支持 `--json`。
- **健康**：`/healthz` 汇总 DB/迁移、profile 锁、gateway、cron、runtime goroutine gauge；无用户数据。
- **恢复**：WAL checkpoint、quick_check、running turn 标记、cron run 恢复、子 Agent unknown 状态。
- **配置**：YAML 严格字段校验；provider 密钥用 `api_key_env`；`${VAR}` 在解析前插值；flags > 进程环境 > `.env` > config > 默认值。

---

## 17. 测试与质量门禁

当前质量门禁：

```bash
make fmt / make vet / make test / make test-race / make build
make check   # fmt-check + vet + test + test-race + build
```

测试策略：

- 表驱动单元测试；`httptest` fake provider；临时 `SHELTON_HOME`；不访问真实模型/Telegram/用户目录。
- 安全语料覆盖审批、黑名单、路径穿越、注入、gateway 授权、密钥脱敏。
- prompt/消息/压缩有 golden 或不变量测试；并发/取消改动必须通过 `-race`。
- 真实二进制级测试：`serve` + Local API + cron + webhook + 优雅退出；kill -9 崩溃恢复。
- `make mvp-demo` 跑通端到端 MVP；`make soak` 为 opt-in soak。
- 五平台交叉编译在 CI 中验证；本地无法跑 GitHub Actions 时至少模拟交叉编译。

已知门禁状态：

- 10 分钟缩放 soak 已通过（1783 turns、0 失败、10 次 cron run，退出后 WAL 0）。
- **72 小时 soak 与真实 Telegram 端到端手工验收仍是发布前门禁**。
- soak 不覆盖 gateway 流量；Windows 跳过 soak/demo。

---

## 18. 当前边界与下一步

### 18.1 已实现

- 单二进制 CLI/REPL、standalone chat、`serve` + `attach`。
- OpenAI-compatible 流式对话、工具循环、上下文压缩、artifacts。
- SQLite 会话/消息/FTS、记忆、技能、审批、审计、用量、doctor、healthz。
- Local API/SSE、Telegram、Webhook、Cron、Subagent、MCP（stdio）。
- 单 profile 锁、崩溃恢复、优雅退出。
- 本地、Docker 加固容器与 SSH 远端执行环境、路径/进程/审批/注入防御。

### 18.2 未实现或明确留待后续

| 项目 | 当前状态 |
|---|---|
| 原生 Anthropic Messages / OpenAI Responses | 注册为 unavailable，未实现 |
| Provider 自动 fallback / credential pool | 未实现 |
| Dashboard、Prometheus `/metrics`、成本预算硬停止 | 未实现 |
| `session list/show/delete` | 未实现；现有 `session search` 离线 CLI 需停 serve |
| ACP 入口 | **完全未实现**：无 `internal/acp`、无 `shelton acp`、无 ACP 类型/协议代码；此前只有方案讨论，未进入 `PLAN.md`，不属于当前架构 |
| Web/browser 工具与 SSRF 防护路径 | 未实现 |
| Windows 命名管道 | 未实现；当前用回环 TCP |
| MCP HTTP / 工具热刷新 | 未实现；仅 stdio tools |
| 子 Agent 多级委派/列表 UI | 未实现；固定深度 1 |
| Bubble Tea TUI | 未实现；当前为 REPL，`internal/tui` 目录尚未创建 |
| 72h soak、真实 Telegram 验收 | 发布前待执行 |

### 18.3 架构演进注意点

1. **下一任务 M3-03**：Anthropic Messages adapter 必须保留 `thinking` 块与签名并可重放，`cache_control` 断点数量有上限，usage 缓存字段进入现有成本模型。不要为接新 provider 改动 `env.Environment` 或破坏 Docker/SSH 后端语义。
2. **每会话隔离**：当前 Runtime 的全局 `toolSet` + 单 workspace 不支持同进程多 cwd/多 MCP 集合。任何此类入口都应复用子 Agent 的 per-session 工具构造模式，而不是共享全局工具集。
3. **ACP**：若未来实现，必须先更新 `design.md` 并明确入口、会话隔离、权限映射、profile 锁与工具边界；当前没有可运行的 ACP 代码，不能把方案讨论当作已交付能力。
4. **网络工具**：新增 web/browser/HTTP 工具前，必须先落地 SSRF 策略（DNS 解析后拒绝 loopback/private/link-local/metadata、重定向逐跳校验、响应大小/超时上限）。

---

## 19. 关键文件索引

| 文件 | 内容 |
|---|---|
| `cmd/shelton/main.go` | CLI 子命令分发 |
| `internal/app/runtime.go` | 常驻 Runtime 装配、session 管理、Local API 实现 |
| `internal/app/serve.go` | `serve` 生命周期、Gateway/Cron 启动、信号退出 |
| `internal/app/chat.go` | standalone chat 装配与 REPL |
| `internal/app/tools.go` | 全局工具/MCP/local env 装配与冻结 |
| `internal/app/subagent.go` | 子 Agent 执行器与工具隔离 |
| `internal/app/gateway.go` | Gateway adapter 装配与授权 |
| `internal/app/cron.go` | Cron Engine 与 executor |
| `internal/agent/runner.go` | turn 循环、工具调度、压缩、usage/audit |
| `internal/session/actor.go` | Actor 状态机、mailbox、中断/压缩 |
| `internal/prompt/prompt.go` | Prompt 块顺序、快照、SOUL/项目上下文 |
| `internal/ctxmgr/` | token 估算、压缩计划、摘要、微压缩 |
| `internal/tool/registry.go` | Registry、toolset/preset、Freeze |
| `internal/approval/broker.go` | 审批、硬黑名单、session grant |
| `internal/store/sqlite/` | 迁移、Store、FTS、恢复、usage/audit |
| `internal/localapi/localapi.go` | HTTP 路由、SSE、认证、错误映射 |
| `internal/gateway/router.go` | 授权后的命令/运行守卫/投递 |
| `internal/cron/engine.go` | 调度 tick、claim、catch-up、并发 |
| `internal/subagent/manager.go` | worker pool、批次、状态 |
| `internal/mcp/manager.go` | MCP server 生命周期与工具注册 |
| `internal/security/path.go` | PathGuard / workspace containment |
| `internal/observability/` | slog、脱敏、审计辅助 |

---

## 20. 术语

| 术语 | 含义 |
|---|---|
| profile | 一套隔离的配置、数据库、记忆、技能和运行目录；同一 profile 同时只有一个运行时 |
| Runtime | 常驻 composition root，拥有 Store、Provider、工具、Actor 集合和审批 |
| session key | 外部路由键（CLI/gateway/cron/subagent），绑定到一个 conversation |
| session segment | 压缩代际；一个 conversation 可有多段，旧段保留 |
| turn | 一次用户输入触发的完整模型/工具循环，终态 completed/canceled/budget_exceeded/failed |
| Actor | 持有会话历史、串行执行 turn 的状态机 |
| toolset / preset | 工具的逻辑分组 / 一组排除规则，用于为不同入口冻结工具集 |
| artifact | 超大工具结果的落盘文件；模型只收到头尾预览 |
| headless approval | cron/subagent 无交互前端时的审批策略（deny / allow_safe） |
