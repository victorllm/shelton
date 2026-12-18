# Shelton 当前架构总结

> 基线：v1.56.0（2026-12-18，schema v16）；G1–G10 垂直迁移已完成，CP-G1…CP-G10 通过。本文是**当前实现速览**，不是路线图；
> 架构契约与公共字段可见性以 [docs/architecture-contracts.md](./docs/architecture-contracts.md)
> 为准，历史设计参考 [design.md](./design.md)，任务状态以 [PLAN.md](./PLAN.md) 为准。

## 1. 一句话架构

Shelton 是一个本地优先、自托管、单二进制的 personal agent。它采用 Go 编写的
**模块化单体**：CLI/REPL、常驻 serve、gateway、cron、subagent、本地 HTTP API
共享同一套 Runtime、AgentRunner、工具、Provider、SQLite 和安全策略；一个
profile 同一时间只有一个运行时进程、一个 SQLite 写者。

```text
一个二进制 shelton
├─ CLI / REPL / attach
├─ 常驻 serve：Local API + Gateway + Cron
├─ 离线命令：cron / pairing / session / usage / doctor / backup / restore
└─ 全部复用：Agent 核心 + 工具 + Provider + Store + 安全
```

技术基线：

| 项目 | 当前实现 |
|---|---|
| 语言 | Go 1.25+，`CGO_ENABLED=0` |
| module | `shelton` |
| 直接第三方依赖 | `gopkg.in/yaml.v3`、`modernc.org/sqlite`（纯 Go，含 FTS5） |
| 持久化 | SQLite WAL + FTS5；Markdown 记忆/技能；文件 artifacts/checkpoints |
| 进程模型 | 一个 profile 一个运行时；CLI 通过 Unix socket/回环 TCP attach |
| 前端 | 纯 REPL；本地 Web Dashboard（只读数据页 + Chat 面板） |
| 执行环境 | `local`、`docker`、`ssh` |
| 发布 | 五平台 CGO-free 归档 + SHA256SUMS；Docker/GHCR |

## 2. 设计原则

1. **模块化单体**：所有模块编译进一个二进制，通过 interface 和进程内事件总线
   协作；不预埋网络拆分。
2. **单一事实来源**：会话/任务/用量/审批/审计在 SQLite；人格/记忆/技能在
   Markdown；大输出在 artifacts；配置在 YAML。
3. **平台无关核心**：CLI、Telegram、Webhook、cron、subagent 都调用同一个
   `agent.Runner`，不复制模型循环。
4. **Prompt 稳定**：系统 prompt 无显式操作时字节稳定；记忆/技能索引/项目上下文
   在会话内冻结。
5. **会话串行**：同一 session key 同时只有一个 turn，由 `SessionActor` 独占内存
   历史。
6. **持续落盘**：消息尽快写 SQLite；压缩创建新 session 段，不删历史。
7. **默认安全**：gateway 默认拒绝；危险操作审批；硬黑名单不可绕过；路径守卫与
   进程边界始终生效。
8. **有界资源**：工具并发、子 Agent、cron、输出、附件、上下文都有上限。
9. **显式装配**：`internal/app` 是唯一 composition root，不使用 `init()` 副作用。
10. **可观测性内建**：日志、审计、usage、healthz、Prometheus metrics、doctor
    是核心路径的一部分。

## 3. 运行形态

| 形态 | 命令 | 启动内容 | profile 锁 |
|---|---|---|---|
| 常驻运行时 | `shelton serve` | Runtime、local API、gateway、cron | 持有至退出 |
| 瘦客户端 | `shelton attach` | 无 DB、无模型调用 | 不持有 |
| 编辑器桥 | `shelton acp` | 无 DB；JSON-RPC 2.0 stdio ↔ 运行中的 serve | 不持有 |
| 独立会话 | `shelton chat` | 独立最小 Runtime、一个 CLI 会话 | 持有至退出 |
| 离线管理 | `cron`/`session delete`（离线）/`backup`/`restore` | 直接打开 profile | 持有 |
| 在线管理 | `session delete --online` | 经运行中 serve 的 Local API | 不持有（serve 持有） |
| 只读聚合 | `usage`/`doctor`/`session list\|show\|search` | 只读 DB/检查 | 不持有（doctor 尝试锁探测） |

同一 profile 的第二个 `serve`/`chat` 会得到锁冲突，错误带 PID 并提示
`shelton attach`。不同 profile 有独立 home/DB/锁。

