# AI Agent 核心概念、设计范式与产品形态

> 基线：2026-12-01
>
> 本文综合 OpenCode、OpenClaw、Hermes Agent、DeepSeek Harness 与 Shelton 的架构讨论，总结 AI Agent 的通用概念、设计范式与产品形态。
>
> **文档定位**：本文是概念与设计参考，不是 Shelton 的架构事实来源。Shelton 的具体架构决策以 [`design.md`](./design.md) 为准，执行状态以 [`PLAN.md`](./PLAN.md) 为准；本文与二者冲突时，以 `design.md` / `PLAN.md` 为准。文中产品名仅作形态示例，具体能力以各项目官方文档为准。

---

## 目录

- [0. TL;DR](#0-tldr)
- [1. 什么是 AI Agent](#1-什么是-ai-agent)
- [2. 核心概念](#2-核心概念)
- [3. 设计范式](#3-设计范式)
- [4. 产品形态](#4-产品形态)
- [5. 通用参考架构](#5-通用参考架构)
- [6. 评估一个 Agent 架构的清单](#6-评估一个-agent-架构的清单)
- [7. 对 Shelton 的映射与启示](#7-对-shelton-的映射与启示)
- [8. 结论](#8-结论)
- [附录 A：术语表](#附录-a术语表)
- [附录 B：参考系统与协议](#附录-b参考系统与协议)

---

## 0. TL;DR

1. **Agent 不是模型**。Agent = 模型 + harness + runtime + 产品外壳。模型决定能力上限，harness/runtime 决定可靠性，产品形态决定可用性。
2. **Harness 是 Agent 的操作系统**：prompt、context、tools、skills、loop、compaction、subagents 都在这一层。
3. **Runtime 是 Agent 的进程与状态管理层**：session、并发、队列、恢复、调度、投递、审计都在这一层。
4. **Session 是 Agent 的核心状态对象**。四类典型 session 本体论：
   - OpenCode：编码工作区的消息/快照容器；
   - OpenClaw：由外部对话身份路由的、Gateway 拥有的队列化执行单元；
   - Hermes：Gateway 唯一写入的 canonical 账本，带 lineage 与投递义务；
   - DeepSeek Harness：可重放的事件日志，是所有模型可见上下文的来源。
5. **设计范式没有绝对优劣**，只有优化函数不同：
   - 固定核心 vs 微内核；
   - 关系型存储 vs 事件溯源；
   - 内置记忆 vs 外置记忆；
   - 工作流/Copilot vs 目标型/后台自治；
   - 单二进制 vs 多服务/多入口。
6. **产品形态由三个变量决定**：执行面（API/代码/GUI/语音/物理世界）、信任边界（谁批准、能碰什么）、时间形态（一次请求/会话/长期后台/定时）。
7. **生产级 Agent 的关键不是“更自主”**，而是：持久 session、单写者、审批、沙箱、可观测、可恢复、可评估。

---

## 1. 什么是 AI Agent

### 1.1 最小定义

AI Agent 是一个**使用模型做决策、通过工具作用于环境、并围绕目标持续循环**的系统。

最小循环：

```text
observe → decide → act → observe → ...
```

一个可工作的 Agent 至少需要：

| 组件 | 作用 |
|---|---|
| 模型 | 推理、规划、生成、工具选择 |
| 指令 / prompt | 角色、约束、输出格式、行为准则 |
| 工具 | 读取信息、执行动作、改变环境 |
| 状态 | 记住对话、任务、工具结果、世界状态 |
| 循环 | 决定何时继续、何时停止、何时请求人工 |
| 环境 | 文件系统、终端、浏览器、API、消息平台、机器人 |

### 1.2 四个层次

把 Agent 拆成四层，可以避免把“模型能力”和“工程质量”混为一谈。

| 层次 | 职责 | 典型问题 |
|---|---|---|
| **Model** | 推理与生成 | 模型选型、上下文窗口、成本、延迟 |
| **Harness** | prompt、context、tools、skills、loop、compaction | 工具调用是否正确、上下文是否足够、循环是否收敛 |
| **Runtime** | session、并发、队列、恢复、调度、投递 | 崩溃后是否可恢复、是否重复执行、是否串行 |
| **Product** | UI、入口、权限、分发、计费 | 用户是否能用、是否可信、是否可运维 |

一句话：

> **模型决定 Agent 能做什么，harness 决定它做得对不对，runtime 决定它能不能长期可靠地做，产品决定有没有人用。**

### 1.3 Agent 与 Chatbot、Workflow、Copilot 的区别

| 形态 | 谁做决定 | 是否有状态 | 是否用工具 | 典型场景 |
|---|---|---|---|---|
| Chatbot | 模型单轮回答 | 弱 | 少 | FAQ、闲聊 |
| Workflow | 人预先定义流程 | 有 | 有 | 企业审批、数据管道 |
| Copilot | 人主导，模型辅助 | 有 | 有 | IDE 补全、文档编辑 |
| Agent | 模型在约束内自主决策 | 强 | 强 | 编码、研究、运维 |
| Autonomous Agent | 模型长期自驱 | 很强 | 很强 | 后台任务、监控、探索 |

> “Agent”不是“更长的 chatbot”，而是**有状态、有工具、有循环、有停止条件**的系统。

---

## 2. 核心概念

### 2.1 Session：Agent 的状态容器

Session 是 Agent 在一次连续任务/对话中的**持久状态边界**。它通常包含：

- 身份：session id、来源、所属用户/租户/工作区；
- 历史：user/assistant/tool 消息、事件；
- 上下文：prompt 快照、记忆、技能索引、工具集；
- 运行状态：当前 turn、排队输入、审批、错误；
- 派生状态：摘要、标题、usage、审计；
- 关系：parent/child、fork、压缩段、团队归属。

#### 四种 session 本体论

| 系统 | Session 本体 | 强项 | 风险 |
|---|---|---|---|
| **OpenCode** | 编码工作区的消息/快照容器 | 代码状态可 fork/revert；多客户端共享 server | 与消息平台身份脱节；ACP 私有 server 与主 daemon 隔离 |
| **OpenClaw** | 外部对话路由 + 队列化执行单元 | 多通道路由、队列模式、agent roster | 路由/绑定复杂；通道与设备面大 |
| **Hermes** | Gateway 唯一写入的 canonical 账本 | 恢复、审计、投递义务、FTS 检索 | Gateway 单体；扩展围绕固定核心 |
| **DeepSeek Harness** | 可重放的事件日志 | 精确 replay/fork/迁移；模型可见即可重建 | 查询/运维 tradeoff；无内置记忆；生态较新 |

#### Session 的三个硬不变量

1. **单 session 串行**：同一 session 同时只有一个运行中的 turn。
2. **模型可见可重建**：模型看到的内容应能从持久状态重建。
3. **流式输出不是权威**：live stream 只是视图，落盘的消息/事件才是 canonical。

### 2.2 Turn / Step / Attempt

- **Turn**：用户可见的一次任务单元，从用户输入到 Agent 停止。
- **Step**：一次模型请求，加上它产生的工具调用与结果。
- **Attempt**：一次模型调用尝试；失败/重试可以发生在 step 内部。

```text
turn
 ├─ step 1: model call → tool calls → tool results
 ├─ step 2: model call → tool calls → tool results
 └─ step 3: final answer / stop
```

为什么区分？

- 重试要区分“模型调用失败”和“整个 turn 失败”；
- 压缩要按 turn/step 边界做，不能拆散 tool call/result；
- 审计要能定位到具体 step/tool call；
- 取消要能把“已发生的副作用”记录下来。

### 2.3 Tool / Toolset / MCP

**Tool** 是 Agent 作用于环境的受控接口。一个生产级工具至少应定义：

- 名称与描述；
- JSON Schema 参数；
- 副作用等级；
- 超时与取消；
- 输出上限与 artifact 策略；
- 审批要求；
- 错误结构；
- 审计字段。

**Toolset** 是按 Agent/平台/场景裁剪后的工具集合。例如编码 Agent 需要文件/终端/Git，个人助理需要消息/日程/记忆，cron 需要排除交互型工具。

**MCP** 是把外部能力以标准协议暴露给 Agent 的方式。它把“工具”从 Agent 内部实现变成可插拔的外部服务，但也引入新的信任边界：

- MCP server 的返回是不可信数据；
- schema 必须校验；
- 输出必须截断/脱敏；
- 工具描述可能被注入；
- 远程 MCP 需要认证与网络策略。

### 2.4 Skill：可复用的工作方法

Skill 不是工具，而是**教 Agent 如何完成某类任务的说明与资源**。典型形态是 `SKILL.md` + 可选脚本/模板/参考资料。

核心设计是**渐进披露**：

1. 启动时只加载技能目录（名称、描述、触发条件）；
2. 模型判断需要时，再加载完整正文；
3. 需要时再读取技能目录下的资源文件。

好处：

- 不把所有知识塞进 system prompt；
- 技能可独立版本化、审查、复用；
- 可按平台/工具/角色过滤。

风险：

- 技能发现与优先级复杂；
- 技能正文可能包含恶意指令；
- 技能质量参差，需要测试与审查。

### 2.5 Memory：跨 session 的状态

Memory 不是“聊天记录”的同义词。至少区分：

| 类型 | 作用 | 典型载体 |
|---|---|---|
| Session history | 当前任务上下文 | messages / events |
| Project context | 仓库/项目规则 | `AGENTS.md`、`CLAUDE.md`、`.cursor/rules` |
| Long-term memory | 跨会话的用户/世界知识 | `MEMORY.md`、`USER.md`、memory service |
| Retrieval memory | 按需检索的历史 | FTS、向量库、session search |

关键问题：

- 谁可以写记忆？
- 记忆何时注入 prompt？
- 如何防止注入/凭据泄漏？
- 记忆冲突时谁优先？
- 用户如何查看/删除记忆？

> 内置记忆让产品开箱即用；外置记忆让 harness 保持中立。两者是产品哲学差异，不只是技术差异。

### 2.6 Subagent / Multi-Agent

Subagent 是**有独立 session/上下文的子 Agent**，不是一次普通工具调用。

典型能力：

- 独立上下文、工具集、工作目录；
- 父 Agent 委派目标，子 Agent 返回结果；
- 并发、取消、超时、深度限制；
- 子 session  lineage；
- 结果以消息/摘要回传父 session；
- 可选的继续对话、 steer、tail。

多 Agent 组织形态：

| 形态 | 结构 | 适用 |
|---|---|---|
| Supervisor | 主 Agent 分派 | 任务可清晰分解 |
| Hierarchical | 多层 supervisor | 大型任务 |
| Peer handoff | Agent 间转交 | 专家路由 |
| Graph / DAG | 预定义节点与边 | 可预测流程 |
| Debate / critic | 多 Agent 互评 | 质量提升 |
| Team / task board | 共享任务 DAG | 并行协作 |
| Swarm | 大量 Agent 并行探索 | 搜索/研究 |

> 多 Agent 的主要成本不是 token，而是**协调、错误传播和不可预测性**。

### 2.7 Approval / Sandbox / Policy

Agent 的安全边界通常由三层组成：

1. **策略层**：哪些工具/命令需要审批；硬黑名单；allowlist；session grant。
2. **隔离层**：进程/容器/VM/OS sandbox；文件系统、网络、设备权限。
3. **审计层**：谁在什么时候批准了什么；工具参数与结果的脱敏记录。

两个核心问题：

- **Approval** 回答：“这个动作能不能执行？”
- **Sandbox** 回答：“这个进程能碰到什么？”

生产级原则：

- 默认拒绝，失败关闭（fail-closed）；
- 审批超时默认拒绝；
- 一次性授权优先于永久授权；
- 硬黑名单不可绕过；
- 工具输出视为不可信数据；
- 高风险动作需要人工确认或沙箱隔离。

### 2.8 Gateway / Carrier / Adapter

- **Carrier**：用户接触 Agent 的入口，例如 CLI、TUI、Web、IDE、IM、语音、ACP、SDK。
- **Adapter**：把 carrier 的协议转换成统一消息/事件。
- **Gateway**：多 carrier 的控制面，负责认证、路由、session 绑定、投递、限流。

关键设计问题：

- carrier 是否共享同一个 session authority？
- session 身份如何映射（chat id、workspace、editor session）？
- 断线重连后如何恢复？
- 投递失败如何重试/去重？
- 多入口是否看到同一段历史？

### 2.9 Provider / Model Router

Provider 层把模型调用从 Agent loop 中隔离出来，通常负责：

- 模型选择与路由；
- 流式输出；
- 重试/退避/错误分类；
- token 计量与成本；
- 多模态输入；
- provider 特有的 tool calling 差异。

关键原则：

- Agent loop 不依赖某个 provider 的私有格式；
- 不透明字段放在扩展区，不污染核心消息模型；
- 失败要可分类，不能都当成“模型错误”；
- 成本/用量要可归因到 session/turn。

### 2.10 Durable Execution：Admission、Claim、Receipt、Epoch

长任务 Agent 必须回答：

1. 输入是否已经持久化？
2. 哪个 worker 有权执行？
3. 执行是否已经发生？
4. 崩溃后是重试、恢复，还是标记 unknown？
5. 副作用是否只发生一次？

常见模式：

| 模式 | 作用 |
|---|---|
| Admission / Inbox | 输入先入账，再执行 |
| Claim | 执行前抢占所有权 |
| Receipt | 记录执行/投递结果 |
| Epoch / Generation | 防止旧 worker 继续写 |
| Checkpoint | 在关键边界持久化 |
| Unknown / Uncertain | 显式表达“不知道是否发生” |

目标可以概括为：

> **at-least-once ingress，at-most-once execution。**

### 2.11 Observability / Evaluation

生产级 Agent 需要：

- **Trace**：turn/step/tool call 的完整链路；
- **Audit**：谁批准了什么、执行了什么；
- **Usage/Cost**：token、模型、session、tenant；
- **Replay**：从持久日志重建一次运行；
- **Eval**：任务成功率、工具正确率、安全语料、回归测试；
- **Health**：进程、DB、队列、gateway、cron 状态。

没有 replay 和 eval，Agent 的“自主性”很难被信任。

---

## 3. 设计范式

下面每一种范式都对应一个反复出现的问题。没有一种范式适合所有产品；关键是明确优化函数。

### 3.1 Session-centric State Machine

**问题**：把对话历史放在内存里，崩溃即丢失；重试可能重复副作用；压缩会破坏 tool call/result 配对。

**模式**：

- 持久 session；
- turn/step 状态机；
- live event 与 durable event 分离；
- 在关键边界 checkpoint；
- 模型上下文从持久状态投影；
- 压缩/摘要作为派生状态，不破坏原始历史。

**代价**：存储、迁移、投影、恢复逻辑复杂。

**代表**：Hermes 的 canonical session、DSH 的 `SessionEvent` 日志、OpenClaw 的 session controller、OpenCode 的 `SessionInbox`。

### 3.2 Control Plane / Execution Plane 分离

**问题**：多个入口各自实现一套 Agent 循环，状态不一致，权限重复。

**模式**：

- 一个控制面拥有 session/授权/路由；
- carrier 只负责协议适配；
- 执行面负责 turn 执行；
- 客户端不直接写 canonical session。

**代价**：控制面复杂；单点风险；跨入口延迟。

**代表**：Hermes/OpenClaw 的 Gateway、OpenCode 的共享 server、DSH 的 Host/plugin tree。

### 3.3 Durable Admission + Single-Writer Serialization

**问题**：用户连续发消息、多个客户端同时操作、进程崩溃，导致重复执行或历史错乱。

**模式**：

- 输入先入队/入账；
- 每 session 单写者；
- 执行前 claim；
- 用 epoch/generation fencing 旧 worker；
- 用 receipt 记录结果；
- 无法确定时标记 unknown/uncertain。

**代价**：状态机复杂；需要处理“不确定”而不是假装成功。

**代表**：Hermes 的 `session_admissions` + `runtime_epoch` + receipts；OpenClaw 的 session controller + writer admission；DSH 的 inbox/claim + checkpoint；OpenCode 的 inbox + write-ahead claim。

### 3.4 Tool Pipeline + Approval + Sandbox

**问题**：工具有副作用；模型可能被注入；命令可能破坏环境；输出可能泄漏数据。

**模式**：

- 工具 schema 严格校验；
- 工具执行前后有 hook/审批；
- 高风险动作进入 approval；
- 执行在 sandbox/container/VM 中；
- 输出有大小上限，超限落 artifact；
- 参数/结果审计脱敏。

**代价**：延迟、用户体验摩擦、实现复杂度。

**代表**：Hermes 的命令分类/硬黑名单/终端后端；OpenClaw 的审批/网关授权；OpenCode 的 permissions/shell scanner；DSH 的 OS sandbox + allowed-once approval。

### 3.5 Prompt Assembly + Context Engineering

**问题**：上下文窗口有限；prompt 频繁变化破坏缓存；记忆/技能/工具描述膨胀；压缩丢失关键信息。

**模式**：

- 稳定前缀 + 动态后缀；
- 系统 prompt / 运行时上下文 / 工具 schema 分层；
- 记忆与技能索引在会话内冻结；
- 压缩按 turn/step 边界；
- 大型工具结果落 artifact，只给预览；
- 显式缓存边界。

**代价**：prompt 逻辑复杂；冻结快照可能过期；压缩有信息损失。

**代表**：Hermes 的 stable/context/volatile；DSH 的 `system/message` + runtime context；Shelton 的 8 层 prompt 与冻结快照。

### 3.6 Skills：渐进披露

**问题**：把所有流程写进 system prompt 会膨胀；工具描述无法教会复杂方法。

**模式**：

- `SKILL.md` 目录；
- 启动只加载索引；
- 按需加载正文/资源；
- 按平台/工具/角色过滤；
- 技能可管理、可审查、可版本化。

**代价**：发现、优先级、安全扫描、质量维护。

**代表**：OpenCode、OpenClaw、Hermes、DSH 都采用 `SKILL.md` 风格。

### 3.7 Subagent / Multi-Agent 组织

**问题**：单上下文无法同时处理多个子任务；需要隔离、并行、专业化。

**模式**：

- 子 Agent 拥有独立 session/上下文；
- 父 Agent 委派目标，子 Agent 返回摘要；
- 并发池、深度限制、取消；
- 共享任务板/团队；
- 结果以消息回传，而不是直接改父历史。

**代价**：协调成本、错误传播、成本放大、结果整合困难。

**代表**：OpenClaw `sessions_spawn`；Hermes `delegate_task`；DSH subagent provider/Agent Teams；OpenCode agents/subagents。

### 3.8 持久化范式：关系型 vs 事件溯源 vs 工作区快照

| 范式 | 强项 | 弱项 | 代表 |
|---|---|---|---|
| **关系型（SQLite）** | 查询、FTS、统计、事务、运维成熟 | 精确 replay 需额外快照/修复 | Hermes、OpenClaw、OpenCode |
| **事件溯源（JSONL/事件日志）** | 精确 replay、fork、generation 迁移 | 跨会话查询/运维复杂 | DeepSeek Harness |
| **工作区快照（Git/对象库）** | 代码状态可回滚、worktree | 只适合代码/文件型任务 | OpenCode |
| **混合** | 关系型做查询，事件日志做审计/replay | 两套状态需一致性 | 多数生产系统 |

关键判断：

- 你要“查历史”还是“精确重建”？
- 你要“跨会话检索”还是“单会话 replay”？
- 你要“代码快照”还是“对话快照”？

### 3.9 组合范式：固定核心 vs 微内核

| 范式 | 强项 | 弱项 | 代表 |
|---|---|---|---|
| **固定核心 + 插件** | 不变量集中、安全边界清晰、产品稳定 | 组合自由度有限 | Hermes、OpenClaw、OpenCode |
| **微内核 + 一切插件** | 可组合、可替换、可嵌入 | 不变量分散、理解/运维复杂 | DeepSeek Harness |

判断标准：

- 你的产品需要“稳定行为”还是“无限可组合”？
- 你的团队能维护多少插件契约？
- 你的安全边界是否需要集中执行？

> 对多数产品，固定核心 + 明确插件边界比“一切皆插件”更容易长期维护。

### 3.10 自主性与 Human-in-the-loop

| 层级 | 行为 | 架构要求 | 典型 |
|---|---|---|---|
| L0 建议 | 只给建议 | 低延迟、上下文 | 补全、推荐 |
| L1 Copilot | 人主导，Agent 执行单步 | diff/审批/撤销 | IDE Copilot |
| L2 工作流 | 人设计流程，Agent 填节点 | DAG、重试、审计 | 企业自动化 |
| L3 目标型 | 给目标，Agent plan-act-observe | 工具、记忆、预算 | 编码/研究 Agent |
| L4 后台型 | 长期运行、定时/事件触发 | durable execution、沙箱、通知 | 监控、异步编码 |
| L5 多 Agent 自组织 | 多 Agent 协作/竞争 | 协调协议、共享任务板 | 研究型 swarm、Agent Teams |

> 自主性越高，越需要 durable execution、sandbox、approval、observability。不是越自主越高级。

### 3.11 多入口 / Carrier 范式

| 模式 | 说明 | 代表 |
|---|---|---|
| Gateway 中心 | 所有入口附着同一控制面 | Hermes、OpenClaw |
| 共享 server | 编码工作区 server + 多客户端 | OpenCode |
| Profile 组合 | 每个 profile 组合出不同产品 | DeepSeek Harness |
| 嵌入式 SDK | Agent 作为库嵌入宿主应用 | OpenAI Agents SDK、LangGraph |

关键判断：

- 入口是否需要共享同一 session？
- 断线/重启后是否需要恢复？
- 不同入口是否有不同权限/工具集？
- ACP/IM 是同一 authority 的 adapter，还是独立运行时？

### 3.12 安全与治理默认值

生产级 Agent 的安全默认值：

1. 默认拒绝未知用户/未知来源；
2. 默认要求审批高风险工具；
3. 默认沙箱隔离执行；
4. 默认限制路径/网络/进程；
5. 默认脱敏日志与审计；
6. 默认设置输出/并发/预算上限；
7. 默认记录 approval/tool audit；
8. 默认 fail-closed，而不是 fail-open。

> 安全不是“加一个 approval 按钮”，而是 session、tool、sandbox、audit 的整体设计。

---

## 4. 产品形态

Agent 的产品形态，主要不是按模型分，而是按**执行面**和**使用者**分。

### 4.1 产品形态总表

| 形态 | 核心架构 | 优势 | 局限 | 例子 |
|---|---|---|---|---|
| **聊天助手** | hosted conversation + tools + memory | 低门槛、通用 | 集成浅、权限弱 | ChatGPT / Claude / Gemini |
| **IDE 内嵌 Copilot** | editor state + LSP/diff + inline approval | 开发者内循环极短 | 绑定 IDE | Copilot / Cursor / Windsurf |
| **异步编码 Agent** | cloud sandbox + repo + tests + PR | 可并行、后台工作 | 审查延迟、沙箱安全 | Devin / Codex cloud / Jules |
| **编码 Harness** | 共享 server / TUI/IDE/Web/ACP | 编码工作流完整、多客户端 | 非个人助理、无 cron/记忆 | OpenCode |
| **Browser / computer-use Agent** | screenshot/DOM + mouse/keyboard in VM | 无需 API 操作软件 | 脆弱、凭证风险 | Browser Use / Operator 类 |
| **工作流 / DAG Agent** | deterministic graph + LLM nodes + retries | 可靠、可审计 | 不够开放 | Temporal / LangGraph / n8n |
| **RPA / 遗留系统 Agent** | UI automation + rules + vision | 能接无 API 老系统 | 脆弱、维护贵 | UiPath / Power Automate |
| **企业垂直 Copilot** | multi-tenant + RBAC + CRM + handoff |  domain fit、合规 | 集成重 | Agentforce / Microsoft Copilot |
| **语音 / 电话 Agent** | WebRTC/SIP + STT/LLM/TTS + VAD/barge-in | 自然、实时 | 延迟、录音同意 | OpenAI Realtime / Retell / Vapi |
| **研究 / 知识 Agent** | planner + search/browser + reader + citation | 深度、可引用 | 成本、延迟 | Deep Research / agentic RAG |
| **数据 / BI / 办公 Agent** | SQL/notebook + semantic layer + charts/docs | 业务杠杆大 | 正确性、权限 | text-to-SQL / Office agents |
| **个人 Gateway / OS Agent** | 多通道 gateway 或 OS 级 agent | ambient、个人化 | 安全、运维 | OpenClaw / Hermes / Apple Intelligence |
| **具身 / 机器人 Agent** | VLA + ROS/control loop + safety envelope | 作用于物理世界 | 实时、安全 | VLA + ROS 2 类系统 |
| **仿真 / 游戏 Agent** | 多 agent + tick loop + memory/reflection | 涌现行为 | 非任务自动化 | Generative Agents / game NPC |
| **Agent SDK / Runtime** | 库/托管运行时 + tools/session | 可嵌入、可定制 | 无现成产品体验 | OpenAI Agents SDK / LangGraph |
| **事件驱动 / Serverless Agent** | webhook/queue + durable state + sandbox | 弹性、异步 | 冷启动、状态管理 | Cloudflare Agents 类 |
| **多 Agent 平台** | supervisor/graph/team/swarm | 复杂任务分解 | 协调成本 | Agent Teams / CrewAI / AutoGen |

### 4.2 四类代表系统的定位

| 系统 | 产品形态 | Session 本体 | 控制面 | 最适合 |
|---|---|---|---|---|
| **OpenCode** | 编码 Agent 产品 | 工作区消息 + 快照 | 共享 server | 编码 Agent、IDE/TUI 工作流 |
| **OpenClaw** | 个人助理 Gateway | 外部对话路由 + 队列单元 | Gateway | 多消息平台 + 设备节点 |
| **Hermes** | 自托管个人 Agent OS | canonical 账本 + lineage | Gateway | 多平台自动化、记忆型助理 |
| **DeepSeek Harness** | 可组合 Agent Harness | 事件日志 | Host/plugin tree | 自定义 Agent 产品、SDK 嵌入 |
| **Shelton** | 单二进制个人 Agent | SQLite session + prompt 快照 | 单运行时 / Gateway | 本地优先、自托管、单二进制 |

### 4.3 如何选择产品形态

1. **执行面是什么？**
   - API/代码 → 编码 Agent / harness；
   - 消息/设备 → personal gateway；
   - GUI/浏览器 → computer-use/RPA；
   - 语音 → realtime voice agent；
   - 物理世界 → embodied agent。
2. **谁做决定？**
   - 人主导 → Copilot；
   - 流程主导 → workflow；
   - 目标主导 → goal-directed agent；
   - 长期自驱 → background agent。
3. **信任边界在哪？**
   - 单用户本地 → 轻审批 + 沙箱；
   - 企业多租户 → RBAC + 审计 + 隔离；
   - 开放消息平台 → 默认拒绝 + 配对 + 限流。
4. **时间形态是什么？**
   - 一次请求 → stateless；
   - 一次会话 → session actor；
   - 长期任务 → durable workflow/daemon；
   - 定时/事件 → scheduler/queue。

---

## 5. 通用参考架构

```text
┌─────────────────────────────────────────────────────────────┐
│ Carriers: CLI/TUI/Web/IDE/IM/Voice/ACP/SDK                   │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ Control Plane                                                │
│ auth · routing · session binding · admission · delivery      │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ Session Runtime                                              │
│ actor · queue · workflow · event log · checkpoint · lineage  │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ Agent Loop                                                   │
│ prompt assembly → model call → tool calls → observe → stop   │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ Capabilities                                                 │
│ tools · MCP · skills · memory · subagents · scheduler        │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ Environment                                                  │
│ local · docker · ssh · browser · OS sandbox · device         │
└──────────────────────────────┬──────────────────────────────┘
                               │
┌──────────────────────────────▼──────────────────────────────┐
│ State                                                        │
│ SQLite · event log · artifacts · workspace · audit · usage   │
└─────────────────────────────────────────────────────────────┘
```

### 5.1 最小可用 Agent

- 模型调用；
- 工具注册与 schema；
- 一个 session 的历史；
- 一个循环与停止条件；
- 基本错误处理。

### 5.2 生产级 Agent

在最小可用之上增加：

- 持久 session + 恢复；
- 单写者 + 队列 + 取消；
- 审批 + 沙箱 + 路径/网络限制；
- prompt 分层 + 压缩 + 缓存边界；
- 技能 + 记忆；
- 子 Agent + 调度；
- 审计 + usage + trace + eval；
- 多入口适配 + 身份映射；
- 限流 + 预算 + 资源上限。

### 5.3 每个组件的“必须定义”

| 组件 | 必须定义 |
|---|---|
| Carrier | 身份、断线重连、消息去重、权限 |
| Control plane | 认证、路由、session 绑定、投递 |
| Session store | 权威状态、恢复、lineage、保留策略 |
| Agent loop | 停止条件、重试、取消、预算 |
| Prompt builder | 稳定层、动态层、缓存边界、冻结策略 |
| Tool registry | schema、副作用、审批、超时、输出上限 |
| MCP client | 信任边界、认证、schema、超时、重连 |
| Skill loader | 发现、优先级、审查、按需加载 |
| Memory | 写入策略、注入扫描、用户可见/可删 |
| Approval | 默认拒绝、一次性授权、审计 |
| Sandbox | 文件/网络/进程/设备边界 |
| Subagent | 隔离、并发、深度、结果回传 |
| Scheduler | 幂等、catch-up、投递、暂停 |
| Observability | trace、audit、usage、eval、health |

---

## 6. 评估一个 Agent 架构的清单

### 状态与恢复

1. Session 的权威状态在哪里？谁是唯一写者？
2. 模型看到的历史能否从持久状态重建？
3. 崩溃后如何判断“执行过/没执行过/不确定”？
4. 是否支持 resume/fork/revert？
5. 压缩是否保留原始历史与 tool 配对？

### 并发与队列

6. 同一 session 是否严格串行？
7. 新消息是中断、排队、合并还是拒绝？
8. 是否有全局并发上限与 lane 隔离？
9. 取消是否能终止工具/子进程？
10. 旧 worker 是否可能继续写？

### 工具与能力

11. 工具 schema 是否严格校验？
12. 高风险工具是否审批？默认是拒绝还是放行？
13. 输出是否有上限、artifact、脱敏？
14. MCP/技能/网页内容是否被视为不可信？
15. 工具集是否按 Agent/平台/场景裁剪？

### 上下文与记忆

16. 系统 prompt 是否稳定？缓存边界在哪里？
17. 记忆/技能何时冻结？何时刷新？
18. 压缩策略是什么？会丢什么？
19. 记忆是否可查看、可删除、可审计？
20. 是否有跨会话检索？检索是否安全？

### 安全与治理

21. 是否默认拒绝未知用户/未知来源？
22. 是否有硬黑名单/路径限制/SSRF 防护？
23. 沙箱边界是什么？文件/网络/进程/设备？
24. 审批是否 fail-closed？超时是否拒绝？
25. 审计是否记录谁批准了什么？

### 运维与评估

26. 是否有 trace/replay？
27. 是否有 usage/cost 归因？
28. 是否有 eval/回归/安全语料？
29. 是否有 health/doctor？
30. 是否有预算/限流/资源上限？

---

## 7. 对 Shelton 的映射与启示

Shelton 当前是**固定核心的模块化单体**：单二进制、profile 锁、SessionActor、SQLite、prompt 快照、审批 Broker、工具集冻结、gateway/cron/local API。它的产品形态最接近 Hermes/OpenClaw，而不是 OpenCode/DSH。

### 7.1 应保持的

| 维度 | Shelton 当前 | 判断 |
|---|---|---|
| 产品形态 | 本地优先、单二进制、自托管 | 保持；这是差异化 |
| Session | SessionActor + SQLite + 单写者 | 保持；简单可靠 |
| Prompt | 8 层固定顺序 + 冻结快照 | 保持；缓存与稳定性优先 |
| 安全 | 硬黑名单 + 审批 + PathGuard | 保持；不可为了灵活削弱 |
| 组合 | 模块化单体 + 显式装配 | 保持；v1 不需要微内核 |
| 记忆 | 内置 `MEMORY.md`/`USER.md` | 保持；personal agent 的产品能力 |

### 7.2 可借鉴的

| 来源 | 借鉴点 | 适用性 |
|---|---|---|
| **Hermes** | admissions/receipts/delivery obligations/lineage | 高：增强 session 账本与恢复语义 |
| **OpenClaw** | steer/followup/collect/interrupt + lane | 高：完善运行中消息队列 |
| **DeepSeek Harness** | “model-visible means logged” + checkpoint | 中高：可作为 session 契约加强 |
| **OpenCode** | workspace snapshot/worktree | 中：仅在扩展编码场景时考虑 |

### 7.3 不应照搬的

- **DSH 的“一切皆插件”微内核**：v1 的固定核心更适合安全与可维护性。
- **OpenCode 的多客户端编码 server**：Shelton 不是编码专用产品。
- **OpenClaw 的设备节点面**：范围外，且安全/运维成本高。
- **Hermes 的 20+ 平台一次性铺开**：按 `PLAN.md` 逐步增加，不提前扩范围。

### 7.4 一句话

> **Shelton 应保持 Hermes/OpenClaw 的产品形态与安全边界，在 session 语义上吸收 Hermes 的账本、OpenClaw 的队列、DSH 的事件纪律，而不是复制它们的架构。**

---

## 8. 结论

1. **Agent 的核心不是“模型 + prompt”**，而是“模型 + harness + runtime + 产品外壳”的系统工程。
2. **Session 是 Agent 的核心状态对象**。不同产品对 session 的本体论不同：工作区、路由单元、canonical 账本、事件日志。
3. **设计范式是取舍**：固定核心 vs 微内核、关系型 vs 事件溯源、内置记忆 vs 外置、Copilot vs 自治。
4. **产品形态由执行面、信任边界、时间形态决定**，不是由模型决定。
5. **生产级 Agent 的关键是可靠性**：持久 session、单写者、审批、沙箱、可观测、可恢复、可评估。
6. **没有“最好的 Agent 架构”**，只有“最适合某类执行面与信任边界的架构”。

> 设计 Agent 时，先问：它在哪运行、替谁做事、能碰什么、活多久、出错谁负责。答案会决定 session、工具、审批、部署和产品形态。

---

## 附录 A：术语表

| 术语 | 含义 |
|---|---|
| **Agent** | 使用模型决策、通过工具作用于环境、围绕目标循环的系统 |
| **Harness** | prompt、context、tools、skills、loop、compaction 的集合 |
| **Runtime** | session、并发、队列、恢复、调度、投递的执行环境 |
| **Carrier** | 用户接触 Agent 的入口（CLI/Web/IM/IDE/ACP/SDK） |
| **Gateway** | 多 carrier 的控制面，负责认证、路由、session 绑定、投递 |
| **Session** | Agent 的持久状态边界 |
| **Turn** | 用户可见的一次任务单元 |
| **Step** | 一次模型请求及其工具调用/结果 |
| **Attempt** | 一次模型调用尝试 |
| **Tool** | Agent 作用于环境的受控接口 |
| **Toolset** | 按场景裁剪的工具集合 |
| **MCP** | Model Context Protocol，外部工具/上下文协议 |
| **Skill** | 可复用的工作方法说明（通常 `SKILL.md`） |
| **Memory** | 跨 session 的长期状态 |
| **Subagent** | 有独立 session/上下文的子 Agent |
| **Approval** | 高风险动作的人工/策略授权 |
| **Sandbox** | 限制进程能访问的文件/网络/设备/系统资源 |
| **Admission** | 输入先入账再执行的机制 |
| **Claim** | 执行前抢占所有权 |
| **Receipt** | 执行/投递结果记录 |
| **Epoch / Generation** | 防止旧 worker 继续写的代际标记 |
| **Checkpoint** | 在关键边界持久化状态 |
| **Compaction** | 压缩上下文，保留近期/关键信息 |
| **Artifact** | 大型工具输出的外部存储 |
| **ACP** | Agent Client Protocol，编辑器/客户端接入 Agent 的协议 |
| **A2A** | Agent-to-Agent 协议，跨 Agent 协作 |

---

## 附录 B：参考系统与协议

### 参考系统

- **OpenCode**：编码 Agent 产品，共享 server + 多客户端。  
  <https://github.com/anomalyco/opencode>
- **OpenClaw**：Gateway-centric 个人助理，20+ 通道 + 设备节点。  
  <https://github.com/openclaw/openclaw>
- **Hermes Agent**：Gateway 唯一写者的自托管个人 Agent OS。  
  <https://github.com/NousResearch/hermes-agent>
- **DeepSeek Harness**：Cordis 微内核 + 事件溯源 session 的可组合 harness。  
  <https://github.com/deepseek-ai/deepseek-harness>
- **Shelton**：本地优先、单二进制的 personal agent。  
  [`design.md`](./design.md) / [`ARCH.md`](./ARCH.md)

### 协议与基础设施

- MCP: <https://modelcontextprotocol.io/>
- A2A: <https://a2a-protocol.org/>
- ACP: <https://agentclientprotocol.com/>
- Temporal: <https://temporal.io/>
- LangGraph: <https://langchain-ai.github.io/langgraph/>
- AutoGen: <https://microsoft.github.io/autogen/>
- OpenAI Agents SDK: <https://openai.github.io/openai-agents-python/>
- ROS 2: <https://ros.org/>

---

> 本文会随着对 Agent 架构的理解更新；任何影响 Shelton 架构的结论，仍应先写入 `design.md` 并经确认。
