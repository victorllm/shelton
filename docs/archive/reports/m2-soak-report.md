# M2 Soak 报告与故障注入

本文记录 M2-10 的常驻稳定性验证方法、已执行结果、故障注入覆盖和已知问题。
结论先行：soak harness、自动化 MVP demo 与故障注入测试已落地；本开发环境执行了
10 分钟缩放 soak（3 个并发会话、每秒一轮、每 1 分钟 cron），未执行字面意义的 72
小时运行。72 小时是发布门禁步骤，命令与判定标准见第 2 节。

## 1. 结论

- SQLite、local API、session Actor、cron 与 `serve` 生命周期在缩放 soak 中无崩溃、
  无失败 turn；RSS、线程、goroutine、文件描述符与 WAL 无持续增长。
- 优雅 SIGTERM 后 WAL 完成 checkpoint（< 1 MiB），`usage` 与 `cron runs` 可离线读取。
- provider 429 与连接中断不会杀死常驻进程；失败 turn 以结构化错误结束，下一轮恢复。
- 并行子 Agent 的摘要按 `task_index` 进入父上下文，子会话 transcript 不泄漏到父历史。
- 72 小时 soak 尚未在本机执行；记录为发布前必须完成的门禁项（第 6 节）。

## 2. Soak harness

入口：

```bash
make soak                                  # 默认 10m，2 workers，5s 间隔
make soak SOAK_DURATION=72h SOAK_WORKERS=2 SOAK_INTERVAL=5s \
          SOAK_REPORT=/var/tmp/shelton-soak-72h.json
# 等价
bash scripts/soak.sh
```

实现：`cmd/shelton/m2_soak_test.go`（`TestM2ServeSoak`）。测试构建真实 `shelton`
二进制，以临时 `SHELTON_HOME` 启动 `shelton serve`，并创建一个脚本化
OpenAI-compatible provider。每个 worker 持有独立的 local API session key，循环
提交消息并等待 `turn.finished`；同时预置一个 `every 1m` 的 cron 任务。

| 环境变量 | 默认（脚本） | 说明 |
|---|---|---|
| `SHELTON_SOAK_DURATION` | `72h` | 总运行时间；测试要求 ≥10s |
| `SHELTON_SOAK_INTERVAL` | `5s` | 单个 worker 两轮之间的间隔 |
| `SHELTON_SOAK_WORKERS` | `2` | 并发 local API 会话数，1–16 |
| `SHELTON_SOAK_REPORT` | 时间戳 JSON | 采样与汇总报告路径 |
| `SOAK_TIMEOUT`（脚本） | `100h` | `go test` 超时 |

每次采样（≥1s，最长 30s 一次）记录：

- `/proc/<pid>/status` 的 `VmRSS` 与 `Threads`；
- `/proc/<pid>/fd` 数量；
- `/healthz` 的总体状态与 `runtime` check 的 goroutine gauge；
- SQLite 主库与 `-wal` 文件大小；
- 已完成的 turn 数与失败数。

通过条件（任一失败即测试失败）：

1. 没有失败 turn，且至少有 1 个完成 turn；
2. 所有采样的 `/healthz` 为 `ok`；
3. 预热后的 baseline 到最终采样：线程、FD 增长 ≤32，goroutine 增长 ≤64，RSS
   增长 ≤256 MiB（≥6h 的运行放宽到 512 MiB）；
4. 每 turn 数据库增长 <256 KiB；
5. SIGTERM 退出码为 0，退出后 WAL ≤1 MiB；
6. `usage --json` 的调用数 ≥ 完成 turn 数，token 非零；
7. `cron runs` 无 `error`/`timeout`/`interrupted`/`missed`/`skipped_overlap`；运行
   ≥2 分钟时至少有一次 run。

注意：soak 只驱动 local API 对话与 cron，不驱动 Telegram/Webhook。gateway 投递由
adapter/delivery 测试和 `TestM2MVPDemo` 的 webhook 路径覆盖。

## 3. 已执行结果

环境：Linux/amd64，Go `go1.27.3`，4 vCPU / 7.5 GiB（开发机，未隔离）。

### 3.1 10 分钟缩放 soak

参数：duration `10m`，workers `3`，interval `1s`，cron `every 1m`；开始于
2026-11-29T11:32:06+08:00。完整 JSON 报告未提交（测试使用临时目录）；关键数据：

| 指标 | 结果 |
|---|---|
| 完成 turn | `1783` |
| 失败 turn | `0` |
| 模型调用（usage） | `1793` |
| cron run / 失败 | `10` / `0` |
| 采样数 | `20` |
| 最终 DB / WAL | `2.1 MiB` / `0 B`（退出后 checkpoint） |
| 最终 RSS / threads / goroutines / FDs | `27.1 MiB` / `11` / `23` / `17` |
| 所有采样 health | `20/20 ok` |
| SIGTERM 退出 | `0`（PASS，601.09s） |

资源趋势：预热 150s 到结束，RSS 24.6→27.1 MiB（+2.5 MiB），线程 10→11，
goroutine 32→23（结束时 worker SSE 连接已关闭，数值回落），FD 22→17；DB
0.71→2.06 MiB（+1.35 MiB / 1335 turns，约 1.0 KiB/turn）；运行中 WAL 约
4.27 MiB，SIGTERM 后 checkpoint 为 0。所有 20 个采样 `health=ok`，无失败 turn。

### 3.2 15 秒冒烟

首次接入 harness 时用 `SHELTON_SOAK_DURATION=15s SHELTON_SOAK_WORKERS=2` 验证，
30 个 turn、0 失败、WAL 在退出后为 0；用于证明 harness 自身可用。该次运行早于
goroutine gauge 的加入，因此不用于最终结论。

