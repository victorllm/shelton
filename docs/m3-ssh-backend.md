# M3-02 SSH 执行后端

> 状态：已完成（2026-12-02）。设计依据 `design.md` §12.4，任务见 `PLAN.md` M3-02。

## 1. 它解决什么

`terminal.backend: ssh` 把 `terminal`、`process`、`read_file`、`write_file`、`patch`、`search_files` 指向一台远端主机：命令在远端执行，文件工具读写远端目录。它适合把 Agent 与生产 VPS/跳板机隔离，避免在本地放置项目副本。

SSH 不是一次性沙箱。远端主机、账号权限和已有文件都是长期资源，因此 Shelton **保留宿主审批与硬黑名单**：危险命令仍会请求 `/approve`，硬黑名单永远拒绝。需要一次性隔离时使用 Docker 后端。

生命周期与 local/docker 一致：

| 环境 | 生命周期 |
|---|---|
| standalone `shelton chat` / `serve` Runtime | 启动时建立 SSH 连接，关闭时断开 |
| 每个 cron run | 该次 run 建立，结束（成功、失败或取消）时断开 |
| 每个 subagent child | 该 child 建立，结束或取消时断开 |

每个环境使用一个 OpenSSH multiplex master 连接，后续命令和文件操作复用该连接，避免每次调用重新握手。

## 2. 配置

```yaml
terminal:
  backend: ssh
  timeout_seconds: 180
  max_output_chars: 50000
  env_passthrough: []       # SSH 后端忽略此项并给出 warning
  ssh:
    host: vps.example.com   # 主机名或 IPv4/IPv6（IPv6 可写 [2001:db8::1]）
    port: 22
    user: shelton
    key: ~/.ssh/id_ed25519  # 本地私钥路径；空则使用 ssh-agent/OpenSSH 默认身份
    known_hosts: ~/.ssh/known_hosts  # 本地 known_hosts；空则使用 OpenSSH 默认
    workspace: /srv/app     # 远端绝对路径，必须已存在
```

要求：

- 客户端有系统 `ssh`（OpenSSH）；Shelton 不读取私钥内容，只把路径交给 `ssh -i`。私钥口令需要由 ssh-agent 提供，因为固定使用 `BatchMode=yes`，不会出现交互式口令提示。
- 主机密钥始终严格校验：`StrictHostKeyChecking=yes`。首次连接前应自行把主机公钥加入 `known_hosts`（例如 `ssh-keyscan`，并核对指纹）；校验失败会返回 `UNAVAILABLE`，不会自动接受新主机密钥。
- `workspace` 必须是远端已存在的绝对目录。禁止 `/`、`/proc`、`/sys`、`/dev`、`/etc`、`/boot`、`/run`、`/usr`、`/bin`、`/sbin`、`/lib`、`/lib64`、`/var/lib/docker`、`/var/lib/containerd` 及其子目录；也拒绝 `/home`、`/root`、`/tmp`、`/srv`、`/opt`、`/mnt`、`/media` 等顶层目录。应指向具体项目目录。
- 远端需要 POSIX shell 与 `realpath`、`find`、`head`、`tail`、`stat`、`mktemp`、`dirname`、`basename`、`wc`、`cat`、`chmod`、`mv`。缺失工具会返回 `TOOL_ERROR`/`UNAVAILABLE` 并说明缺少的工具。
- 连接建立时会解析远端 workspace 的真实路径与 `$HOME`，拒绝位于 `$HOME/.ssh`、`$HOME/.shelton`、`/etc` 内（或等于这些目录）的 workspace。

## 3. 连接与复用

建立连接时执行：

```text
ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes \
    -o ConnectTimeout=15 -o ServerAliveInterval=30 -o ServerAliveCountMax=3 \
    -p <port> -l <user> [-i <key> -o IdentitiesOnly=yes] \
    [-o UserKnownHostsFile=<known_hosts>] \
    -M -N -S <control socket> <user>@<host>
```

- control socket 位于 `0700` 的临时目录（路径过长时提示设置更短的 `TMPDIR`）。
- 启动时轮询 `ssh -O check`，默认 30 秒超时；启动失败返回 `UNAVAILABLE`，不会回退到 local。
- `Close` 先 `ssh -O exit`，超时后杀死 master 进程组并删除控制目录；幂等。
- master 异常退出后，后续命令可能由 OpenSSH 直接建立新连接（仍执行严格主机密钥校验）；不会静默跳过校验。
- 后台进程句柄是本地 `ssh` 客户端进程；`process kill` 杀死本地客户端组。SSH 协议不提供同步远端 kill，远端命令可能稍后才收到 HUP。

## 4. 命令与文件语义

- `Exec`/`Start` 将命令包装为 `cd <cwd> && <command>` 后在远端执行；相对 cwd 基于远端 workspace，绝对 cwd 原样使用（与 local 后端一致）。命令本身仍是模型提供的 shell 字符串，由审批/硬黑名单约束。
- 输出默认有界（`terminal.max_output_chars`，按字节截断并保留头尾）；命令超时、ctx 取消会杀死本地 ssh 客户端进程组。
- `ReadFile`：远端 `realpath -e` 解析后检查 containment 与保护路径，`wc -c` 限制单次读取上限（默认 8 MiB），用 `tail -c`/`head -c` 读取 offset/limit 字节。
- `WriteFile`：解析父目录真实路径并检查，`mktemp` 在同目录创建临时文件，`cat` 写入，`chmod` 后 `mv -f` 原子替换；默认权限 `0644`，写入失败会清理临时文件；目标为目录/FIFO/设备等非普通文件时拒绝。
- `Stat`：输出目录/大小/权限/mtime；GNU 与 BSD `stat` 都支持；非普通文件（FIFO/设备等）返回 `TOOL_ERROR`。
- `Glob`：远端 `find -type f -print0` 列出文件（最多 16 MiB 列表、最多 5000 个候选），本地用 Go `path.Match` 匹配，结果排序且最多 1000 条。因此超大树的 glob 只覆盖前 5000 个文件。
- `Grep`：候选同样限制为前 5000 个普通文件，逐个读取（单文件默认 1 MiB）后在本地用 Go `regexp` 匹配，保持与 local 后端相同的正则语义；跳过二进制/非 UTF-8 文件、保护路径和排除目录，默认最多 200 条、硬上限 10000 条。
- 文件工具不能逃出远端 workspace；符号链接会解析后检查，指到 workspace 外或保护路径会被拒绝。

