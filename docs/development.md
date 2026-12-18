# 开发指南

> 本仓库是 Go 模块化单体。开始改动前先读 [CLAUDE.md](../CLAUDE.md)、
> [ARCH.md](../ARCH.md)、[docs/architecture-contracts.md](./architecture-contracts.md)
> 和 [PLAN.md](../PLAN.md)；`design.md` 是历史设计参考，不再作为当前实现同步目标。
> 架构/数据模型/安全默认值变更必须先确认并更新当前架构/契约文档。

## 1. 环境

| 依赖 | 版本/说明 |
|---|---|
| Go | 1.25+ |
| make | 质量门禁 |
| git | checkpoint 与版本注入 |
| staticcheck | 可选，`make lint` |
| Docker | 可选，Docker 后端与镜像 |
| OpenSSH | 可选，SSH 后端 |
| zip / gpg | 可选，Windows 归档与签名 |

```bash
export PATH=/path/to/go/bin:$PATH
export GOCACHE=/tmp/shelton-go-cache    # 默认缓存目录不可写时
make check
```

CI/测试必须使用临时 `SHELTON_HOME`（`t.TempDir()`），绝不读写真实
`~/.shelton`。不要提交真实 API key、Telegram token 或 SSH 私钥。

## 2. 目录

```text
cmd/shelton/              # main：参数解析、退出码，调用 internal/app
internal/app/             # 唯一 composition root + Runtime/入口适配
internal/app/ops/         # backup/telemetry 子包 + doctor/diagnostic/limits
internal/app/sessionadmin/
internal/app/sessiontitles/
internal/app/gatewaycp/
internal/app/chatrt/
internal/app/localplane/
internal/app/agentops/
internal/app/kernel/       # Runtime ports/settings/session lifecycle/state/cache/event/contract services
internal/config/          # config、home、profile、校验
internal/model/           # Message/Event/Usage 等纯类型
internal/agent/           # Runner、turn 状态机、工具循环
internal/prompt/          # 系统 prompt、快照、上下文文件
internal/ctxmgr/          # token 估算、压缩、微压缩
internal/provider/        # provider 接口、router、adapter、fallback、pool
internal/tool/            # Tool 接口、registry、schema、内置工具
internal/env/             # local/docker/ssh 执行环境
internal/memory/          # MEMORY.md/USER.md
internal/skill/           # SKILL.md、索引、manage、hub
internal/session/         # Actor、binding、session key
internal/command/         # 斜杠命令注册表
internal/store/sqlite/    # SQLite、迁移、FTS、备份
internal/gateway/         # 平台无关 gateway、pairing、delivery、platform/*
internal/localapi/        # Unix socket/回环 TCP HTTP + SSE
internal/cron/            # 解析、调度、执行
internal/subagent/        # worker pool、生命周期
internal/mcp/             # stdio 与 Streamable HTTP MCP client
internal/web/             # HTML/文本提取
internal/websearch/       # SearXNG/Brave provider
internal/policy/          # 唯一 PolicyEngine、事实模型、constraint 聚合与决策审计端口
internal/approval/        # 审批 UI、等待/超时与会话/always 授权状态机（不是策略决策）
internal/security/        # 路径、注入扫描、脱敏、NetGuard SSRF
internal/observability/   # slog、audit、usage、doctor
internal/tui/             # REPL（M0 纯 REPL；Bubble Tea 未接入）
skills/                   # 内嵌官方技能
web/                      # Dashboard 静态资源（go:embed）
deploy/                   # systemd/launchd/compose 示例
scripts/                  # release、demo、soak、部署 smoke
```

依赖方向：

```text
cmd/app → agent/gateway/cron/subagent
        → provider/tool/store/memory/skill
        → model/config/security/observability
```

规则：

- `model` 只依赖标准库；
- `store` 不依赖 `agent`/`gateway`；
- `provider` 不依赖 `tool`/`session`；
- `agent` 只依赖抽象接口；
- 不创建 `internal/context`（与标准库冲突），使用 `internal/ctxmgr`；
- 不通过 `init()` 注册，全部在 `app` 显式装配。

## 3. 核心不变量

改动前确认不会破坏：

