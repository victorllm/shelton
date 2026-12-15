# M4-04 性能、稳定性与崩溃恢复报告

> 执行日期：2026-12-02。基线提交 `60c1c52`（M4-03）加本任务的测试与
> harness。所有测量使用真实 `shelton` 二进制、临时 `SHELTON_HOME`、回环
> fake OpenAI-compatible provider；不访问真实模型、Telegram 或用户目录。

## 1. 环境

| 项目 | 值 |
|---|---|
| OS | Linux 6.8.0-138-generic |
| CPU | Intel Xeon Platinum 8255C，4 vCPU（`GOMAXPROCS=4`） |
| Go | 1.27.3 linux/amd64 |
| 构建 | `CGO_ENABLED=0`，`-trimpath -buildvcs=false` |
| 存储 | 本地 ext4，SQLite WAL |
| 命令 | `make m4-gate` |

## 2. 结果摘要

| 指标 | 目标 | 实测 | 结论 |
|---|---|---|---|
| 冷启动到 `/healthz` | < 300 ms | 42 ms | PASS |
| 空闲 RSS（serve，无 turn） | < 80 MB | 21.4 MiB | PASS |
| 100 个空闲会话 RSS | < 80 MB | 30.4 MiB | PASS |
| 100 个会话完成 100 轮 | — | 1.32 s | — |
| 8 个并行 terminal 调用 | 接近 1 个调用耗时 | 1.02 s（串行约 8 s） | PASS |
| SQLite 单条 append P95 | < 5 ms | 0.86 ms（P50 0.41 ms） | PASS |
| 60 s soak 失败数 | 0 | 0 / 120 turns | PASS |
| SIGKILL 后恢复 | 原 session/历史可读 | PASS | PASS |
| 磁盘写满（SQLITE_FULL） | 类型化错误、可恢复 | PASS | PASS |
| 数据库损坏 | fail closed、可恢复 | PASS | PASS |
| Provider 全挂 | 不拖垮运行时、可恢复 | PASS | PASS |
| Gateway 回调断网 | 不拖垮运行时、可恢复 | PASS | PASS |

## 3. 性能基线

### 3.1 启动与内存

`TestM4PerformanceBaseline` 记录从 `exec` 到首个 `/healthz` 成功的时间，并从
`/proc/<pid>/status` 读取 `VmRSS`；goroutine 数来自 `/healthz` 的 `runtime`
check。

| 场景 | 时间 / RSS | goroutines |
|---|---|---|
| 冷启动 | 42 ms | — |
| 空闲 | 21.4 MiB | 14 |
| 100 个空闲会话 | 30.4 MiB | 317 |
| 100 会话 + 一轮并行工具后 | 30.7 MiB | 323 |

100 个会话共增加约 9 MiB RSS；没有出现随 turn 数持续增长的迹象（102 次
provider 请求后 RSS 仍在 31 MiB 以内）。每个常驻 session key 约 3 个
goroutine（actor、watch、事件订阅），因此 100 个 key 后 goroutine 为 317。

### 3.2 工具并发

fake provider 在首轮返回 8 个 `terminal` 工具调用，每个执行 `sleep 1`；工具
结果返回后第二轮给出最终回答。整轮耗时 **1.02 s**，接近单个调用的 1 s，而
串行执行约需 8 s。结果按原始调用顺序落盘（已有回归测试覆盖）。

### 3.3 SQLite 写延迟

`TestM4SQLiteWriteLatency` 连续 append 200 条消息：

- P50：0.41 ms
- P95：0.86 ms
- 目标：P95 < 5 ms

### 3.4 搜索

fixture：100 个会话 × 10 条消息（共 1000 条，含英文与中文），每查询最多 20
条命中并带 1 条上下文。

| 查询路径 | 查询 | 耗时 | 分配 |
|---|---|---|---|
| FTS5 unicode61 | `database migration` | 5.23 ms/op | 152 KB/op |
| FTS5 trigram | `数据库迁移` | 5.71 ms/op | 152 KB/op |
| LIKE（短 CJK） | `迁移` | 0.29 ms/op | 62 KB/op |

搜索是交互式操作，5 ms 级延迟可接受；LIKE 在更大语料上会线性变慢。没有为
本任务引入新的索引或查询改写。

### 3.5 压缩

200 条交替消息（约 680 字符/条）：

| 操作 | 耗时 | 分配 |
|---|---|---|
| `EstimateMessages` | 157 µs/op | 0 allocs |
| `PlanCompaction`（保护 20 条） | 27 µs/op | 2 allocs，36 KB |

