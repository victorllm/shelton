# Shelton

Shelton 是一个仿 Hermes Agent 架构的**本地优先、自托管、单二进制 personal agent**，使用 Go 实现。

> 当前状态：M0-05 领域模型。二进制支持版本输出和 `config check`，尚不能对话。
> 架构见 [design.md](./design.md)，执行计划见 [PLAN.md](./PLAN.md)，Claude Code 工作约定见 [CLAUDE.md](./CLAUDE.md)。

## 设计要点

- 模块化单体：一个二进制同时承载 CLI/TUI、gateway、cron、本地 API。
- 每个 profile 一个运行时进程；CLI 通过本地 IPC 附着。
- SQLite（WAL + FTS5）保存会话与状态；Markdown 保存记忆与技能。
- 模型无关：OpenAI-compatible、OpenAI Responses、Anthropic Messages。
- 默认安全：gateway 默认拒绝、危险命令审批、硬黑名单、可选容器沙箱。

## 要求

- Go 1.25+
- 构建不要求 CGO（`CGO_ENABLED=0`）
- `go test -race` 需要可用的 C 工具链

## 构建与运行

```bash
make build
./bin/shelton
./bin/shelton config check --home /tmp/shelton-home --config config.example.yaml
```

当前预期输出类似：

```text
shelton dev (commit none, built unknown, linux/amd64)
config:  /home/.../config.example.yaml
status:  found
home:    /tmp/shelton-home
profile: default
configuration ok
```

## 开发命令

```bash
make fmt        # go fmt ./...
make fmt-check  # 检查 gofmt
make vet        # go vet ./...
make test       # go test ./...
make test-race  # go test -race ./...
make lint       # staticcheck（若已安装）
make check      # fmt-check + vet + test + test-race + build
```

如果 Go 不在 `PATH` 中，可以覆盖变量：

```bash
make GO=/path/to/go GOFMT=/path/to/gofmt check
```

## 项目结构（M0-03 骨架）

```text
cmd/shelton/          # 单二进制入口
internal/app/         # composition root（后续装配 runtime）
internal/config/      # 配置、home、profile
internal/model/       # 核心领域类型
internal/store/       # SQLite 持久化
internal/provider/    # 模型 provider 抽象
internal/agent/       # Agent 循环
internal/prompt/      # prompt 组装
internal/observability/
config.example.yaml    # 配置样例
.env.example           # 环境变量样例（不含真实密钥）
Makefile
design.md
PLAN.md
CLAUDE.md
```

## 领域模型

`internal/model` 定义 Agent 核心的纯类型与不变量：

- `Message`、`ContentPart`、`ToolCall`、`ToolResult`、`Reasoning`、`Usage`。
- `Session`、`Conversation`、`Event`。
- `ValidateSequence` 校验角色交替与 tool call/result 配对；`Repair` 对损坏历史做确定性修复并报告 `RepairIssue`。
- `MarshalStable` / `CanonicalJSON` 提供稳定 JSON；`model.Error` 提供 provider/tool/store/security 等错误码。

## 日志与脱敏

- `internal/observability` 提供 `slog` 初始化：text/json、级别过滤、stderr 或文件输出。
- 文件日志权限 `0600`，目录 `0700`；日志轮转与审计文件后续实现。
- 所有日志 message 和 attrs 经过 redacting handler；API key、Bearer/Authorization、password/token/secret、私钥块、URL 凭据等会被替换为 `[REDACTED]`。
- session/tool 边界使用 `observability.Recover(value, logger, component)` 或 `observability.Protect`，panic 转为错误，不拖垮进程。
- 脱敏是纵深防御的一部分，不能替代“不记录密钥”的编码约定。

## CI

GitHub Actions 工作流：`.github/workflows/ci.yml`

- `test`：Linux/amd64 上执行 `fmt-check`、`vet`、`test`、`test-race`、`CGO_ENABLED=0` 构建和版本输出 smoke test。
- `cross-build`：交叉编译 Linux amd64/arm64、macOS amd64/arm64、Windows amd64。
- 本地等价检查：`make check`。
- CI 不访问真实模型、Telegram 或外部业务服务。

## 配置与 Profile

默认目录：

- Linux/macOS：`~/.shelton`
- Windows：`%LOCALAPPDATA%\shelton`
- 覆盖：`SHELTON_HOME`、`--home`、`--profile`

命名 profile 位于 `<home>/profiles/<name>/`，拥有独立的 config、SQLite、记忆、技能、日志和运行目录；`--profile default` 使用根目录。命名 profile 会加载 base `.env` 作为共享密钥，再由自己的 `.env` 覆盖；进程环境变量优先级最高。

首次配置：

```bash
mkdir -p ~/.shelton
cp config.example.yaml ~/.shelton/config.yaml
cp .env.example ~/.shelton/.env
chmod 600 ~/.shelton/.env
# 编辑 ~/.shelton/config.yaml 和 ~/.shelton/.env

./bin/shelton config check
./bin/shelton config check --profile coder
```

配置规则：

- 优先级：CLI flags > 环境变量 > `.env` > `config.yaml` > 内置默认值。
- `config_version: 1`；未知字段导致解析失败（严格校验）。
- 支持 `${VAR}` 环境变量插值；密钥建议只放在 `.env`，使用 `api_key_env` 引用。
- `.env` 建议权限 `0600`；权限过宽会在 `config check` 中给出警告。
- `config check` 退出码：`0` 表示无错误（警告不失败），`1` 表示配置错误，`2` 表示参数错误。

当前最小实现尚未创建目录或数据库；`--home` 只影响路径解析。

## 许可证

D2 已确认：v1 开发阶段暂不添加许可证文件。正式发布前再决定。
