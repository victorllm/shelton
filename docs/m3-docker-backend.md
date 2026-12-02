# M3-01 Docker 执行后端

> 状态：已完成（2026-12-01）。设计依据 `design.md` §12.4/§17.4，任务见 `PLAN.md` M3-01。

## 1. 它解决什么

`terminal`、`process` 与文件工具默认在宿主上执行。`terminal.backend: docker` 把命令放进一个长期运行、加固的容器，适合运行不可信代码或需要更强隔离的任务；文件工具仍通过 workspace bind mount 读写，因此 `PathGuard`、原子写和错误语义与 local 后端一致。

每个执行环境一个容器：

| 环境 | 生命周期 |
|---|---|
| standalone `shelton chat` / `serve` Runtime | 启动时创建，Runtime/Chat 关闭时 `docker rm -f` |
| 每个 cron run | 该次 run 创建，run 结束（成功、失败或取消）时删除 |
| 每个 subagent child | 该 child 创建，child 结束或取消时删除 |

容器名默认 `shelton-<16 hex>`，不暴露给模型；`Docker.ContainerName()` 仅用于诊断和集成测试。

## 2. 配置

```yaml
terminal:
  backend: docker
  timeout_seconds: 180
  max_output_chars: 50000
  env_passthrough: []       # host vars copied into docker exec, allowlist only
  docker:
    image: debian:bookworm-slim
    read_only_root: true
    network: none
```

要求：

- 宿主机有可用的 Docker CLI 与 daemon，且当前用户有权创建/删除容器。
- 镜像必须包含 `/bin/sh`；建议预先 `docker pull`（缺失时 `docker run` 可能尝试自动拉取，但受启动超时 60s 与网络限制）。启动失败会返回 `UNAVAILABLE`，不会回退到 local。
- workspace 以宿主绝对路径 bind mount 到容器内**同一路径**，因此容器内 `pwd`/绝对路径可直接交给文件工具。
- 默认以宿主 UID:GID 运行，避免在 workspace 中产生 root 属主文件；镜像中没有对应用户时仍可用数字 UID 运行。
- workspace 必须是项目目录：`/`、`/proc`、`/sys`、`/dev`、`/etc`、`/run`、`/boot`、`/usr`、`/bin`、`/sbin`、`/lib`、`/lib64`、`/var/lib/docker`、`/var/lib/containerd`（及系统级顶层目录）会被拒绝，避免把宿主系统状态或 Docker 数据目录挂进容器。检查同时针对配置路径与符号链接解析后的路径，macOS 的 `/etc`→`/private/etc`、`/var`→`/private/var` 别名也会被拦截。
- Windows 宿主暂不支持（宿主盘符不能直接作为 Linux 容器挂载目标），`New` 会拒绝。

## 3. 加固参数

`docker run` 固定包含：

```text
--init
--read-only
--cap-drop=ALL
--security-opt=no-new-privileges
--pids-limit=256
--network=none
--tmpfs /tmp:rw,noexec,nosuid,size=64m,mode=1777
--mount type=bind,source=<workspace>,target=<workspace>
--user <uid>:<gid>
```

- 根文件系统只读；只有 workspace 与 `/tmp` 可写。
- 默认无网络。需要联网时显式设置 `terminal.docker.network`，并自行评估 egress 风险。
- `read_only_root: false` 可显式关闭只读 root，但不建议用于不可信代码。
- `HOME=/tmp`、`TMPDIR=/tmp`、`PWD=<cwd>` 由容器本地提供；`env_passthrough` 之外不继承宿主环境。
- 白名单变量以 `--env NAME`（不带值）传给 `docker exec`，值由 docker CLI 从自身环境读取，避免密钥出现在进程 argv；容器内只看到白名单变量。

## 4. 命令与文件语义

- `terminal`/`process` 通过 `docker exec --workdir <cwd> [--env ...] <container> /bin/sh -c <command>` 执行。
- 文件工具（`read_file`、`write_file`、`patch`、`search_files`）在 bind mount 的**宿主侧**复用 `local.Local`。这不是逐文件 `docker exec cat/tee`，但容器内进程与文件工具看到的是同一 workspace 字节；这样可保持 `PathGuard`、`0600` 原子写、二进制检测、Go 正则和错误分类与 local 完全一致。
- 文件工具不能逃出 workspace；容器内根文件系统只读，workspace 是唯一持久可写目录。
- 命令超时、取消和 `process kill` 都有界；环境关闭时先停止进程管理器，再删除容器。

## 5. 审批与硬黑名单

容器后端把容器视为执行边界，因此跳过宿主的“危险命令需要审批”提示；但 `terminal` 在调用环境前仍执行硬黑名单：

- 硬黑名单命令即使 `approvals.mode=off` 或容器后端也返回 `COMMAND_BLOCKED`。
- cron/subagent 继续使用各自的无头审批策略；容器后端不会放宽其他安全策略。
- 审批不是沙箱；只有显式配置 `terminal.backend: docker` 才获得容器隔离。

## 6. 已知限制

- 本机验证时若没有 Docker，真实集成测试会 skip；必须用 fake Docker CLI 测试装配与参数。
- 后台进程句柄是宿主上的 `docker exec` 客户端。杀死客户端会让句柄结束并删除容器，但不保证立即向容器内进程发送信号；需要精确终止时应在命令内自行管理 PID/进程组。
- 容器崩溃或被 SIGKILL 的 Shelton 进程遗留时，容器不会被自动回收；启动时不会扫描清理旧容器。发布环境应在宿主层做容器清理（例如按标签/名称定期清理）。
- 未实现容器内 PTY、`process write`、镜像自动拉取、egress 代理与多容器编排。
- Windows 宿主不支持 Docker 后端；SSH 后端见 [docs/m3-ssh-backend.md](./m3-ssh-backend.md)。

## 7. 验证

```bash
# 单元/装配测试（无需 Docker）
go test ./internal/env/docker ./internal/app ./internal/config
go test -race -count=1 ./internal/env/docker ./internal/app

# 真实 Docker 集成测试；CLI/daemon/镜像缺失时自动 skip
go test -v ./internal/env/docker -run TestDockerEnvironmentIntegration
SHELTON_DOCKER_TEST_IMAGE=debian:bookworm-slim \
  go test -v ./internal/env/docker -run TestDockerEnvironmentIntegration

# 全量门禁
make check
```

集成测试覆盖：容器内 `pwd`、工具写入→容器读取、容器写入→宿主读取、绝对路径、越权路径拒绝、只读 root、`/tmp` 可写、`NoNewPrivs=1`、无 `eth0`、后台进程 kill、`Close` 后容器不存在且 workspace 数据保留。