1. 同一 profile 只有一个 runtime（profile 锁）。
2. 同一 session key 同时只有一个运行中 turn（Actor 串行）。
3. 系统 prompt 无显式操作时字节稳定（无时间戳/随机数/session id）。
4. 记忆与技能索引在会话开始时冻结。
5. 消息严格角色交替；tool call/result 成对；结果按调用顺序落盘。
6. 消息尽快持久化；压缩创建新 segment，不删除历史。
7. 工具参数按 JSON Schema 校验；大输出落 artifacts + 预览。
8. 硬黑名单不可绕过；gateway 默认拒绝；审批超时拒绝。
9. 记忆按 rune、原子写、去重、扫描。
10. 文件工具解析符号链接并限制根目录。
11. 密钥不进日志/prompt/记忆/审计原文。
12. SQLite 单写者、参数化查询。

## 4. 常用命令

```bash
make fmt        # go fmt ./...
make fmt-check  # gofmt 检查
make vet        # go vet ./...
make test       # go test ./...
make test-race  # go test -race ./...
make lint       # staticcheck（若安装）
make build      # CGO_ENABLED=0 构建 bin/shelton
make check      # fmt-check + vet + test + test-race + build
make docs-check # 文档版本、过期表述、导航与相对链接检查
make gate       # 边界/文档检查 + 核心集成门禁

make mvp-demo   # M2 MVP demo
make m3-gate    # M3 集成门禁
make m4-gate    # M4 性能、稳定性与崩溃恢复演练
make soak       # 10 分钟缩放 soak
make release    # 五平台归档 + SHA256SUMS
make release-smoke
make deploy-smoke
make upgrade-smoke
make docker
```

运行单个测试：

```bash
go test ./internal/agent -run TestRunner -count=1 -v
go test -race ./internal/session -count=1
```

## 5. 新增工具

1. 在 `internal/tool/builtin/<name>` 实现 `tool.Tool`：
   - `Name()`、`Description()`、`Schema()`、`IsAvailable()`、`PolicyDescriptor()`、`Prepare()`、`Execute()`；
   - schema 封闭（`additionalProperties: false`），必填字段明确；
   - `Prepare()` 只解析参数并返回规范化 `policy.Resources` 与私有执行闭包，不返回风险/审批结论；
   - 错误返回结构化 `tool.NewError(code, message)`，不要 panic。
2. 在 `internal/app/agentops/tools.go` 通过 `ExecutionStackFactory` 注册到 Registry；所有调用经唯一 `PolicyEngine`。需要审批时由 `ApprovalService` 交互，工具自身不调用它。
3. 路径/命令/网络输入在 policy evaluator 中声明规则，执行层保留 PathGuard/NetGuard/硬黑名单纵深防御。
4. 大输出使用统一的 artifact/截断路径，不要直接返回无限字符串。
5. 测试覆盖 schema、错误码、取消、边界、权限与脱敏；并发工具跑 `-race`。
6. 更新 `docs/tools.md`、`config.example.yaml`（如有配置）和 `PLAN.md`。

## 6. 新增 provider

1. 在 `internal/provider/<name>` 实现 client，满足 `provider.Provider`。
2. 处理：
   - 流式 SSE 与 JSON 响应的共同组装；
   - 错误分类（auth/permission/not found/rate limit/timeout/context overflow/
     retryable provider error）；
   - key 脱敏；
   - tool call 参数与 ID 保留；
   - usage 归一化（输入/输出/缓存读/缓存写/推理）；
   - 取消与超时。
3. 在 `internal/provider/factory` 注册 type；接入 `Router`、fallback、
   credential pool（如适用）。
4. `internal/config/validate.go` 校验新字段；`config.example.yaml` 加示例。
5. 契约测试使用 `httptest` 和 fixture，不访问真实端点；覆盖流式、非流式、
   错误、取消、可见输出后的不重试。
6. 更新 `docs/providers.md`。

## 7. 数据库迁移

- 文件：`internal/store/sqlite/migrations/NNNN_name.sql`，`go:embed` 加载。
- 迁移前备份；迁移必须幂等。
- 所有写通过 Store 串行路径；查询参数化。
- 新增表/字段/修改 session/message schema 属于设计变更，**先问用户**并更新
  `ARCH.md` 与 `docs/architecture-contracts.md`（`design.md` 保留为历史参考）。
- 时间统一 Unix 秒（与 design 一致）；大字段/JSON 明确标注。
- 测试覆盖：空库、已有数据、重复迁移、失败回滚、`quick_check`。
- `shelton doctor` 检查 schema version 与迁移状态。

## 8. 测试约定

