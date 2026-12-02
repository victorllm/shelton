# 安装与常驻部署（M4-02）

> 状态：已完成（2026-12-02）。任务见 `PLAN.md` M4-02，设计依据
> `design.md` §2.2。发布归档的构建与签名见 [`release.md`](./release.md)，
> Windows 限制见 [`windows.md`](./windows.md)。

本文覆盖从 release 归档安装、首次 `doctor` 检查、systemd/launchd/Docker
Compose 常驻运行，以及升级、备份和恢复。所有示例都假设单用户、自托管、
默认 profile。

## 1. 从 release 安装

`install.sh` 有两种来源：

- release 下载：从 GitHub Release（或镜像）下载当前平台归档，校验
  `SHA256SUMS` 后安装；
- 本地 checkout：`make build`、复用 `./bin/shelton` 或安装预编译二进制。

Release 归档包含 `shelton`、`config.example.yaml` 和 `.env.example`，因此
下载安装不需要源码。脚本不会覆盖已有的 `config.yaml`/`.env`，不会启动
后台服务。

### 1.1 下载安装

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version v1.0.0
```

`--version latest` 会调用 GitHub API 解析最新 tag：

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version latest
```

脚本行为：

1. 用 `uname` 识别 `linux|darwin` 与 `amd64|arm64`；
2. 从
   `https://github.com/victorllm/shelton/releases/download/<version>/`
   下载 `shelton_<version>_<os>_<arch>.tar.gz` 与 `SHA256SUMS`；
3. 只接受 HTTPS 或 `file://` 下载地址；
4. 校验归档 SHA-256，并检查归档成员只能是三个预期文件（拒绝路径穿越、
   符号链接和额外成员）；
5. 安装到 `~/.local/bin/shelton`，创建 `~/.shelton`（0700）和
   `config.yaml`/`.env`（0600）；
6. 运行 `shelton version`、`config check` 和首次 `shelton doctor`。

私有镜像（必须同时提供 `SHA256SUMS`，且为 HTTPS 或 `file://`）：

```bash
bash install.sh --version v1.0.0 \
  --base-url https://mirror.example.com/shelton/v1.0.0
```

也可以直接给出校验和，跳过对 `SHA256SUMS` 的下载：

```bash
bash install.sh --version v1.0.0 \
  --base-url https://mirror.example.com/shelton/v1.0.0 \
  --sha256 <64-hex-digest>
```

从本地归档安装（会检查同目录的 `SHA256SUMS`；没有时用 `--sha256`）：

```bash
bash install.sh --archive dist/shelton_v1.0.0_linux_amd64.tar.gz
```

先手动校验再安装：

```bash
cd dist
sha256sum -c SHA256SUMS
gpg --verify SHA256SUMS.asc SHA256SUMS   # 仅当发布了签名
bash ../install.sh --archive "$PWD/shelton_v1.0.0_linux_amd64.tar.gz"
```

可用选项：

| 选项 | 作用 |
|---|---|
| `--version VERSION` | 下载指定 release（`latest` 解析最新 tag） |
| `--base-url URL` | 覆盖 release 目录 |
| `--archive FILE` | 从本地归档安装 |
| `--sha256 HEX` | 指定归档 SHA-256 |
| `--skip-verify` | 跳过校验（不推荐） |
| `--home DIR` | profile 目录（默认 `$SHELTON_HOME` 或 `~/.shelton`） |
| `--bin-dir DIR` | 二进制目录（默认 `~/.local/bin`） |
| `--binary FILE` | 安装本地预编译二进制（需要 checkout 的模板） |
| `--no-build` | 使用 checkout 中已有的 `./bin/shelton` |
| `--skip-check` | 跳过 `config check` 与 `doctor` |

### 1.2 从 checkout 安装

```bash
bash install.sh
bash install.sh --home /srv/shelton --bin-dir /usr/local/bin
bash install.sh --binary /path/to/shelton
```

### 1.3 首次检查

安装脚本最后会运行：

```bash
shelton version
shelton config check
shelton doctor
```

`doctor` 检查配置、`.env` 权限、SQLite 完整性、schema/迁移、profile 锁和
磁盘空间；安装时还没有 provider key 也能通过。填入密钥后再运行：

```bash
chmod 600 ~/.shelton/.env
shelton doctor --connectivity
```

