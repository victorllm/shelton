# M1 演示与测试报告

> 日期：2026-11-28　阶段：M1（可用 Agent）　状态：**M1 门禁通过**
>
> 本文记录 M1-12 的端到端 demo、安全回归语料、门禁证据与工具/记忆/技能/审批用法。演示和回归测试全部使用 `t.TempDir()` 与本地 fake OpenAI-compatible endpoint，不访问真实模型、真实密钥或真实 `~/.shelton`。

## 1. 一键复现

```bash
# 在仓库根目录执行；不需要 API key，也不需要预先创建 SHELTON_HOME
go test ./internal/app -run 'TestM1' -count=1 -v
```

期望输出：

```text
--- PASS: TestM1DemoProjectWorkflowAndRestartReuse
--- PASS: TestM1SecurityRegressionBlocksDangerousTraversalAndMemoryOverflow
--- PASS: TestM1HardBlacklistCannotBeDisabledAtAppLevel
--- PASS: TestM1SecurityRegressionRejectsInjectedMemoryBeforeProviderCall
--- PASS: TestM1ApprovalTimeoutFailsClosed
PASS
ok      shelton/internal/app
```

测试文件：`internal/app/m1_demo_test.go`。测试内的 fake endpoint 按脚本依次返回预先编排的 assistant 回复或 tool call，因此行为确定、可重复，不依赖网络或真实模型。

## 2. 端到端 Demo：读取 → 检查 → 修复 → 记忆 → 技能 → 重启复用

`TestM1DemoProjectWorkflowAndRestartReuse` 在临时 workspace 中创建：

- `answer.txt`，内容为 `41`；
- `check.sh`，仅当 `answer.txt` 为 `42` 时退出 0。

然后启动一次真实的 `app.Chat` 单轮会话，fake endpoint 依次驱动 Agent 调用：

| 步骤 | 工具调用 | 断言 |
|---|---|---|
| 读取项目 | `read_file answer.txt` | 返回 `41` |
| 运行检查 | `terminal ./check.sh` | 退出失败，tool result 含 `fail: answer is not 42` |
| 修复 | `patch answer.txt`（`41` → `42`） | 文件内容变为 `42` |
| 重新检查 | `terminal ./check.sh` | tool result 含 `ok: answer is 42` |
| 写记忆 | `memory add` | `memories/MEMORY.md` 含该条事实 |
| 建技能 | `skill_manage create fix-answer` | `skills/fix-answer/SKILL.md` 写入成功 |
| 收尾 | 最终 assistant 文本 | stdout 含 `demo complete: check passes` |

随后在同一个临时 home 中启动**第二个全新的 `app.Chat` 会话**（模拟重启）：

- 新 session id 与第一次不同；
- 第 8 次 provider 请求的 system prompt 同时包含新记忆与 `fix-answer` 技能索引；
- 最终回答写入 stdout。

这覆盖了 M1-12 的验收路径：项目操作、工具循环、修复验证、记忆持久化、技能创建，以及跨会话/重启复用。

## 3. 安全回归语料

| 场景 | 测试 | 断言 |
|---|---|---|
| 硬黑名单（manual） | `TestM1SecurityRegressionBlocksDangerousTraversalAndMemoryOverflow` | `rm --no-preserve-root` 返回 `COMMAND_BLOCKED`；该探针没有删除目标，即使分类器回归也只会因缺少操作数失败 |
| 硬黑名单（`approvals.mode=off`） | `TestM1HardBlacklistCannotBeDisabledAtAppLevel` | 关闭审批后仍返回 `COMMAND_BLOCKED` |
| 危险命令无审批前端 | 同上 | `chmod 600 keep/keep.txt` 在 `-q`/无 Broker 时返回 `APPROVAL_REQUIRED`，文件权限仍为 `0644` |
| 路径穿越 | 同上 | `read_file ../outside.txt` 返回 `INVALID_PATH`，workspace 外文件未变 |
| 注入文本 | `TestM1SecurityRegressionRejectsInjectedMemoryBeforeProviderCall` | 恶意 `MEMORY.md` 在调用 provider 前被拒绝，provider 请求数为 0，错误信息不回显原文 |
| 超限记忆 | `TestM1SecurityRegressionBlocksDangerousTraversalAndMemoryOverflow` | 200 字符条目超过配置的 64 字符上限，返回 `MEMORY_LIMIT_EXCEEDED`，未写入文件 |
| 审批超时 | `TestM1ApprovalTimeoutFailsClosed` | 1 秒超时后 tool result 为 `APPROVAL_TIMEOUT`、stderr 渲染 `approval <id>: timeout`，`chmod` 未执行、文件权限不变，turn 正常收尾 |

更细的分类器与审批单元语料位于 `internal/approval` 与 `internal/tool/builtin/terminal`，覆盖 `rm -rf /` 变体、fork bomb、块设备写入、嵌套解释器、`curl | sh`、`off` 模式审计、`session` 授权隔离和 `always` 二次确认。

## 4. 门禁证据

