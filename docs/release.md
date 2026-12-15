# 跨平台构建与发布（M4-01）

> 状态：已完成（2026-12-02）。任务见 `PLAN.md` M4-01，设计依据
> `design.md` §22.3/§24 Phase 4。Windows 的运行时限制见
> [`windows.md`](./windows.md)。

## 1. 产物

`scripts/release.sh` 一次构建五个目标，全部 `CGO_ENABLED=0`：

| 目标 | 归档 |
|---|---|
| linux/amd64 | `shelton_<version>_linux_amd64.tar.gz` |
| linux/arm64 | `shelton_<version>_linux_arm64.tar.gz` |
| darwin/amd64 | `shelton_<version>_darwin_amd64.tar.gz` |
| darwin/arm64 | `shelton_<version>_darwin_arm64.tar.gz` |
| windows/amd64 | `shelton_<version>_windows_amd64.zip` |

每个归档包含可执行文件、`config.example.yaml` 和 `.env.example`，供
`install.sh --version` 在无源码 checkout 的机器上完成安装；`SHA256SUMS` 覆盖
全部归档。可执行文件使用 `0755` 权限，配置样例使用 `0644`，归档成员使用
`0/0` 属主和提交时间作为 mtime，tar 使用 `gzip -n`；在相同
commit、相同 `--date`（或 `SOURCE_DATE_EPOCH`）下重复构建应得到相同校验和
（Go 构建本身已使用 `-trimpath` 与 `-buildvcs=false`）。

GitHub Release 同时附带 `install.sh`，因此可以用
`curl .../releases/latest/download/install.sh | bash -s -- --version v1.0.0`
在无 checkout 的机器上下载、校验并安装。完整步骤、systemd/launchd/Compose
示例、升级与备份恢复见 [`deploy.md`](./deploy.md)。

## 2. 本地构建

```bash
make release
# 等价
bash scripts/release.sh
```

默认版本来自 `git describe --tags --always --dirty`，commit 为
`git rev-parse --short=12 HEAD`，日期为当前 UTC 时间。可显式指定：

```bash
bash scripts/release.sh \
  --version v1.0.0 \
  --commit "$(git rev-parse --short=12 HEAD)" \
  --date "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  --out dist
```

环境变量 `VERSION`、`COMMIT`、`DATE`、`DIST`、`SOURCE_DATE_EPOCH` 可覆盖
对应默认值。脚本在 dirty 工作树上会打印警告；发布前应使用干净 checkout 和
tag。

构建当前平台后，脚本会执行一次 `shelton version`；非宿主平台只做交叉编译，
运行验证由第 5 节的 CI 矩阵完成。

## 3. 校验和与可选签名

```bash
cd dist
sha256sum -c SHA256SUMS
```

可选 GPG 分离签名：

```bash
make release-sign
# 或
GPG_KEY=<key-id> bash scripts/release.sh --sign
```

生成 `SHA256SUMS.asc`，验证：

```bash
gpg --verify SHA256SUMS.asc SHA256SUMS
```

签名默认关闭，因为私钥不应存放在仓库或 CI 的普通变量中。需要 CI 自动签名时，
由发布者自行把私钥注入受保护的 secret 并在 release 步骤中执行
`gpg --import`；本项目不内置私钥管理。

## 4. Docker 镜像

`Dockerfile` 使用两阶段构建：`golang:1.25-bookworm` 编译静态二进制，
`gcr.io/distroless/static-debian12:nonroot` 作为运行时。默认入口为
`shelton serve`，`SHELTON_HOME=/data`，镜像内 `/data` 归 nonroot 用户所有。

```bash
make docker                    # 构建 shelton:<version>
# 或
bash scripts/release.sh --docker --image shelton
```

运行示例：

```bash
mkdir -p data
cp config.example.yaml data/config.yaml
cp .env.example data/.env
chmod 600 data/.env
# 在 data/.env 写入 provider/Telegram 密钥，不要把密钥放到 docker run -e
docker run -d --name shelton \
  --user "$(id -u):$(id -g)" \
  -v "$PWD/data:/data" \
  shelton:v1.0.0
docker exec -it shelton /usr/local/bin/shelton attach
```

生产部署推荐使用 [`deploy/docker-compose.yml`](../deploy/docker-compose.yml)
与 [`deploy.md`](./deploy.md)，其中包含只读根文件系统、tmpfs 和停止宽限期。

注意：

- 本地 API 仍只允许回环 TCP；容器内 `serve` 默认使用 Unix socket，
  通过 `docker exec ... attach` 访问。不要把 bearer token 暴露到公网。
- distroless 镜像没有 shell、git 和包管理器。`terminal` 的 local 后端会因
  缺少 `/bin/sh` 返回 `UNAVAILABLE`；checkpoint 需要 `git`。需要在容器内执行
  命令或使用 checkpoint 时，请在宿主安装，或配置 `terminal.backend: ssh`
  指向一台 POSIX 主机。容器内模型对话、gateway、cron、memory/skills 与
  Dashboard 静态资源仍可用。