- 表驱动；`httptest`、fake provider、`t.TempDir()`、`SHELTON_HOME`。
- 不访问真实模型、Telegram、SSH、用户目录或网络。
- 安全改动必须加安全语料测试（路径、审批、注入、gateway 授权、密钥）。
- prompt/消息/压缩改动必须有 golden 或不变量测试。
- 并发/取消改动必须 `go test -race`。
- 破坏性 shell 测试只在临时目录，使用受控脚本。
- 失败必须修复或 `t.Skip` 并写明原因；不要静默忽略。

完整测试矩阵和 demo 见 [testing.md](./testing.md)。

## 9. 日志与错误

- 使用 `observability.NewLogger`，不要自建未脱敏 handler。
- 日志用 `slog` 字段：component/session/turn/tool_call/tool/err。
- 错误用 `fmt.Errorf("...: %w", err)` 包装；跨边界用 `model.NewError`/
  `WrapError`/`ErrorCode`。
- 不在库代码 panic；session/tool 边界用 `observability.Protect`/`Recover`。
- 不记录密钥；错误消息只显示环境变量名。
- 文件日志 0600、目录 0700。

## 10. 配置

- `internal/config` 是唯一入口；不要在业务包读 `config.yaml` 或散落
  `os.Getenv`。
- 新增字段必须同时更新 `Config`、默认值、`config.example.yaml`、校验和测试。
- YAML 严格字段校验；`${VAR}` 在解析前插值；引用变量时加引号。
- 优先级：CLI > 进程环境 > profile `.env` > base `.env` > `config.yaml` >
  默认值。
- 密钥只放 `.env`/进程环境；不要新增打印密钥的日志。

## 11. 发布

```bash
make check
make docs-check
make gate
make release
make release-smoke
make deploy-smoke      # Linux
```

发布前同步当前版本事实（`README.md`、`docs/README.md`、`PLAN.md`、
`CHANGELOG.md`）与对应 `docs/release-notes-vX.md`，并确认
[docs/doc-governance.md](./doc-governance.md) 规则；`make docs-check` 会检查
版本一致性、最新发布说明、关键导航、过期表述与相对链接。

发布产物：linux/darwin amd64+arm64、windows/amd64；确定性 tar.gz/zip；
`SHA256SUMS`；可选 GPG。版本通过 `-ldflags` 注入。详见
[release.md](./release.md) 与 [deploy.md](./deploy.md)。

发布前门禁（本机无法完成的部分）：macOS/Windows 运行时、真实 Docker 容器、
干净 VM/容器安装、真实 systemd reboot、72h soak、真实 Telegram 端到端。

## 12. 代码风格

- `gofmt`；包名短小；避免 `util`/`common`。
- `context.Context` 第一个参数；不要存进 struct。
- 并发有界（errgroup/worker pool/信号量）；不要泄漏 goroutine。
- 锁内不做网络/磁盘 I/O。
- 接口定义在消费者侧，保持小。
- 序列化稳定：结构体/有序字段，不依赖 map 迭代。
- 优先标准库；新增第三方依赖需用户确认并说明用途/体积/许可证。
- 不添加 LICENSE；不引入 cgo。
- 代码标识符、日志、工具错误用英文；文档和 CLI 帮助可用中文。

## 12. 迁移门禁

- `scripts/check-migration/main.go` 检查 `internal/app` 结构规则：禁止 `runtime_core.go` 与 `*_compat.go` 重新出现；`runtime.go` 必须保持 composition/process facade（行数上限 1600）；app 内禁止重新引入 `contractSessionService` / `contractModelService`；同时检查 ExecutionStackFactory、Policy V2 与 localapi 端口约束。
- `scripts/check-ast/main.go` 检查 contract 文件、localapi 生产源码、core package import 边界与本地化适配器约束；
- 新增 adapter 应放入职责明确的 adapter 文件（如 `runtime_session_adapter.go`、`runtime_model_adapter.go`、`session_deps_adapter.go`），不得把业务状态机重新放回 `runtime.go`；
- 迁移 task 只有在旧实现、旧 wrapper、旧边界和旧接口删除后才算完成。

## 13. 文档

- 用户文档在 `docs/`，索引见 [docs/README.md](./README.md)。
- 架构变更同步 `ARCH.md` / `docs/architecture-contracts.md`；计划变更同步 `PLAN.md`；`design.md` 仅作历史参考。
- 新增/修改行为同步更新对应指南与 `README.md`。
- 命令、配置字段、默认值必须与代码一致；不确定时先读代码再写文档。
- 不把真实密钥、用户 id、聊天内容写入示例。
