# Windows 支持与限制

> 适用版本：M4-01（2026-12-02）；M6-05（2026-12-03）修复配置样例的 Windows
> 路径插值并恢复 CI 原生冒烟。Windows 构建为“尽力支持”（best effort）；
> 完整功能的推荐运行方式是 WSL2。跨平台构建与发布流程见
> [`release.md`](./release.md)。

## 1. 支持范围

| 能力 | Windows 原生 | WSL2 |
|---|---|---|
| 构建/启动、`version`、最小对话 | 支持，CI 原生冒烟（必过） | 支持 |
| `chat` 行式 REPL、`serve`/`attach` | 支持；`serve` 使用回环 TCP | 支持；Unix socket 或 TCP |
| 文件工具、记忆、技能、cron、gateway | 支持，路径/权限语义不同 | 与 Linux 相同 |
| `terminal`/`process` | 通过 `cmd.exe /C`，进程树终止受限 | 完整支持 |
| Docker 执行后端 | 不支持（宿主盘符无法作为 Linux 容器 bind mount） | 需在 WSL 内可用 Docker |
| PTY / 全屏 TUI | 无 | 无（Shelton 当前只提供行式 REPL） |
| 开机自启/服务管理 | 无原生服务；可手工启动或使用计划任务，推荐 WSL2 | systemd/launchd/Compose（M4-02） |

Windows amd64 归档为 `shelton_<version>_windows_amd64.zip`。macOS/Linux 的
归档与校验和见 `release.md`。

## 2. 原生 Windows 限制

### 2.1 进程组与信号

- `terminal`/`process` 使用 `COMSPEC`（通常 `cmd.exe`）的 `/C`，不是
  `/bin/sh -c`。依赖 bash、Unix 工具或 shebang 的技能在原生 Windows 上不可用。
- 子进程以 `CREATE_NEW_PROCESS_GROUP` 启动；当前 `Kill` 只终止直接子进程，
  **不保证终止其派生进程**（Go 尚未实现 Job Object 树终止）。超时或取消后
  可能残留孙进程。长命令建议设置较短 `terminal.timeout_seconds`，或改用 WSL。
- Windows 没有 POSIX `SIGTERM`/`SIGHUP` 语义；控制台 Ctrl-C 会走
  `os.Interrupt` 取消当前 turn。M4-02 未提供 Windows 原生服务安装，常驻运行
  建议使用 WSL2 + systemd，或自行用计划任务启动 `shelton serve` 并处理停止/重启。
- 硬黑名单、审批与无头审批策略与平台无关，仍然生效。

### 2.2 本地 API 与 attach

Windows 通常不支持 Unix domain socket。`shelton serve` 默认的 socket 模式不可用，
必须显式使用回环 TCP：

```powershell
shelton serve --listen tcp://127.0.0.1:8787
shelton attach --server http://127.0.0.1:8787 `
  --token-file "$env:LOCALAPPDATA\shelton\run\api.token"
```

- TCP 监听只接受回环地址；bearer token 自动生成并写入 token 文件，不打印。
- token 文件依赖 Windows ACL 继承，不等同于 POSIX `0600`；请限制 profile 目录
  的访问权限。
- Dashboard 同样通过 `http://127.0.0.1:8787/dashboard/` 访问。

### 2.3 路径、文件与权限

- 默认 home 为 `%LOCALAPPDATA%\shelton`（可用 `SHELTON_HOME` 或 `--home` 覆盖）。
- `PathGuard` 仍执行 workspace containment 与受保护路径检查，但 Windows 路径
  大小写不敏感、卷/UNC 前缀和 junction 会改变边界判断；不要把不可信 junction
  放进 workspace。
- 创建符号链接通常需要开发者模式或管理员权限；`PathGuard` 会解析已存在的链接。
- POSIX 权限位在 Windows 上只能部分模拟；`0600`/`0700` 的实际保护由 ACL 决定。
  原子写（临时文件 + rename）仍可用。
- `config.yaml` 中引用 `${VAR}` 的路径值请使用 YAML 单引号，例如
  `'${SHELTON_HOME}/logs/shelton.log'`。Windows home 形如 `C:\Users\...`，
  双引号标量会把 `\U` 当作 YAML 转义并导致解析失败；`config.example.yaml`
  与文档示例已统一使用单引号。
- 超过 260 字符的路径需要启用 Windows LongPathsEnabled，或在
  `git config --system core.longpaths true` 后使用 checkpoint。建议把 workspace
  放在较短的路径下。

### 2.4 Checkpoint / Rollback

checkpoint 依赖系统 `git`。请安装 Git for Windows 并确保 `git` 在 `PATH` 中；
否则文件写出/terminal 前的自动 checkpoint 会 fail-closed，相关工具返回错误。
WSL 内使用 Linux git，行为与 Linux 一致。

### 2.5 Cron 与时区