与 M3 门禁记录的 20040 → 7887 token（-60.6%）压缩效果一致；规划本身不是
瓶颈，实际开销在摘要模型调用。

### 3.6 Soak

`make m4-gate` 默认执行 60 s soak（2 workers、`every 1m` cron）：

| 指标 | 值 |
|---|---|
| Turns | 120 |
| 失败 | 0 |
| usage 调用 | 121 |
| cron run | 1，0 失败 |
| 最终 RSS | 24.6 MiB |
| 线程 | 10 |
| goroutines | 24 |
| FDs | 19 |
| WAL | 0 |

完整 72 小时 soak 仍是发布前门禁（`make soak SOAK_DURATION=72h`）。

## 4. 故障演练

| 故障 | 注入方式 | 观察 | 结论 |
|---|---|---|---|
| 崩溃 | 运行中 turn 后 `SIGKILL` | WAL 非空；重启后死 socket 被替换；原 session id/历史可读并标记 `interrupted`；并发启动被拒绝 | PASS |
| 磁盘满 | `PRAGMA max_page_count` 限制页数，触发 `SQLITE_FULL` | 写入返回 `store_error: database or disk is full`；放宽限制后写入成功；`quick_check` 通过 | PASS |
| 数据库损坏 | 覆盖 `state.db` 为垃圾字节 | `shelton doctor` 退出 1；`serve` 非 0 退出；`backup` 可恢复；恢复后 `doctor`/`chat` 正常；损坏文件不被自动改写 | PASS |
| Provider 全挂 | fake provider 返回 503 | turn 以 provider 错误结束，`/healthz` 非 error，进程存活；恢复后下一轮完成 | PASS |
| Gateway 回调断网 | 回调端口先关闭、后监听 | 入站 webhook 仍返回 202；serve 存活且健康；回调端恢复后签名回调送达 | PASS |

补充说明：

- `SIGKILL` 演练复用 `TestServeCrashRecoveryAfterKill9`。
- 磁盘满通过 SQLite 的 `max_page_count` 触发真实的 `SQLITE_FULL` 错误路径，
  没有挂载临时文件系统；artifacts/日志写失败的 best-effort 行为由现有单元
  测试覆盖。
- Provider 全挂场景没有启用 fallback；fallback 链行为由 M3 门禁覆盖。
- Gateway 断网演练覆盖 Webhook 出站回调。Telegram long polling 的端点不可
  配置，真实断网/限流仍需发布前用真实 Telegram 手工验收。

## 5. 修复与结论

本轮测量没有发现需要修改生产代码的性能问题；所有设计目标均满足。新增内容
仅为可重复的 benchmark 与故障演练：

- `internal/store/sqlite/m4_bench_test.go`：搜索/写延迟 benchmark、
  `SQLITE_FULL` 恢复、损坏数据库 fail-closed。
- `internal/ctxmgr/m4_bench_test.go`：token 估算与压缩规划 benchmark。
- `cmd/shelton/m4_gate_test.go`：真实二进制的启动/内存/100 会话/工具并发
  baseline，以及 provider、gateway、数据库故障演练。
- `scripts/m4-gate.sh` 与 `make m4-gate`：一键运行以上全部内容。

## 6. 已知限制

- **会话 actor 不淘汰（本报告测量时）**：本报告记录的是 M6-01 之前的测量，
  当时 `design.md` §23 的 LRU 128/45 分钟驱逐尚未实现。M6-01 已按 §27.6
  实现 LRU 软上限与空闲回收（受保护会话仍可短暂超过上限）；上述每 key 内存
  与 goroutine 数字仍可用于容量规划。100 会话验收目标本身通过。
- **搜索随语料增长**：1000 条消息时约 5 ms；更大数据库需要实测，短 CJK 查询
  走 LIKE 扫描。
- **故障注入范围**：磁盘满用 SQLite 页数限制模拟，不是真实磁盘 ENOSPC；
  Telegram 网络故障未自动演练；72h soak 与真实 Telegram 仍是发布门禁。
- **环境相关**：RSS/启动数字来自本机 4 vCPU Linux；容器、CI 共享机器和
  Windows 的绝对值会不同，趋势与正确性断言仍适用。

## 7. 复现

```bash
make m4-gate                              # 完整门禁，约 80-90 秒
M4_SOAK_DURATION=10m make m4-gate         # 加长 soak
go test ./internal/store/sqlite -run '^$' -bench '^BenchmarkM4' -benchmem
go test ./internal/ctxmgr -run '^$' -bench '^BenchmarkM4' -benchmem
SHELTON_M4_GATE=1 go test ./cmd/shelton -run '^TestM4' -v
```