`--connectivity` 会发起一次最小的 provider 请求；需要真实 key，可能产生
少量费用。密钥只放在 `.env` 或进程环境，不要写进 `config.yaml`。

## 2. systemd（Linux 用户服务）

仓库提供 [`deploy/systemd/shelton.service`](../deploy/systemd/shelton.service)，
默认使用 `~/.local/bin/shelton`、`~/.shelton` 和
`~/shelton-workspace`。

```bash
mkdir -p ~/.config/systemd/user ~/shelton-workspace
cp deploy/systemd/shelton.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now shelton

# 退出登录/重启后仍运行
loginctl enable-linger "$USER"

systemctl --user status shelton
journalctl --user -u shelton -f
```

自定义路径时编辑 unit 中的 `Environment=SHELTON_HOME=`、`ExecStart=` 和
`WorkingDirectory=`。服务是普通用户进程；它仍受审批、硬黑名单和路径守卫
约束。不要用 `Environment=` 或 `EnvironmentFile=` 注入 provider/Telegram
密钥，应用只从 profile `.env` 读取。

自动恢复：

- `Restart=on-failure` + `RestartSec=5`：崩溃或非零退出后重启；
- `systemctl --user stop` 发送 SIGTERM，应用按顺序停止入口、落盘 turn、
  checkpoint WAL、释放 profile 锁，退出码 0，不触发重启；
- 如果进程在 turn 中崩溃，重启后 `Store.Recover` 把该会话段标记为
  `interrupted`，会话历史和 WAL 保持一致，`attach --session` 继续使用原
  session id。

本机验收使用临时 `systemd-run --user` 服务、SIGKILL 主进程，systemd 以新
PID 重启，`serve` 重建 Unix socket：

```
==> SIGKILLing pid 609489; waiting for systemd restart
==> restarted as pid 609548
deploy-smoke: PASS (linux/amd64)
```

## 3. launchd（macOS）

仓库提供
[`deploy/launchd/com.shelton.agent.plist`](../deploy/launchd/com.shelton.agent.plist)。
它通过 `/bin/sh -c` 创建 `~/shelton-workspace`，再 `exec`
`~/.local/bin/shelton serve`；默认 profile 是 `~/.shelton`。

```bash
mkdir -p ~/Library/LaunchAgents
cp deploy/launchd/com.shelton.agent.plist ~/Library/LaunchAgents/
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.shelton.agent.plist
launchctl enable gui/$(id -u)/com.shelton.agent

launchctl print gui/$(id -u)/com.shelton.agent
# 修改配置后重新加载
launchctl bootout gui/$(id -u)/com.shelton.agent
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.shelton.agent.plist
```

`KeepAlive` 使用 `SuccessfulExit=false`，崩溃/非零退出后按
`ThrottleInterval=10` 重启；正常 SIGTERM 退出不重启。自定义 `--home` 或
`--bin-dir` 时编辑 plist 中的 shell 命令。应用日志在
`<home>/logs/`，LaunchAgent 本身不额外写 stdout。

macOS 的 `launchd` 启动/重启/崩溃恢复需要在真实 macOS 或 CI macOS runner
上验收；本仓库的 Linux 开发机只能校验 plist 结构，无法运行 `launchctl`。

## 4. Docker Compose

镜像基于 distroless（无 shell、无包管理器），入口是 `shelton serve`，
`SHELTON_HOME=/data`。示例见
[`deploy/docker-compose.yml`](../deploy/docker-compose.yml)。

```bash
mkdir -p data/workspace
cp config.example.yaml data/config.yaml
cp .env.example data/.env
chmod 700 data data/workspace
chmod 600 data/.env
# 在 data/.env 填入 provider key

docker compose -f deploy/docker-compose.yml up -d
docker compose -f deploy/docker-compose.yml logs -f
```

默认以 `SHELTON_UID:SHELTON_GID`（1000:1000）运行，以便绑定挂载的
`./data` 可写；如账号不同：

```bash
SHELTON_UID=$(id -u) SHELTON_GID=$(id -g) \
  docker compose -f deploy/docker-compose.yml up -d
```

也可以使用镜像内置的 distroless nonroot 用户：