## 4. 分层与依赖

```text
cmd/shelton
  └─ internal/app（composition root）
       ├─ ops / sessionadmin / sessiontitles / gatewaycp
       ├─ chatrt / localplane / agentops / kernel
       ├─ agent / gateway / cron / subagent / localapi / dashboard
       ├─ policy / approval / security
       ├─ provider / tool / store / memory / skill / command
       └─ model / config / observability

provider ── model
store    ── model, config
agent    ── 抽象接口（Store、ToolRegistry、ProviderRouter、EventSink、Broker）
gateway/cron/subagent ── session.Manager / agent.Runner 接口
```

硬规则：

- `model` 只依赖标准库。
- `store` 不依赖 `agent`/`gateway`。
- `provider` 不依赖 `tool`/`session`。
- `app` 是唯一同时依赖所有实现包的地方。
- `internal/context` 不存在；上下文压缩在 `internal/ctxmgr`。
- `internal/app` 子包依赖边由 `scripts/check-deps.go` 读取 `scripts/app-deps-allow.json` 强制；app 顶层职责与 runtime facade 行数由 `scripts/check-migration/main.go` 强制；AST 边界由 `scripts/check-ast/main.go` 强制；
  子包不得反向 import `internal/app`，核心子包不得 import `internal/localapi`。
- `Local API` 的 `NewServer` 必须显式注入 `contract.SessionService`/`ModelService`/`CommandService`；
  Runtime-only 兼容适配器仅保留在 `internal/localapi/localapitest` 供测试/旧嵌入调用。
- 事件转发使用源端携带的稳定身份；`kernel.SessionResolver` 通过消费侧 `kernel.Binding` 解耦 sqlite 类型。
- Runtime 配置以 `kernel.SettingsStore` 的不可变快照为单一事实源；公开 `Config()` 返回隔离拷贝。
- 工具/能力策略由 `internal/policy.PolicyEngine` 唯一决策；`internal/approval.Service` 只做审批交互与授权状态；硬黑名单、路径/SSRF 与执行层防御不能放宽 policy allow。
- `internal/app/kernel` 承载 transport-neutral CommandPlane ports 与 `ContractCommandService`、`ContractSessionService`、`ContractModelService` 实现；app 仅保留 composition root、localapi/contract DTO adapters 与薄 facade。
- `internal/app/kernel` 目前承载 Runtime ports/skeleton、`SettingsStore`、`SessionResolver`、`SessionLifecycleService`、`SessionRuntimeState`、kernel-owned `SessionCache`/supervisor、session 构造/runner/watch/actor/queue 所有权、read lifecycle、submit/queue/attachments、interrupt/subscribe/stable event ID、resume/fork/archive/unarchive、delete session、model state/catalog/switch、contract services 与 queue recovery；app `runtime.go` 保持 composition/process facade，session/model DTO adapters 位于 `runtime_session_adapter.go` / `runtime_model_adapter.go`。

## 5. Agent turn

```text
user message
  → SessionActor（串行、mailbox、取消）
  → Runner
      → 预检 token / 压缩（ctxmgr）
      → 构建或复用 PromptSnapshot（prompt）
      → provider.Router（fallback、credential pool、streaming）
      → assistant text / tool_calls
      → tool.Registry.Invoke → PolicyEngine.Authorize（唯一决策点）→ tool 执行（并行上限 8，interactive 整批串行）
      → tool results 按原始调用顺序落盘
      → 继续模型循环，直到最终回答
  → 事件（text/tool/approval/usage/compressed）→ CLI/SSE/gateway
```

关键行为：

- 系统 prompt 8 层固定顺序；SOUL、记忆、技能索引、项目上下文冻结。
- 工具结果先脱敏；大输出写 artifacts，只发送头尾预览。
- 取消时已完成的工具结果与未完成调用的 `CANCELED` 结果仍落盘，不写部分
  assistant。
- 压缩创建带 `parent_session_id` 的子 session，旧消息与 FTS 保留。
- 每次模型调用写 `usage_events`；工具调用写 `tool_audit`（引用 `decision_id`）；
  策略决策写 `policy.decision`；审批交互写 `approvals`；SQLite 为规范源，
  每日 JSONL 仅作异步导出。

## 6. 入口适配器