## 4. 故障注入

| 故障 | 测试 | 观察 |
|---|---|---|
| provider HTTP 429 | `internal/app.TestRuntimeRecoversFromProviderRateLimitAndNetworkLoss` | turn 以 `failed` + `RATE_LIMITED` 结束；`/healthz` 仍为 `ok`；下一轮成功 |
| provider 连接中断 | 同上 + `internal/provider/openai_chat.TestStreamTransportDropIsUnavailableNotCanceled` | 归类为可重试 `UNAVAILABLE` 而不是 caller canceled；修复了分类前取消 request context 的 bug |
| kill -9 | `cmd/shelton.TestServeCrashRecoveryAfterKill9` | 崩溃后锁释放、WAL 非空、死 socket 可替换、同 session 历史可读 |
| Telegram 429/重试 | `internal/gateway.TestDeliveryRetriesWithBackoff`、`TestDeliveryHonorsRetryAfter` | `Retry-After` 与指数退避有界重试；分片/降级不重复正文 |
| 磁盘满/不可写 | `internal/app.TestAuditWriteFailureIsBestEffort`、doctor 磁盘阈值注入、artifact 写入失败测试 | 审计 DB 行保留、JSONL best-effort warn；doctor 在阈值下方报 `error`；artifact 失败退化为截断 |
| 审批超时 | 审批 Broker 测试 | 超时默认拒绝，硬黑名单始终拒绝 |

Telegram 的端到端验收仍需要在发布前用真实 Bot API 手工执行，清单见
`docs/m2-mvp-demo.md` 第 3 节。

## 5. 质量门禁

- `make check`（fmt-check + vet + test + test-race + `CGO_ENABLED=0` build）：exit 0。
- 未缓存 `go test ./... -count=1`：全部包通过。
- 未缓存 `go test -race ./... -count=1`：全部包通过（`cmd/shelton` 与
  `internal/app` 的 demo/故障注入测试在 race 下通过；`TestM2ServeSoak` 未设置
  `SHELTON_SOAK_DURATION` 时 skip，单独结果见 3.1）。
- `make mvp-demo`：`TestM2MVPDemo` PASS（4.06s）。
- 本报告 soak 命令：`TestM2ServeSoak` PASS（601.09s，1783 turns，0 失败）。
- `go run ./cmd/shelton config check --home <tmp> --config config.example.yaml`：exit 0。

五平台交叉编译（`CGO_ENABLED=0`）：linux/amd64、linux/arm64、darwin/amd64、
darwin/arm64、windows/amd64。结果：全部成功（5/5）。

## 6. 已知问题与限制

1. **72h soak 未在本会话执行**：本开发环境只执行 10 分钟缩放运行。发布前必须在
   长稳机器上运行 `make soak SOAK_DURATION=72h SOAK_REPORT=...` 并保存 JSON；任何
   通过条件失败都阻断 MVP 发布。按默认 2 workers/5s 估算约 10.4 万 turn，请预留
   ≥10 GB 磁盘与稳定电源/网络（provider 为本地脚本，不需要外网）。
2. **真实 Telegram 未接入本次自动化**：CI 使用 fake Bot API；`TestM2MVPDemo` 覆盖
   webhook，但不覆盖 Telegram 长轮询、真实媒体与配对 UI。发布前执行手工清单。
3. **无 `/metrics`**：soak 通过 `/proc`、`/healthz` 与文件大小采样；Prometheus 指标
   与预算预警仍属后续任务（M2-09 已记录）。
4. **goroutine gauge 是采样值**：`/healthz` 的 `runtime` check 只暴露当前数量，不含
   历史峰值；soak 在 worker 停止后取最终采样，能发现持续增长但不能定位泄漏点。
   goroutine 数包含活跃 SSE/local API 连接，连接数变化会带来正常波动。
5. **Linux-only 进程指标**：RSS/线程/FD 依赖 `/proc`；macOS 上这些字段为 0、相应
   增长断言跳过，但 goroutine、DB/WAL、`/healthz` 与 turn/cron 断言仍执行。
6. **soak 不覆盖 gateway 流量**：Webhook/Telegram 的并发投递、分片和重试由单元/
   adapter 测试覆盖，未纳入常驻 soak。
7. **审计 JSONL 不自动轮转**：72h 运行会持续追加每日文件；长期部署需外部轮转
   （M2-09 已知限制）。
8. **cron 最小周期 1 分钟**：soak 的 cron 负载是一分钟一次，不能代表亚分钟调度。
9. **Windows**：soak 与 demo 使用 Unix socket、信号和 `/proc`，在 Windows 上 skip；
   Windows 的常驻稳定性需要在目标平台单独验证（TCP 监听可用）。

## 7. M2 验收映射

| 验收项 | 当前证据 | 状态 |
|---|---|---|
| 7×24 常驻无崩溃/泄漏 | 10m soak + 资源趋势断言 + kill -9 恢复 | 缩放验证通过；72h 待发布前执行 |
| Telegram 端到端可用 | Telegram adapter/router/delivery 测试 + 手工清单 | 自动化部分通过；真实 Bot 手工待执行 |
| cron 连续运行稳定 | 10m soak 每分钟 run + cron 引擎/恢复测试 | 通过 |
| 子 Agent 并行不污染父上下文 | `TestParallelSubagentsStayIsolatedFromParent` | 通过 |
| `make check` 全绿 | 第 5 节 | 通过（`make check` exit 0） |
