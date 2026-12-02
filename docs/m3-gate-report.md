# M3 集成与门禁报告

本文记录 M3-09 的集成演示、测量结果、验收映射与发布前门禁。自动化入口不访问
真实模型、Telegram 或外部网络：provider 与 HTTP 技能源都是测试进程内的回环
`httptest` server。开发机没有 Docker CLI/daemon，因此容器演示使用 fake `docker`
CLI 验证加固参数与 `docker exec` 装配，真实容器隔离仍列为发布前门禁。

## 1. 结论

- 不可信任务在 Docker 后端中完成：`terminal` 经 `docker exec` 在 workspace 内写入
  文件，容器以只读根、`cap-drop=ALL`、`no-new-privileges`、PID 限制、无网络和
  宿主 UID 启动；随后 checkpoint 快照记录了该文件并可回滚删除。
- provider fallback 生效：主 provider 每次返回 429，实际回复全部由备份 provider
  提供；usage 的 `by_model` 只出现实际服务的模型。
- 缓存成本可观测：脚本化 provider 每次报告 1000 输入 / 800 缓存读 / 100 输出
  token；3 次调用记录 cache read 2400，估算成本 `$0.007020`，同 token 无缓存成本
  为 `$0.013500`，缓存场景低 48%。
- Dashboard 可访问且不泄漏密钥：`/dashboard/` 静态外壳无需 token；
  `/local/dashboard/` 数据 API 无 token 返回 401，带 bearer 返回会话/用量/配置，
  配置响应不含 provider API key。
- 技能导入可审计：官方目录技能安装成功并写入 lock/tree SHA256 与
  `install.started`/`install.completed`；回环地址导入在建立连接前被拒绝（服务端
  收到 0 个请求），CLI 退出码 1，审计写入 `install.rejected`。
- 压缩前后 token 可测量：40 条中间消息 + 20 条保护尾部、估算 20040 token 的历史，
  压缩计划后估算 7887 token，降低 60.6%。
- `make m3-gate` 在开发机通过；真实 Docker 集成与 72 小时 soak 一样属于发布前
  手工门禁（第 6 节）。

## 2. 入口

```bash
make m3-gate
# 等价
bash scripts/m3-gate.sh
```

脚本执行：

```text
go test ./cmd/shelton -run '^TestM3(GateDemo|CompactionTokenEstimate)$' -count=1 -v -timeout 15m
```

若 `docker` CLI 与 daemon 可用，再执行：

```text
go test ./internal/env/docker -run '^TestDockerEnvironmentIntegration$' -count=1 -v -timeout 10m
```

否则打印 `SKIPPED` 并提示在带 Docker 的主机上复跑。Docker 集成测试默认镜像为
`debian:bookworm-slim`，可用 `SHELTON_DOCKER_TEST_IMAGE` 覆盖。

## 3. 自动化门禁覆盖

实现位于 `cmd/shelton/m3_demo_test.go`。`TestM3GateDemo` 构建真实 `shelton`
二进制，使用临时 `SHELTON_HOME` 和临时 workspace，启动回环 TCP 的 `shelton
serve`，然后通过真实的 local API、Dashboard HTTP 接口、CLI 子进程和 SQLite/JSONL
落盘结果做断言。

| 门禁项 | 断言 |
|---|---|
| 容器启动/清理 | fake docker 日志含 `run -d --init --cap-drop=ALL --security-opt=no-new-privileges --pids-limit=256 --read-only --network none`、workspace bind mount、`--tmpfs /tmp`、`--user <uid>:<gid>`，且无 `--privileged`；`serve` 退出后含 `rm -f` |
| 不可信任务 | `terminal` 工具经 `exec --workdir <workspace>` 执行，workspace 中生成 `untrusted.txt` |
| provider fallback | 主 provider 收到请求且全部 429；备份 provider 收到全部调用，请求模型为重写后的 `stable-model` |
| 缓存/成本 | 每个模型调用 `prompt_tokens=1000`、`cached_tokens=800`、`completion_tokens=100`；usage 的 cache read、成本与实际服务模型匹配 |
| Dashboard | `/dashboard/` 200 无 token；`/local/dashboard/sessions` 无 token 401、有 token 200；`/local/dashboard/usage` 含缓存与成本；`/local/dashboard/config` 不含两个 provider key |
| 技能导入成功 | `skills install official/meta/skill-authoring --json` 退出 0，结果含 SHA256 与 `scan_clean=true`；lock 记录一致；`skills verify --json` 全部 OK |
| 技能导入拒绝 | `skills install http://127.0.0.1:<port>/SKILL.md` 退出 1，stderr 含 `private address`，回环 server 收到 0 个请求，hub 审计含 `install.rejected` |
| 全局审计 | 每日 JSONL 含 `session.start`、`turn.end`、`tool.call`（`terminal`），且不含 provider key |
| Checkpoint | `checkpoint list --json` 找到包含 `untrusted.txt` 的已关闭 terminal 快照；`checkpoint rollback --json` 的 `deleted` 包含该文件，回滚后文件消失 |
| 优雅退出 | `SIGINT` 后 `serve` 退出码 0 |