| 入口 | 主要文件 | 说明 |
|---|---|---|
| CLI REPL | `cmd/shelton/chat.go`、`internal/tui` | 流式、斜杠命令、审批 |
| attach | `cmd/shelton/attach.go` | 无 DB 瘦客户端，SSE、重连 |
| ACP | `internal/acp`、`cmd/shelton/acp.go` | stdio JSON-RPC ↔ Local API；无 DB，事件映射与审批桥 |
| local API | `internal/localapi` | HTTP/JSON + SSE；Unix socket/回环 TCP bearer；gateway 事件游标与 SSE 跟随（控制面开启时） |
| Dashboard | `internal/dashboard`、`web/` | 静态外壳公开，数据 API 需 token；Chat 面板经 Local API 会话/事件端点工作 |
| Telegram | `internal/gateway/platform/telegram` | 长轮询、媒体、配对、命令 |
| Webhook | `internal/gateway/platform/webhook` | HMAC、幂等、签名回调 |
| Cron | `internal/cron` | 调度、抢占、无头执行、投递 |
| Subagent | `internal/subagent` | 固定 worker pool、隔离会话、结果通知 |
| Web 工具 | `internal/security/netguard.go`、`internal/web`、`internal/websearch`、`internal/tool/builtin/web` | 默认关闭；SSRF/DNS 固定/重定向/大小/超时、HTML 文本提取、SearXNG/Brave |
| MCP | `internal/mcp` | stdio 与 Streamable HTTP；过滤、结果包装；策略由 PolicyEngine 统一决定 |

所有 gateway 平台复用同一套授权顺序、命令路由、SessionActor、PolicyEngine、
ApprovalService、工具冻结和投递重试。

## 7. 存储

- `state.db`：conversations、sessions、messages、FTS、session bindings、cron、
  subagent jobs、usage、approvals、tool_audit、state_meta。
- `memories/MEMORY.md`、`memories/USER.md`：Markdown，`§` 分隔条目。
- `skills/**/SKILL.md` 与 `skill-bundles/*.yaml`。
- `artifacts/`：大工具结果、微压缩产物。
- `checkpoints/<key>/`：bare shadow git、state、audit。
- `gateway/pairings.json`：配对状态。
- `curator/`：usage、suggestions、audit。
- `logs/`：主日志与每日审计 JSONL。
- `run/`：socket、token、PID/锁文件。

SQLite 使用 WAL、`foreign_keys=ON`、`busy_timeout`、`synchronous=NORMAL`；
迁移 `go:embed` + `schema_version`；所有写通过 Store 串行路径，查询参数化；
时间统一 Unix 秒。`backup` 用 `VACUUM INTO` 生成一致性快照。

## 8. 安全边界

- **审批**：manual/smart/off；硬黑名单永远生效；cron/subagent 无头默认 deny，
  `allow_safe` 放行 allowlist/只读 MCP。审批是防误操作和审计，不是沙箱。
- **路径**：`PathGuard` 解析符号链接、限制 workspace、拒绝受保护路径。
- **密钥**：`.env`/进程环境；日志/错误/审计脱敏；错误只报变量名。
- **Gateway**：默认拒绝；DM 配对；平台/全局 allowlist；Webhook HMAC 即凭证。
- **执行环境**：Docker 只读根/cap-drop/no-new-privileges/默认无网络；SSH 严格
  host key、不读私钥、保留审批。
- **存储**：SQLite/记忆明文；依赖文件权限、磁盘加密和账户隔离。

## 9. 执行环境

| 后端 | 命令 | 文件工具 | 隔离 |
|---|---|---|---|
| `local` | 宿主进程组、超时、env 白名单 | 宿主 `PathGuard`/原子写 | 非沙箱 |
| `docker` | `docker exec` 进入加固容器 | bind mount 宿主侧，共享 PathGuard | 容器边界；跳过宿主审批但保留黑名单 |
| `ssh` | OpenSSH ControlMaster | 远端 POSIX 脚本 | 远端主机；保留审批与黑名单 |

Docker 每个 runtime/cron run/subagent 一个容器；SSH 远端 workspace 必须绝对、
已存在且非系统目录。Checkpoint 只支持 local/docker，不支持 SSH。

## 10. 生命周期

启动：

1. 获取 profile 锁；
2. 打开 SQLite，WAL checkpoint、`quick_check`；
3. 恢复崩溃 turn 标记与 cron run；
4. 装配 provider、工具、审批、记忆、技能；
5. 启动 local API、gateway、cron（按配置）。

优雅退出：

1. 停止接收请求；
2. 取消并落盘运行中 turn；
3. 关闭工具/子进程/容器；
4. SQLite checkpoint 并关闭；
5. 释放 profile 锁。