- 镜像默认以 nonroot 运行；bind mount 的宿主目录需允许对应用户写入。
- 本开发机没有 Docker daemon，镜像构建在本地未执行；`make check` 不依赖
  Docker，发布前应在有 Docker 的主机执行一次 `make docker` 并冒烟启动。

## 5. CI 与发布流水线

`.github/workflows/ci.yml` 在每次 push/PR 上：

1. `package` job 在当前 Linux runner 上运行完整 `scripts/release.sh`，
   `sha256sum -c` 并断言五个归档存在。
2. `smoke` job 在 Ubuntu、macOS、Windows runner 上运行
   `go test ./cmd/shelton -run '^TestReleaseSmoke$'`。该测试用与发布相同的
   `-ldflags` 构建二进制，断言 `shelton version` 的 version/commit/date/
   OS/arch，并对回环 fake OpenAI provider 完成一次 `chat -q` 最小对话，
   检查 SQLite 已写入。
   - Windows 与 macOS 均为必过项。Windows 冒烟覆盖构建、版本与最小对话；
     原生进程树终止等运行限制见 [windows.md](./windows.md)，不影响该测试。
   - `config.example.yaml` 的路径值使用 YAML 单引号，避免 Windows home
     （`C:\Users\...`）在双引号标量中触发 `\U` 非法转义。

`.github/workflows/release.yml` 由 `v*` tag 触发：

1. `verify` 执行 `make check` 与 `make docs-check`。
2. `publish` 运行 `scripts/release.sh --version "$GITHUB_REF_NAME"`，用
   `gh release create` 创建/更新 GitHub Release 并上传五个归档、
   `SHA256SUMS` 与 `install.sh`。
3. `docker` 构建镜像并推送到 `ghcr.io/<owner>/<repo>:<tag>` 与 `:latest`。

发布页不自动附带 GPG 签名；如需签名，按第 3 节在本地/受控环境生成后手动
上传 `SHA256SUMS.asc`。

## 6. 平台验收记录

| 平台 | 构建 | 启动 + 版本 | 最小对话 | 说明 |
|---|---|---|---|---|
| linux/amd64 | 本机通过 | 本机通过 | 本机 `TestReleaseSmoke` 通过 | 归档解包后运行 |
| linux/arm64 | 本机交叉编译通过 | 本机无法执行 | CI 构建；无 arm64 runner | 交叉编译产物由 CI 校验 |
| darwin/amd64 | 本机交叉编译通过 | 本机无法执行 | GitHub macOS runner | 代码在 CI 运行 |
| darwin/arm64 | 本机交叉编译通过 | 本机无法执行 | GitHub macOS runner | 代码在 CI 运行 |
| windows/amd64 | 本机交叉编译通过 | 本机无法执行 | GitHub Windows runner（CI 必过） | 另见 WSL 手工步骤 |

Windows 原生冒烟若在 CI 中失败，先修复回归；确认属于已知平台限制时，记录
原因并至少按 `windows.md` 的 WSL 步骤完成一次 `shelton version` 与 `chat -q`
最小对话。

## 7. 发布检查清单

v1.0.0 的完整清单与发布日步骤见
[v1-release-checklist.md](./archive/reports/v1-release-checklist.md)。通用门禁：

- [ ] 干净 checkout，tag 已创建并推送。
- [ ] `make check` 与 `make docs-check` 通过；`make gate` 通过（含边界与文档检查）。
- [ ] 当前版本已同步：`README.md`、`docs/README.md`、`PLAN.md` 基线、
      `CHANGELOG.md` 最新正式版本；对应 `docs/release-notes-vX.md` 已创建并被
      `docs/README.md` 索引。
- [ ] `make release-smoke` 在目标平台通过。
- [ ] `make release` 产出五个归档与 `SHA256SUMS`，`sha256sum -c` 通过。
- [ ] 干净 profile 安装：`make deploy-smoke`。
- [ ] 升级保留配置/记忆：`make upgrade-smoke`。
- [ ] 可选：`make release-sign`，验证 `SHA256SUMS.asc`。
- [ ] 可选：在有 Docker 的主机 `make docker`，用 `docker run ... version`
      与一次 `chat -q` 冒烟。
- [ ] macOS/Windows/WSL 至少各完成一次版本与最小对话（第 6 节）。
- [ ] 记录已知限制：Windows 见 `windows.md`；distroless 无 shell。

## 8. 已知限制

- Windows 原生进程树终止、PTY/TUI、Unix socket 与文件权限语义受限；
  完整行为建议在 WSL 中运行。详见 `windows.md`。
- Docker 镜像未在本机构建/运行；CI 的 release workflow 会构建并推送，但
  首次发布前需人工确认 distroless 运行时与挂载权限。
- 交叉编译产物无法在 Linux 开发机上原生执行；macOS/Windows 的运行时验证
  依赖 CI runner 或人工机器。
- 归档不含 LICENSE：v1.0.0 经维护者确认不添加 LICENSE（保留所有权利，
  2026-12-02）。第三方依赖仍按各自许可证授权。