## 5. 错误分类

远端辅助脚本使用固定退出码，客户端映射为结构化错误：

| 退出码 | 含义 | 映射 |
|---|---|---|
| 2 | 路径不存在 / parent 缺失 / 悬空链接 | `FILE_NOT_FOUND`（连接握手缺失 workspace 为 `INVALID_INPUT`） |
| 64 | 文件超过读取上限 | `INVALID_INPUT` + `ErrFileTooLarge` |
| 66 | 非普通文件或目标是目录 | `TOOL_ERROR` |
| 125 | 命中远端保护路径 | `SECURITY` |
| 126 | 路径逃出 workspace | `SECURITY` |
| 127 | 远端缺少必要工具 | `TOOL_ERROR` |
| 255 | OpenSSH 连接/认证/主机密钥错误 | `UNAVAILABLE` |

命令本身的非零退出码仍通过 `ExecResult.ExitCode` 返回，不算错误；只有 255 且 stderr 匹配连接类错误才映射为 `UNAVAILABLE`。

## 6. 审批与安全

- SSH 后端 **不** 跳过审批（`containerBackend=false`）：`terminal` 仍先执行硬黑名单，再按 `approvals.mode` 请求审批；cron/subagent 继续使用各自的无头策略。
- 不转发宿主环境变量：OpenSSH 的 `SendEnv` 需要服务端配合，且容易泄漏密钥。`terminal.env_passthrough` 在 SSH 后端被忽略，`config check` 会给出 warning。
- 私钥路径只进入 ssh argv，内容从不读取、不记录；错误与日志只包含主机、用户、端口和脱敏后的 stderr。
- 远端保护路径固定为 `$HOME/.ssh`、`$HOME/.shelton`、`/etc`；`Options.ProtectedPaths` 可供程序化调用追加，但配置层不把本地保护路径映射到远端。
- 远端 workspace 的内容（包括 `CLAUDE.md`、`.shelton.md`、脚本）视为不可信数据；prompt 注入扫描仍在本地执行，但不会因为文件在远端就放宽。
- SSH 只隔离执行位置，不降低远端账号权限。请使用专用低权限账号，并限制 sudo/authorized_keys。

## 7. 已知限制

- 只有 terminal/file 工具走远端；system prompt、项目上下文文件、记忆、技能、cron 定义、SQLite、审计与 gateway inbox 仍在本地 profile。远端 workspace 中的 `CLAUDE.md`/技能不会自动成为本地上下文。
- cron 的 `workdir` 仍在本地解析；SSH 后端命令固定使用 `terminal.ssh.workspace`（及相对 cwd），不要把 job 级 workdir 当作远端路径。
- gateway 附件写入本地 workspace 的 `.shelton/gateway-inbox`，SSH 后端看不到这些文件；需要远端处理时应先由用户/工具复制到远端 workspace。
- 无 SFTP/SCP、端口转发、ProxyJump 专用配置、远端 PTY 或 `process write`；需要跳板机时可在 `~/.ssh/config` 中配置 `ProxyJump`，Shelton 使用系统 ssh 会读取该配置。
- `Grep` 是逐文件 SSH 往返，候选上限 5000；大仓库搜索会明显慢于 local，必要时在远端用 `terminal` 调用 `grep`/`rg`。
- 杀死本地 ssh 客户端不保证远端进程立即终止；精确管理远端后台进程应在命令内使用 PID/进程组。
- Windows 客户端可编译，但本地 ssh 客户端无法终止整棵子进程树；远端仍是 POSIX。
- 真实集成测试需要可达 sshd 与预置密钥；本机没有可用 sshd，因此只运行了 fake `ssh` CLI 测试。

## 8. 验证

```bash
# 单元/装配测试（fake ssh CLI，无需网络）
go test ./internal/env/ssh ./internal/app ./internal/config
go test -race -count=1 ./internal/env/ssh ./internal/app ./internal/config

# 真实远端集成测试；缺少环境变量时自动 skip
SHELTON_SSH_TEST_HOST=vps.example.com \
SHELTON_SSH_TEST_USER=shelton \
SHELTON_SSH_TEST_WORKSPACE=/srv/shelton-test \
SHELTON_SSH_TEST_KEY=~/.ssh/id_ed25519 \
SHELTON_SSH_TEST_KNOWN_HOSTS=~/.ssh/known_hosts \
  go test -v ./internal/env/ssh -run TestSSHEnvironmentIntegration

# 全量门禁
make check
```

fake 测试覆盖：master/参数/生命周期、严格主机密钥与 BatchMode 参数、cwd/退出码/超时/取消、后台 Start/Kill、连接失败与 255 映射、非法 host/user/port、系统目录与受保护 workspace、文件读写/权限/大小上限/offset、路径逃逸与保护路径、含空格与单引号路径、Glob/Grep、文件操作取消与基础设施错误。真实集成测试覆盖远端 `pwd`、Write→Read、Stat、Glob、Grep、越界拒绝与清理。