崩溃后：WAL 可能非空，下次启动恢复；死 socket 被替换；运行中 session 标
`interrupted` 并在访问时原 id 重开。

## 11. 发布与部署

- `scripts/release.sh`：CGO-free 交叉编译 linux/darwin amd64+arm64、windows/amd64；
  确定性 tar.gz/zip；`SHA256SUMS`；可选 GPG；可选 Docker。
- `install.sh`：HTTPS/`file://` 下载、SHA256 校验、严格成员白名单、0700/0600
  权限、首次 `doctor`。
- 部署示例：systemd user unit、launchd LaunchAgent、Docker Compose（distroless、
  只读根、tmpfs、非 root）。
- `shelton backup`/`restore`：SQLite 一致性快照、排除 `.env`、恢复前校验并保留
  `pre-restore-*`。

## 12. 当前边界

已实现：三 provider adapter、fallback/多 key、Docker/SSH、Telegram/Webhook、
cron、子 Agent、stdio 与 Streamable HTTP MCP、默认关闭的 Web 抓取/搜索
（NetGuard SSRF 底线）、会话检索、usage/审计/doctor、Dashboard、Skills Hub、
Curator、Checkpoint、ACP v1 编辑器桥、Web chat shell、gateway 事件游标与 SSE
跟随、
session LRU、M6 集成门禁（含 v1.1 互开验证）、跨平台发布、安装与部署、
Windows 配置 smoke、预算硬保护（M7-01）、会话 `list/show/delete` 与级联删除
（M7-02）、Prometheus `/local/metrics` 与可配置 gateway 限流/容量/保留阈值
（M7-03）、artifact/审计/cron run 保留期清理与 `doctor` 只读容量报告（M7-04）、
attach `/compact` 与只读 `/skills`/`/memory` 对齐（M7-05）、`make m7-gate`
集成门禁与 v1.2.2 互开（M7-06），以及 `security.protected_paths` 传入
local/docker 执行环境的安全前置补丁（M7-10）、在线只读检索与统一命令面
（M8-01/M8-02）、在线安全删除（M8-03）、gateway 事件 SSE 跟随（M8-04）、
自动会话标题（M8-05）与 `make m8-gate` 集成门禁（M8-06）、v1.5 联网与互操作
（M9-00..M9-05：Web 工具、NetGuard 与 MCP Streamable HTTP）。v1.3.0 已发布
（tag `v1.3.0` → `da46091`；Release run `47622668098`）；v1.4.0 已发布
（tag `v1.4.0` → `81da482`；Release run `47654673255`）；v1.5.0 已发布（tag `v1.5.0` → `d05cc52`；Release run `47724063981`）；v1.6.0 已发布（tag `v1.6.0` → `7c4cf69`；Release run `47823294043`；M10-00..M10-06：`model.metadata`、Provider 总/空闲超时与可见输出前重试、doctor 模型诊断、`session show` 上下文估算、gateway 后台压缩）；v1.7.0 已发布（tag `v1.7.0` → `2f5f8ee`；Release run `47847170939`；M11-00..M11-08：图片/文本/PDF 附件统一入口、附件库、多模态能力降级与 retention/EXIF）；v1.8.0 已发布（tag `v1.8.0` → `bd3266d`；Release run `47860423606`；M12-00..M12-06：durable queue、迁移 0006/schema v6、queued 恢复/dispatched 不重放与 Runtime 后台压缩）；v1.9.0 已发布（tag `v1.9.0` → `c91ca1c`；Release run `47950928486`；M13-00..M13-05：审批策略、审计查询、age 加密备份、安全诊断；P1 session 授权持久化与 session export）。

未实现或有限制（详见 [docs/limitations.md](./docs/limitations.md)）：

- 浏览器自动化/JS、登录态、文件下载、向量数据库；MCP 旧 HTTP+SSE、OAuth、
  resources/prompts 与热刷新；`/local/metrics` 无 histogram、无按
  session/model 维度，计数器重启后清零；
- Telegram/Webhook 之外的平台、语音发送、消息编辑；
- 多级子 Agent、轮次间后台压缩；
- 按总大小触发的 artifact/审计清理（v1.3 只按窗口清理）；
- Windows 原生服务、命名管道、进程树清理；
- 真实 Docker/macOS/Windows/干净 VM/72h soak/Telegram 发布门禁。

下一项计划任务以 [PLAN.md](./PLAN.md) 为准。
