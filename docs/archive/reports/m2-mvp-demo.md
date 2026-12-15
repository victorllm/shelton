# M2 MVP Demo

M2 的 MVP 切割线是“常驻运行时 + 本地 API + 工具 + cron + gateway + 用量/审计/诊断”
可以在一台没有外部依赖的机器上重复演示。本文描述自动化 demo 和需要真实凭据的手工
补充检查。

## 1. 自动化 demo

入口：

```bash
make mvp-demo
# 等价于
bash scripts/mvp-demo.sh
# 等价于
go test ./cmd/shelton -run '^TestM2MVPDemo$' -count=1 -v -timeout 10m
```

测试代码：`cmd/shelton/m2_demo_test.go`。它构建并运行真实的 `shelton` 二进制，
不使用 mock 的 app 层；所有外部 HTTP 端点都是测试进程内的 loopback `httptest`
服务，因此不需要网络、真实 API key 或 Telegram token。

### 1.1 覆盖路径

| 步骤 | 行为 | 断言 |
|---|---|---|
| 启动 | `shelton serve --socket <tmp>/shelton.sock` | local API 健康检查通过 |
| webhook 启动 | `gateway.webhook` 监听随机回环端口 | `/healthz` 返回 `ok`，gateway check 为 `ok` |
| 工具轮次 | local API 提交 “write the MVP note” | 真实 provider 循环执行 `write_file`，`mvp-note.txt` 内容正确，最终 assistant 文本落盘 |
| cron | 同一会话提交 “schedule the demo cron” | `cronjob` 工具创建 `at` 一次性任务（now+3s）；常驻 scheduler 执行并把结果写入 `cron_runs` |
| webhook 入站 | 对 `/hooks/mvp` 发送 HMAC 签名的 JSON | HTTP 202 |
| webhook 出站 | 等待 gateway 回调 | 回调签名验证通过，`chat_id=mvp`，文本为 webhook 回复 |
| 健康 | 流量前后请求 Unix socket `/healthz` | 均为 `ok` |
| 优雅退出 | SIGINT `serve` | 退出码 0，WAL 完成 checkpoint |
| 用量 | `shelton usage --json` | ≥5 次模型调用，输入/输出 token 非零 |
| cron 历史 | `shelton cron runs mvp-cron` | 状态为 `success`，输出包含 `cron ok` |
| 诊断 | `shelton doctor --json` | 无 `error` 级检查 |
| 审计 | 读取 `logs/audit-*.jsonl` | 含 `session.start`、`turn.start`、`turn.end`、`tool.call`，工具调用含 `write_file` 与 `cronjob` |

### 1.2 需要的环境

- Go 1.25+，`CGO_ENABLED=0` 可构建（`buildE2EBinary` 会设置）。
- Linux/macOS（Unix socket 与信号）；Windows 上测试自动 skip。
- 若本机 `GOCACHE` 不可写，按 `CLAUDE.md` 第 4.3 节设置 `GOCACHE` 和 `PATH`。

测试使用 `t.TempDir()` 作为 `SHELTON_HOME`，不会读写真实 `~/.shelton`。

### 1.3 预期输出

```text
=== RUN   TestM2MVPDemo
--- PASS: TestM2MVPDemo (约 4.1s)
PASS
```

每一步失败都会打印对应断言（回调内容、退出码、usage/doctor JSON、审计缺失事件等），
便于定位是 gateway、cron 还是持久化问题。

## 2. 真实 provider 手工 demo

自动化 demo 使用脚本化 provider，目的是可重复、无密钥。验证真实模型时：

```bash
export SHELTON_HOME=/tmp/shelton-mvp
mkdir -p "$SHELTON_HOME"
cp config.example.yaml "$SHELTON_HOME/config.yaml"
printf 'MODEL_API_KEY=...\n' > "$SHELTON_HOME/.env"
chmod 600 "$SHELTON_HOME/.env"
# 编辑 config.yaml：agent.workspace、model.default、providers.*.api_key_env

go run ./cmd/shelton serve
go run ./cmd/shelton attach
```

在 attach 中依次验证：

1. 让 Agent 创建一个文件并读回（`write_file` / `read_file`）。
2. `/status` 查看当前 session 与运行状态。
3. `/new` 开新会话，确认历史隔离。
4. 让 Agent 调用 `cronjob create` 创建一个几分钟后的 `at` 任务，用
   `shelton cron runs <job>` 观察结果。
5. `/exit` 后重启 `serve`，`attach --session <key>` 确认会话恢复。

## 3. Telegram 手工清单

本仓库的自动化测试使用 fake Telegram Bot API，不在 CI 中访问真实 Telegram。发布前
需要一次性手工验证（凭据只放 profile `.env`，不要写入仓库）：

1. `.env` 设置 `TELEGRAM_BOT_TOKEN`；`config.yaml` 打开
   `gateway.enabled` 与 `gateway.telegram.enabled`。
2. `shelton serve`，用未授权账号私聊机器人，收到 8 位配对码且日志不包含该码。
3. `shelton pairing list` 确认 pending，`shelton pairing approve telegram <code>`。
4. 再发消息，确认流式回复最终以一条或多条消息送达；长回复分片且代码块不被截断。
5. 发 `/status`、`/stop`、`/new`、`/queue on` 后连续发两条消息，确认排队/中断语义。
6. 触发一个需要审批的命令，确认 Telegram 收到审批提示，`/deny` 后命令不执行。
7. 群组中默认只响应 @bot 与斜杠命令；未授权群组静默。
8. 发送图片/文件，确认附件写入 `.shelton/gateway-inbox` 且符号链接逃逸被拒绝。

详细配置见 `docs/m2-telegram-gateway.md`。

## 4. Webhook 手工 demo

自动化 demo 已经验证签名入站与签名回调。需要手工联调时：

1. `.env` 设置 ≥16 字节的 `WEBHOOK_SECRET`。
2. `config.yaml` 配置 `gateway.webhook.listen`、`routes[].callback_url`。
3. 调用方对 `timestamp + "\n" + request-uri + "\n" + body` 做 HMAC-SHA256，
   header 为 `X-Shelton-Timestamp` 与 `X-Shelton-Signature: sha256=<hex>`。
4. 只监听回环地址：HMAC 即凭证，路由绕过用户 allowlist/配对。

细节与状态码见 `docs/m2-webhook-gateway.md`。

## 5. 与 M2-10 验收的对应关系

| 验收项 | 证据 |
|---|---|
| 常驻运行 | 本 demo 的 `serve` 生命周期 + `TestM2ServeSoak` |
| Telegram 端到端 | Telegram adapter/delivery/router 测试 + 第 3 节手工清单 |
| cron 稳定 | demo 的真实 scheduler 一次性任务 + soak 的每分钟任务 |
| 子 Agent 并行不污染父上下文 | `internal/app/m2_gate_test.go` 的 `TestParallelSubagentsStayIsolatedFromParent` |
| `make check` | 见 `docs/m2-soak-report.md` 第 5 节 |

## 6. 限制

- 自动化 demo 不访问真实 provider 或 Telegram；它们分别由脚本化 provider 和 fake
  Bot API 测试覆盖。
- Windows 上 demo/soak 跳过：Unix socket、信号和 `/proc` 采样暂不支持。
- 手工 demo 不使用真实密钥时不具备模型质量/网络重试的代表性；故障注入见 soak 报告。