`TestM3CompactionTokenEstimate` 不调用模型：它构造 60 条交替消息（约 1440 字符/
条），用 `ctxmgr` 的确定性估算触发压缩，再比较 `PlanCompaction` 保护的尾部与
`DeterministicSummary` 得到的压缩后估算。

## 4. 已执行结果

环境：Linux/amd64，Go `go1.27.3`，4 vCPU，开发机；运行于 2026-12-02。

```text
$ bash scripts/m3-gate.sh
==> M3 integration demo (real binary, loopback providers, fake docker)
=== RUN   TestM3GateDemo
    m3_demo_test.go:252: M3 gate: primary_requests=3 backup_requests=3 usage_calls=3 cache_read=2400 cost=$0.007020 no_cache_cost=$0.013500
--- PASS: TestM3GateDemo (1.30s)
=== RUN   TestM3CompactionTokenEstimate
    m3_demo_test.go:290: M3 compaction: before=20040 after=7887 reduction=60.6% middle_messages=40 tail_messages=20 summary_tokens=1207
--- PASS: TestM3CompactionTokenEstimate (0.01s)
PASS
ok  	shelton/cmd/shelton	1.319s
==> M3 real Docker backend integration: SKIPPED (docker CLI/daemon unavailable)
```

### 4.1 容器后端与不可信任务

fake docker 日志中的启动命令（workspace 经测试临时目录替换为 `<workspace>`）：

```text
run -d --name shelton-<id> --init --cap-drop=ALL \
  --security-opt=no-new-privileges --pids-limit=256 \
  --workdir <workspace> \
  --mount type=bind,source=<workspace>,target=<workspace> \
  --tmpfs /tmp:rw,noexec,nosuid,size=64m,mode=1777 \
  --env HOME=/tmp --env TMPDIR=/tmp --read-only --user <uid>:<gid> \
  --network none --entrypoint /bin/sh debian:bookworm-slim \
  -c "trap 'exit 0' TERM INT; while :; do sleep 3600; done"
```

`terminal` 调用在该容器上以 `exec --workdir <workspace> ... /bin/sh -c` 执行，
命令写入的文件由 checkpoint 扫描发现。fake CLI 只验证 Shelton 发出的参数和调用
路径，不提供内核级隔离；真实隔离由第 6 节的 Docker 门禁验证。

### 4.2 Fallback、缓存与成本

3 次模型调用（工具轮、工具结果轮、第二轮对话）均先请求主 provider 并收到 429，
再切换到备份 provider；备份 provider 记录的请求模型均为 `stable-model`，
`usage --json` 的 `by_model` 只有 `stable-model`。

| 指标 | 有缓存（本次） | 无缓存（同 token 反事实） |
|---|---|---|
| 调用数 | 3 | 3 |
| 输入 token（含缓存读） | 3000 | 3000 |
| 缓存读 token | 2400 | 0 |
| 输出 token | 300 | 300 |
| 成本 | `$0.007020` | `$0.013500` |

单次成本：`(1000-800)×$3/M + 800×$0.30/M + 100×$15/M = $0.00234`；无缓存为
`1000×$3/M + 100×$15/M = $0.00450`。缓存读按更低单价计费，成本降低 48%。这里的
缓存命中由脚本化 provider 报告，验证的是 usage 解析、归一化和计费路径，不代表
真实供应商的缓存命中率。

### 4.3 Dashboard

- `/dashboard/`：无 token 返回 200，静态外壳公开无数据。
- `/local/dashboard/sessions`：无 token 返回 401；带 `Authorization: Bearer` 返回
  200 且为合法 JSON。
- `/local/dashboard/usage`：返回缓存读与成本字段。
- `/local/dashboard/config`：响应中不出现测试配置的两个 provider key。

浏览器端 token 只存 `sessionStorage`、CSP、同源与 `confirm` 保护由
`internal/dashboard` 的既有测试覆盖；本次门禁验证的是运行时装配、认证边界与
密钥脱敏。

### 4.4 技能导入安全

官方目录导入：

```text
skills install official/meta/skill-authoring --json
  name=skill-authoring
  sha256=2c77c9d4d258d58ddea12bad18d8917f7e3b38c41c04eab1e0d951d3a36b0b4c
  scan_clean=true
```