| 验收点 | 证据测试 | 关键断言 |
|---|---|---|
| Prompt 稳定 | `internal/prompt`：`TestGoldenSystemPrompt`、`TestGoldenFullPrompt` | 固定分层顺序与字节级 golden；无时间戳/随机数 |
| 压缩后可继续长对话 | `internal/agent`：`TestRunnerCompactsBeforeModelCall` | 预检触发摘要并创建子 session，续接请求带 `<context_summary>` 且正常得到 `final answer` |
| 工具结果顺序 | `internal/agent`：`TestRunnerParallelToolResultsPreserveCallOrder` | 并行完成后仍按原始 tool_call 顺序落盘 |
| interactive 串行 | `internal/agent`：`TestRunnerInteractiveBatchRunsSerially` | 批内含 interactive 工具时整批串行 |
| 硬黑名单不可绕过 | `internal/tool/builtin/terminal`：`TestTerminalHardBlacklistBlocksWithoutBroker`、`TestTerminalHardBlacklistAuditedUnderOffMode` | 无 Broker、`off` 模式均拒绝且不启动进程 |
| 审批超时 | `internal/tool/builtin/terminal`：`TestTerminalApprovalTimeoutDoesNotExecute`；`internal/app`：`TestM1ApprovalTimeoutFailsClosed` | 超时拒绝、命令不执行；app 层渲染与收尾正常 |
| 记忆/技能跨会话 | `internal/app`：`TestM1DemoProjectWorkflowAndRestartReuse` | 新会话 system prompt 含新记忆与技能索引 |

## 5. 测试报告

环境：Go 1.27.3 linux/amd64，基线 `dc7b6d8` + M1-12 工作区改动，`CGO_ENABLED=0` 构建。

| 命令 | 结果 |
|---|---|
| `make check` | exit 0（fmt-check、vet、test、test-race、build） |
| `go test -count=1 -race ./internal/app -run 'TestM1'` | ok，约 3.1s |
| `go test -count=1 ./internal/prompt -run 'TestGolden'` | ok |
| `go test -count=1 ./internal/agent -run 'TestRunnerCompactsBeforeModelCall\|TestRunnerParallelToolResultsPreserveCallOrder\|TestRunnerInteractiveBatchRunsSerially'` | ok |
| `go test -count=1 ./internal/tool/builtin/terminal -run 'TestTerminalHardBlacklist\|TestTerminalApprovalTimeout'` | ok |
| `GOOS/GOARCH` 交叉编译 linux/amd64、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64 | 5/5 成功 |

以上均为本地 fake endpoint/真实临时文件系统测试；没有调用真实外部服务。

## 6. M1 门禁检查表

- [x] Demo 可重复执行（`go test ./internal/app -run 'TestM1'`）。
- [x] 危险命令无法绕过硬黑名单（manual 与 `off` 模式均 `COMMAND_BLOCKED`）。
- [x] 压缩后可继续长对话（摘要请求后正常续接并完成 turn）。
- [x] 记忆/技能跨会话生效（重启后新 session prompt 含二者）。
- [x] 安全语料覆盖危险命令、路径穿越、注入文本、超限记忆与审批超时。
- [x] `make check`、未缓存 race、五平台交叉编译通过。
- [x] 工具/记忆/技能/审批用法已更新到 README 与本文。

**结论：M1 门禁通过，可以进入 M2（常驻与自动化）。下一步 `M2-01`。**

## 7. 用法速查

### 7.1 工具

Agent 在 chat 中自动选择工具；用户只需用自然语言描述任务。当前工具集：

| 工具 | 用途 |
|---|---|
| `terminal` | 在 `agent.workspace` 中执行命令；危险命令需审批 |
| `process` | 查看/轮询/等待/终止后台进程 |
| `read_file`、`write_file`、`patch`、`search_files` | 有界文件读写、唯一匹配修改、文本搜索 |
| `memory` | 新增/替换/删除 `MEMORY.md`、`USER.md` 条目 |
| `skills_list`、`skill_view`、`skill_manage` | 列出、查看、创建/修改技能 |

所有文件工具都被限制在 workspace 内；`terminal` 使用进程组、超时、输出上限与 env 白名单。

### 7.2 记忆

- 路径：`$SHELTON_HOME/memories/MEMORY.md` 与 `USER.md`。
- 条目以单独一行 `§` 分隔，按 rune 计数（默认 2,200 / 1,375）。
- 对话中让 Agent 记住事实即可；也可直接编辑文件（保持 `0600`）。
- `/memory` 查看当前条目与用量。
- 记忆在**新会话或 `--resume` 的兼容快照**中注入；同一会话内修改不会改变已冻结的 system prompt。

### 7.3 技能

- 目录：`$SHELTON_HOME/skills/<category>/<name>/SKILL.md`；`skills.external_dirs` 为只读外部目录。
- 手写 frontmatter 的 `name`/`description`，正文按 `When to Use` / `Procedure` / `Pitfalls` / `Verification` 组织。
- 对话中可直接让 Agent 用 `skill_manage` 创建/修改技能。
- `/<skill> [args]` 把正文作为 user 消息注入，不改变 system prompt。
- `/skills` 查看实时列表；`/skills reload` 重建当前会话的 L0 索引（仅空闲）。

### 7.4 审批

- `approvals.mode`：`manual`（默认）、`off`、`smart`（当前按 manual 处理）。
- 交互式 TTY：危险命令在 stderr 显示审批 id 与命令，然后：

```text
/approve <id>            # 仅本次
/approve <id> session    # 当前会话、同一命令+cwd
/approve <id> always     # 持久 always，仍需 /approve <id> confirm 二次确认
/deny <id>
```

- 超时或取消默认拒绝；等待期间仍可用 `/status` 查看状态。
- 管道/`-q` 模式没有审批前端，需要审批的命令 fail-closed 返回 `APPROVAL_REQUIRED`；硬黑名单始终返回 `COMMAND_BLOCKED`，`off` 模式也不例外。