```bash
sudo chown -R 65532:65532 data
SHELTON_UID=65532 SHELTON_GID=65532 \
  docker compose -f deploy/docker-compose.yml up -d
```

示例启用只读根文件系统、`no-new-privileges`、`cap_drop: ALL` 和 64 MiB
`/tmp` tmpfs。`data/` 是唯一持久化目录。

Compose 不发布端口：`serve` 使用容器内私有 Unix socket，Telegram gateway
只发起出站长轮询。Webhook gateway 按设计必须绑定回环地址，因此 TLS 和
反向代理应放在宿主，或改用宿主二进制运行该集成。容器内没有 `git`、
`docker` 和 shell，`terminal`/checkpoint 等编码工作流应使用宿主二进制或
配置 SSH 后端：

```yaml
# data/config.yaml 中的示例，不是默认值
terminal:
  backend: ssh
```

升级/备份时先停止写入：

```bash
docker compose -f deploy/docker-compose.yml stop
docker compose -f deploy/docker-compose.yml run --rm shelton \
  backup --home /data --out /data/backups/pre-upgrade.tar.gz
docker compose -f deploy/docker-compose.yml pull
docker compose -f deploy/docker-compose.yml up -d
```

恢复：

```bash
docker compose -f deploy/docker-compose.yml stop
docker compose -f deploy/docker-compose.yml run --rm shelton \
  restore --home /data --from /data/backups/pre-upgrade.tar.gz --yes
docker compose -f deploy/docker-compose.yml up -d
```

`docker compose run` 会继承服务的 `read_only`/`tmpfs`/`user` 设置；备份输出
放在 `data/backups/`（已属于 `/data` 绑定挂载）。真实 Docker 环境与镜像
构建（`make docker`）需要在有 Docker daemon 的主机验收；本 Linux 开发机
没有 Docker，Compose 文件仅做静态校验。

## 5. 升级

先停止服务并备份；备份需要独占 profile 锁，不能在 `serve` 运行时执行。

```bash
# systemd
systemctl --user stop shelton

# 保存当前二进制，便于回滚
cp "$(command -v shelton)" ~/.local/bin/shelton.prev

# 归档包含 state.db 快照、配置、SOUL、记忆、技能与 bundles
shelton backup --out ~/shelton-pre-upgrade.tar.gz

# 安装新版本（也可以 curl 下载）
bash install.sh --version v1.0.0

# 再次检查后启动
shelton doctor
systemctl --user start shelton
systemctl --user status shelton
```

升级后的首次 `serve`/`chat` 会按需执行 SQLite 迁移。`doctor` 会显示
schema 与迁移状态；升级前应确认备份完整，且不要在未备份时降级。

回滚：

```bash
systemctl --user stop shelton
cp ~/.local/bin/shelton.prev ~/.local/bin/shelton
shelton restore --from ~/shelton-pre-upgrade.tar.gz --yes
shelton doctor
systemctl --user start shelton
```

回滚会恢复到备份时刻的数据；备份之后产生的消息、记忆和配置修改不会保留。

## 6. 备份与恢复

### 6.1 备份

```bash
systemctl --user stop shelton
shelton backup
# 或显式路径/自动化
shelton backup --out /secure/shelton-2026-12-02.tar.gz --json
```

默认输出 `<home>/backups/shelton-backup-<UTC>.tar.gz`（0600）。归档包含：

- `state.db`：通过 SQLite `VACUUM INTO` 生成的一致性快照（无 WAL/SHM）；
- `config.yaml`、`SOUL.md`；
- `memories/`、`skills/`、`skill-bundles/`；
- `manifest.json`（格式版本、创建时间、profile、Shelton 版本、schema 版本、
  排除项）。

明确排除：`.env`（密钥不进入备份）、`checkpoints/`、`artifacts/`、`logs/`、
`gateway/`、`run/`、`curator/` 和 SQLite sidecar。备份归档仍包含对话、记忆
和配置等敏感数据；离机保存前应自行加密（如 `age` 或 `gpg`），并限制文件
权限。

备份命令持有 profile 锁；`serve` 运行时会失败，提示先停止服务。无法停机
时，可以在不影响服务的只读副本上使用 `sqlite3`/`VACUUM INTO`，但这不属于
`install.sh`/CLI 的支持路径。

### 6.2 恢复

