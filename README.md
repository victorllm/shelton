# Shelton

Shelton 是一个仿 Hermes Agent 架构的**本地优先、自托管、单二进制 personal agent**，使用 Go 实现。

> 当前状态：M0-02 CI 基线。二进制只输出版本信息，尚不能对话。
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
```

当前预期输出类似：

```text
shelton dev (commit none, built unknown, linux/amd64)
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

## 项目结构（M0-01 骨架）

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
Makefile
design.md
PLAN.md
CLAUDE.md
```

## CI

GitHub Actions 工作流：`.github/workflows/ci.yml`

- `test`：Linux/amd64 上执行 `fmt-check`、`vet`、`test`、`test-race`、`CGO_ENABLED=0` 构建和版本输出 smoke test。
- `cross-build`：交叉编译 Linux amd64/arm64、macOS amd64/arm64、Windows amd64。
- 本地等价检查：`make check`。
- CI 不访问真实模型、Telegram 或外部业务服务。

## 配置目录

规划中的默认目录为 `~/.shelton`，可通过 `SHELTON_HOME`、`--home`、`--profile` 覆盖；M0-03 开始实现。

## 许可证

D2 已确认：v1 开发阶段暂不添加许可证文件。正式发布前再决定。
