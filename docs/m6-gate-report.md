# M6 / v1.2 集成门禁报告

> 执行日期：2026-12-03 · 平台：Linux x86_64 · Go 1.27.3
> 状态：v1.2.0 已发布；发布后 Windows 冒烟暴露 SQLite URI 启动缺陷，由
> v1.2.1 修复。真实平台/长稳人工门禁仍待发布日执行。

本报告记录 M6-06 的自动化集成 demo、零迁移与 v1.1 互开验证、安全/回归语料
与质量门禁结果。所有测试使用临时 `SHELTON_HOME`、临时 workspace、fake
provider 与私有 Unix socket，不访问真实模型、Telegram、SSH 或用户目录。

## 1. 集成 demo

入口：

```bash
make m6-gate
# 等价于 scripts/m6-gate.sh；核心用例为
go test ./cmd/shelton -run '^TestM6GateDemo$' -count=1 -v -timeout 20m
```

`TestM6GateDemo` 构建真实 `shelton` 二进制，启动一个 `serve`（Unix socket、
`gateway.control_plane.enabled=true`、`server.session_cache_size=2`），用脚本化
OpenAI-compatible SSE provider 驱动全部 v1.2 入口。单次运行约 1.3 秒。

| 场景 | 断言 |
|---|---|
| Local API / Web chat | `/local/health` 广告 `control_plane` 且 `workspace` 等于解析后的 workspace；先订阅 SSE 再经 `POST /commands` 提交 `hello from the web shell`；只产生 1 次 provider 请求（`message` 结果不重复 POST `/messages`）；历史可从 `/messages` 读回 |
| Gateway 事件游标 | 经 Unix socket 直接 GET `/local/gateway/events`：200、非空、每条投影的键严格属于 `seq/event_id/type/channel/session_key/summary/created_at`，`oldest<=latest`、cursor 前缀 `evt_`；`localapi.Client.GatewayEvents` 返回非空页 |
| ACP 初始化与安全 | `initialize` 成功；`session/new` 拒绝相对 `cwd`、workspace 外目录与非空 `mcpServers`；`session/prompt` 拒绝 image block；`sessionId=acp_*` 且 key `acp:local:*` |
| ACP 多轮与 LRU | 第 1 轮 `end_turn`；用新 key 触发至少 2 次容量驱逐，`/healthz` 的 runtime 检查为 `sessions 2/2`；第 2 轮在同一 ACP 会话上重开 actor，provider 请求仍包含第 1 轮的 user/assistant 历史 |
| ACP 工具与审批 | 脚本返回 `terminal` 工具调用 `chmod 700 .`；ACP 发出 `session/request_permission`（sessionId 匹配、含 once/session/reject 选项），回复 `allow_once` 后工具完成，assistant 文本为 `tool-done`，provider 工具调用计数为 1 |
| ACP 取消 | 慢响应先流式发出 `working-`；编辑器发送 `session/cancel`，prompt 返回 `cancelled`，provider 观察到请求上下文取消（证明 turn 被真正中止，而非仅前端停止） |
| 退出与泄漏 | ACP `shutdown` 后 `serve` SIGTERM 退出码 0；ACP stderr 不含 prompt 或 API key；provider 未收到任何未授权请求 |

## 2. 零迁移与 v1.1 互开

| 检查 | 结果 |
|---|---|
| `sqlite.LatestSchemaVersion()` | `5`（v1.2 未新增迁移） |
| `shelton doctor --json` | 退出 0、无 error；migrations 检查报告 `schema 5 is current` |
| `shelton backup --json` | 退出 0；备份 manifest `schema_version=5` |
| `shelton restore --yes --json` | 退出 0；恢复后 `schema_version=5` |
| 恢复后 `session search` | 能找到 ACP 第 1 轮 prompt，历史未丢 |
| 恢复后 `doctor` | 退出 0 |
| v1.1 二进制互开（`TestM6VersionInterop`） | 当前二进制创建 profile 并完成 `chat -q`；v1.1.0 二进制的 `doctor` 报告 schema 5 且无 error，`session search` 找到该消息 |

`make m6-gate` 在有本地 `v1.1.0` tag 时用 `git archive` 构建 v1.1 二进制并运行
互开用例；没有 tag 时显式输出 `SKIPPED`，不伪造通过。

互开 profile 使用 v1.1 兼容配置（不含 `server.session_cache_size` 与
`server.session_idle_timeout_seconds`）。v1.1 使用严格 YAML 解码，应用回滚时
需先移除 v1.2 专属键；数据库本身无需降级。