cron 使用 IANA 时区名（如 `Asia/Shanghai`），不接受 Windows 时区显示名
（如 `China Standard Time`）。M4-01 起二进制嵌入 `time/tzdata`，因此
Windows 和 distroless 镜像无需额外安装 tzdata 即可解析 IANA 时区。

### 2.6 Docker 与 SSH 后端

- `terminal.backend: docker` 在 Windows 宿主上会被拒绝：宿主盘符无法直接作为
  Linux 容器的 bind mount 目标。需要容器隔离时请使用 WSL2 内的 Docker。
- `terminal.backend: ssh` 使用系统 `ssh` 客户端，可连接 POSIX 远端；本地
  `ssh` 客户端的进程树终止仍受 2.1 的限制，远端由 SSH master 的 `-O exit`
  清理。
- Windows 原生文件权限/路径差异不会因 SSH 后端改变远端行为；workspace 指远端
  绝对路径。

## 3. WSL2 推荐用法

WSL2 提供 Linux 内核、Unix socket、POSIX 权限和完整 `/bin/sh`，是 Windows 上
运行 Shelton 的推荐方式。

### 3.1 安装发布包

在 WSL（Ubuntu）内，把归档与 `SHA256SUMS` 下载到同一目录：

```bash
mkdir -p ~/shelton-release && cd ~/shelton-release
sha256sum -c SHA256SUMS
tar -xzf shelton_<version>_linux_amd64.tar.gz
mkdir -p ~/.local/bin
install -m 0755 shelton ~/.local/bin/shelton
export PATH="$HOME/.local/bin:$PATH"
shelton version
```

把 `~/.local/bin` 加入 `~/.bashrc`/`~/.zshrc` 的 `PATH`。不要在没有校验的情况下
运行从网络下载的二进制。

### 3.2 目录选择

- 把 `SHELTON_HOME`、workspace、skills、checkpoint 放在 WSL 的 ext4 文件系统
  （例如 `~/shelton-home`、`~/projects/...`）。
- 避免把 workspace 放在 `/mnt/c/...`：跨文件系统 I/O 慢，Unix 权限、符号链接、
  inotify 和文件名大小写语义也会退化。
- 如需编辑 Windows 侧文件，先在 WSL 内复制到 ext4，再让 Agent 操作。

### 3.3 最小对话验收

```bash
export SHELTON_HOME="$HOME/.shelton"
shelton config check
shelton doctor
shelton chat -q <<'EOF'
Reply with exactly: wsl-ok
EOF
```

`chat` 需要有可用的 provider 配置与 key（放在 `$SHELTON_HOME/.env`，权限
`0600`）。没有真实 key 时，使用仓库内的自动化冒烟：

```bash
cd /path/to/shelton
go test ./cmd/shelton -run '^TestReleaseSmoke$' -count=1 -v
```

该测试不需要网络或真实模型，构建发布配置的二进制并完成一次回环 fake provider
对话。

### 3.4 从 Windows 访问 Dashboard

在 WSL 内：

```bash
shelton serve --listen tcp://127.0.0.1:8787
```

WSL2 默认启用 localhost 转发，Windows 浏览器打开
`http://127.0.0.1:8787/dashboard/`，token 从 WSL 的
`~/.shelton/run/api.token` 读取并粘贴到页面。不要关闭 Windows 防火墙或把监听
改成非回环地址；Shelton 本身会拒绝非回环绑定。

## 4. 原生 Windows 验收步骤

1. 解压 `shelton_<version>_windows_amd64.zip`，把 `shelton.exe` 放到 PATH。
2. `shelton version` 应输出版本、commit、构建时间与 `windows/amd64`。
3. 在 `%LOCALAPPDATA%\shelton` 放置 `config.yaml` 与 `.env`（参考
   `config.example.yaml`、`.env.example`），或运行 `install.sh` 的等价手工步骤。
4. `shelton config check`、`shelton doctor`。
5. `shelton chat -q` 完成一次最小对话；需要审批的命令在交互式 `chat` 中确认。
6. 如需 `serve`，使用第 2.2 节的回环 TCP 命令。

CI 在 `windows-latest` 上自动执行 `TestReleaseSmoke`（版本 + 最小对话），
该 job 为必过项。若失败，先修复回归；确认属于已知平台限制时，记录原因并至少
完成一次上述 WSL 验收。

## 5. 已知缺口（后续任务）

- Job Object 进程树终止：需要新的平台文件与 `Kill` 实现，涉及
  `internal/env/local`、`docker`、`ssh` 的 Windows 分支。
- Windows 原生服务安装/自启：尚未实现；M4-02 只提供 systemd、launchd 与
  Docker Compose 示例。
- Windows 原生 PTY/全屏 TUI：当前没有 TUI 计划，`chat` 保持行式。
- 原生 Docker 后端：依赖 WSL2；不计划在 Windows 宿主直接 bind mount。
- 路径/Permission 的完整 Windows 语料测试：现有测试在 CI Windows runner 上
  只跑发布冒烟，尚未覆盖全部安全路径语料。