```bash
systemctl --user stop shelton
shelton restore --from /secure/shelton-2026-12-02.tar.gz --yes
shelton doctor
systemctl --user start shelton
```

恢复会先完整解包到 `<home>/.restore-*`，校验格式、成员路径和 SQLite
完整性，然后：

1. 把现有 `state.db`、`state.db-wal`、`state.db-shm`、`config.yaml`、
   `SOUL.md`、`memories/`、`skills/`、`skill-bundles/` 移到
   `<home>/backups/pre-restore-<UTC>/`；
2. 把归档内容原子地 rename 到 profile；
3. 不触碰 `.env`、日志、artifacts、checkpoints 和 gateway 状态。

`.env` 不在归档中，新机器恢复后需要重新放入 key：

```bash
install -m 600 /dev/null ~/.shelton/.env
# 编辑 .env，填入 provider/Telegram 密钥
chmod 600 ~/.shelton/.env
shelton doctor --connectivity
```

不安全归档（绝对路径、`..`、`.env*`、额外成员、符号链接）、格式版本不匹配
或损坏的 SQLite 会在写入 profile 之前被拒绝。`--yes` 是强制确认；没有它
不会创建/替换任何 profile 数据。

## 7. 故障恢复

| 现象 | 处理 |
|---|---|
| `profile is locked by pid ...` | 已有 `serve`/`chat`/`cron` 在运行；先停止，或使用 `shelton attach` 操作现有运行时 |
| 服务反复重启 | `journalctl --user -u shelton -n 100`；常见原因是 `.env` 缺少 key、config 校验失败或端口/socket 权限 |
| 数据库损坏 | 停止服务，保留 `state.db` 副本，使用最近备份 `shelton restore --yes`；`doctor` 会报告 `quick_check` |
| 崩溃后会话显示 `interrupted` | 正常恢复行为；`shelton attach --session <key>` 或 `chat --resume` 会原 id 重开并保留历史 |
| 陈旧 Unix socket | 运行时只清理死 socket；如果进程已退出但 socket 仍在，确认没有活动进程后可删除 `<home>/run/shelton.sock` 再启动 |
| 磁盘空间不足 | `doctor` 报告 warn/error；清理 `artifacts/`、`logs/`、旧备份或 checkpoint 配额，然后重试 |

审计日志在 `<home>/logs/audit-YYYY-MM-DD.jsonl`，应用日志在
`<home>/logs/`；两者都是 0600 文件。`shelton doctor --json` 可用于监控。

## 8. 验收与发布门禁

本机（Linux/amd64，systemd user manager）已执行（v1.0.0，2026-12-02）：

```bash
make release VERSION=v1.0.0
DEPLOY_SMOKE_VERSION=v1.0.0 make deploy-smoke
UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke
```

`deploy-smoke` 使用临时 profile 与临时二进制目录，从 release 归档安装，
校验错误 checksum 会被拒绝；随后运行 `doctor`、用 `systemd-run --user`
启动 `serve`、SIGKILL 主进程并确认 systemd 以新 PID 重启、备份并恢复 profile。
`upgrade-smoke` 先安装上一版本，再覆盖安装 v1.0.0，验证配置、`.env` 与
记忆逐字节保留，并再次执行备份/恢复。结果：

```
deploy-smoke: PASS (linux/amd64)
upgrade-smoke: PASS (linux/amd64, v0.9.0-upgrade-smoke -> v1.0.0)
```

仍需在发布前人工执行的门禁：

1. 干净的 Linux VM/容器（无 Go、无 checkout）按第 1 节 curl 安装；
2. 真实 systemd unit（`~/.config/systemd/user/shelton.service`）enable、
   reboot 后自动启动，`kill -9` 后自动重启并能 `attach`；
3. macOS 使用 launchd plist 完成 bootstrap、崩溃重启与 `launchctl bootout`；
4. 有 Docker daemon 的主机构建 `ghcr.io/victorllm/shelton`，按第 4 节
   启动、升级、备份与恢复；
5. Windows 的安装与 WSL2 常驻方式，按 [`windows.md`](./windows.md) 验收；
   本任务不提供 Windows 原生服务安装器，原生 `serve` 需自行用计划任务启动。

本机没有 Docker daemon、macOS 和 Windows，因此第 3–5 项无法在本机执行。