`skills/.hub/lock.json` 记录同名、同 SHA256、`scanner.clean=true` 与
`shelton-skill-scan-1`；`skills verify --json` 对所有记录返回 `ok=true`。审计日志
包含 `install.started` 与 `install.completed`（SHA256 一致）。

拒绝路径：

```text
skills install http://127.0.0.1:<port>/SKILL.md
  exit=1
  stderr: ... refusing to connect to private address 127.0.0.1 ...
```

回环 server 的请求计数为 0，说明默认 HTTP client 的地址守卫在 dial 前生效；
hub 审计写入 `install.rejected`（`code=unavailable`，source 为脱敏后的回环 URL，
reason 为脱敏截断的 `download failed`），没有产生新的 lock 记录。

### 4.5 Checkpoint / Rollback

terminal 工具执行前的快照为已关闭记录，`paths` 包含 `untrusted.txt`。回滚结果：

```text
checkpoint rollback --json <checkpoint-id>
  deleted=["untrusted.txt"]
```

回滚后 `<workspace>/untrusted.txt` 不存在；测试同时验证 `checkpoint list --json`
可按 workspace 过滤且不需要 profile 锁（`serve` 已停止后离线执行）。

### 4.6 压缩前后 token

| 指标 | 值 |
|---|---|
| 压缩前估算 | 20040 token |
| 压缩后估算（摘要 + 保护尾部） | 7887 token |
| 降低 | 60.6% |
| 中间消息 / 保护尾部 | 40 / 20 |
| 确定性摘要估算 | 1207 token |

估算规则为 ASCII 约 4 字符/token、非 ASCII 1 token/rune、每条消息 +4；这是
`ctxmgr` 的确定性预算，不是模型 tokenizer 的精确计数。压缩计划本身、子 session
切换、消息保留与 usage 校准由 `internal/agent` 既有测试覆盖。

## 5. 验收映射

| PLAN M3-09 验收标准 | 证据 |
|---|---|
| 不可信任务在容器中运行 | 4.1：加固参数、`docker exec`、workspace 文件与 checkpoint |
| 缓存/成本可观测 | 4.2：usage CLI 与 Dashboard 均返回 cache read 与成本 |
| 导入技能可审计 | 4.4：lock SHA256、verify、started/completed/rejected 审计与 SSRF 拒绝 |

补充验收：

- provider fallback 演示：4.2。
- Dashboard 演示：4.3。
- 压缩前后 token 对比：4.6。
- 性能：完整门禁测试约 1.3 秒（不含 Go 编译），无需外部服务；本轮未做大数据集
  checkpoint 或技能导入吞吐基准。

## 6. 限制与发布前门禁

1. **真实 Docker 容器隔离未在本机执行。** 开发机没有 Docker CLI/daemon，
   `TestDockerEnvironmentIntegration` 被 skip；fake CLI 只验证 Shelton 的参数与
   调用路径。发布前必须在装有 Docker 的主机执行 `bash scripts/m3-gate.sh`，确认
   容器测试通过，并人工验证容器内进程无法读取 workspace 之外的宿主文件、无网络、
   根文件系统只读。
2. **缓存/fallback 使用脚本化 provider。** 本报告验证 Shelton 的解析、计费与
   模型路由，不验证真实供应商的缓存命中率、429 行为或计费。真实 provider 的
   端到端验收需要 API key，未在本机执行。
3. **压缩只测 token 估算。** 未调用真实模型，也不评估摘要质量；真实长会话的压缩
   触发、子 session 切换与恢复由既有集成测试覆盖。
4. **Dashboard 未做浏览器人工验收。** 本次验证静态外壳、认证边界与数据/密钥；
   浏览器 CSP、同源写保护与页面交互由 `internal/dashboard` 测试覆盖，发布前仍
   建议在回环 TCP 模式下人工打开页面确认。
5. **技能拒绝原因在审计中为脱敏摘要。** `install.rejected` 记录
   `code=unavailable` 与 `reason=download failed`，具体 SSRF 原因仅在 CLI 错误中
   可见，避免把 URL/网络细节写入审计；lock 文件不会因拒绝而新增记录。
6. **容器文件工具仍走宿主 bind mount。** 这是 M3-01 的设计取舍：`PathGuard`、
   原子写和错误分类复用宿主实现；容器只隔离 `terminal`/`process` 命令。依赖
   bind mount 与容器权限边界，不防御恶意容器镜像本身。
7. **发布门禁沿用 M2-10 的 72 小时 soak 与真实 Telegram 手工清单。** 本次
   M3-09 未重复执行长稳与真实 gateway 流量。