## 3. 回归、安全与质量门禁

| 检查 | 命令 | 结果 |
|---|---|---|
| 质量门禁 | `make check` | 通过（fmt-check/vet/test/test-race/build） |
| 未缓存全量 race | `go test -race -count=1 ./...` | 通过；`cmd/shelton` 22.8s、`internal/app` 89.0s、`internal/store/sqlite` 25.8s，全部包 `ok` |
| M6 集成 demo | `make m6-gate` | PASS：`TestM6GateDemo` 1.27s，`TestM6VersionInterop` 1.06s |
| 15 秒 soak | `SOAK_DURATION=15s SOAK_INTERVAL=500ms SOAK_WORKERS=2 bash scripts/soak.sh` | PASS：60 turns、0 失败、usage 60、WAL 0、DB 376 KiB |
| Gateway 安全语料 | `go test ./internal/gateway -run TestM5Security -count=1` | PASS：伪造 principal、重放、跨 session 审批、队列洪水、附件逃逸、outbox 泄漏、恶意 Channel |
| ACP 安全/契约 | `go test ./internal/acp ./internal/localapi ./internal/dashboard -run 'TestSessionNew\|TestPromptValidation\|TestPromptIgnoresForeign\|TestPromptApprovalBridge\|TestPromptBusy\|TestPromptCancelNotification\|TestPromptEOFDeniesPendingApproval\|TestChatShellUsesSafeRenderingAndLocalEndpoints\|TestWebChatFlowFeatureAndDegradedPaths\|TestServerAuthSubmitAndErrorMapping\|TestGatewayEventsCursorEndpoint'` | PASS |
| LRU/游标/回滚 | `go test ./internal/app -run 'TestRuntimeSessionCache\|TestLocalGatewayEvents\|TestControlPlaneApprovalProjection\|TestControlPlaneRollbackPreservesPersistedState'` | PASS：容量/重开历史、idle、订阅保护、软上限、运行中/排队、待审批、未完成子 Agent、并发驱逐、游标、审批投影与回滚 |
| Windows 路径回归 | `go test ./internal/config -run TestExampleConfigLoadsWithWindowsStyleHome` | PASS（`make check` 内） |
| Markdown 链接/围栏 | 本地脚本扫描 58 个 Markdown 文件 | 0 错误 |

`TestM6GateDemo` 覆盖 ACP 多轮、工具审批、取消、Web chat、事件游标、LRU
驱逐/重开与零迁移；CLI/attach/Telegram/Webhook/cron/subagent 的回归由各自包内
既有测试与全量 race 覆盖，未发现行为变化。

## 4. 门禁期间修复

两处均为测试/夹具问题，未修改生产代码：

1. **ACP fake API 的 SSE 单通道竞争**：`internal/acp` 的 fake Local API 对同一
   key 使用单个共享 channel，上一个 prompt 关闭的 SSE 处理器可能抢走下一个
   prompt 的事件，导致全量 `-race` 下 `TestPromptWithoutControlPlane` 偶发
   `updates=[]`。改为每个 SSE 连接独立 buffer 的 fan-out；`closeEvents` 关闭
   当前全部订阅。修复后该用例 `-race -count=50` 与整包 `-count=10` 通过。
2. **`turn.finished` 与 actor idle 的可见顺序**：事件可能先于 actor 状态回到
   idle 到达 ACP 编辑器。按 §27.3.4，客户端应等待 idle；demo 在每个后续 prompt
   前轮询 `/local/sessions/{key}` 直到 `state=idle`。`docs/acp.md` 已补充该
   语义。demo 在 `-race -count=5` 下稳定通过。

## 5. 已知限制与发布日门禁

- 本报告只代表 Linux 本机；真实 Docker/SSH、macOS/Windows/WSL、干净 VM、
  真实 systemd reboot、真实 Telegram/Webhook、72h soak 与离机加密备份未执行。
- `Release smoke (windows-latest)` 已是 CI 必过项，但本机无法运行 Windows
  runner；实际通过需下一次 CI 确认。
- ACP 仅文本与单一 workspace；Web chat 仅纯文本/100 条历史/单 key；事件游标
  是观测投影，不是聊天重放或 local ack/replay。
- v1.1 应用回滚需移除 v1.2 专属配置键（严格 YAML 解码）；数据库仍为 v5，可
  直接互开。

未发现 P0。v1.2.0 已发布，Windows 启动缺陷由 v1.2.1 修复；仍有一些真实
平台/长稳人工门禁，需按
[v1.2-release-checklist.md](./v1.2-release-checklist.md) 完成。
