# M2-09 用量、成本、审计与 doctor

本文说明 Shelton M2-09 的可观测性闭环：逐次调用的用量与成本记录、`shelton usage`、
JSONL + SQLite 审计、`/healthz` 健康检查，以及 `shelton doctor` 离线诊断。

## 1. 能力概览

- 每次模型调用（包括压缩摘要调用）写入一行 `usage_events`，同事务更新 `sessions`
  聚合；token 与成本逐次可查。
- 成本由 `config.yaml` 的 `model.pricing` 估算，按 model spec 匹配；未配置价格的
  模型仍记录 token，成本为 0。
- `shelton usage` 以只读方式聚合用量，可在 `shelton serve` 运行时执行。
- 工具调用与审批同时写入 SQLite（`tool_audit`、`approvals`）和每日 JSONL 审计
  （`logs/audit-YYYY-MM-DD.jsonl`）；参数与命令只保存脱敏、截断摘要。
- `/healthz` 返回运行时、数据库、profile 锁、gateway、cron 状态；不需要 token。
- v1.3 起 `GET /local/metrics` 以 Prometheus 文本导出运行时、session LRU、
  turn/预算、gateway 队列/渠道/限流与 cron 计数；Bearer 认证、只读、5 秒超时。
- `shelton doctor` 检查配置、权限、数据库完整性、迁移、锁、磁盘、托管数据容量和
  可选 provider 连通性；不启动运行时。

## 2. `shelton usage`

```bash
shelton usage
shelton usage --today
shelton usage --session sess-abc123
shelton usage --model claude-sonnet-4.6
shelton usage --since 2026-11-01 --until 2026-12-01
shelton usage --json > usage.json
shelton usage help
```

参数：

| 参数 | 说明 |
|---|---|
| `--today` | 只统计今天 00:00 UTC 之后的事件；不能与 `--since` 同用 |
| `--session ID` | 只统计一个 session 段（压缩后子段需单独指定） |
| `--model NAME` | 只统计一个模型 id |
| `--since TIME` | 下界（含）：RFC3339、`YYYY-MM-DD` 或 Unix 秒 |
| `--until TIME` | 上界（不含），格式同上，必须晚于 `--since` |
| `--json` | 输出完整 `model.UsageSummary` JSON |
| `--home` / `--profile` / `--config` | 选择 profile 与配置文件 |

文本输出包含总调用数、各类 token、估算成本，以及按模型、按 UTC 日期的分组表。
`--json` 输出同样的聚合结构，便于脚本处理。

退出码：`0` 成功（含无记录），`1` 运行/配置/数据库错误，`2` 参数错误。

数据库不存在时返回退出码 1，并提示 `state.db does not exist`；先运行一次
`shelton chat`/`shelton serve` 或 `shelton doctor` 查看配置。

## 3. 定价配置

在 profile `config.yaml` 中按 model spec 配置每百万 token 的价格（USD）：

```yaml
model:
  default: openrouter/anthropic/claude-sonnet-4.6
  pricing:
    openrouter/anthropic/claude-sonnet-4.6:
      input_per_million: 3
      output_per_million: 15
      cache_read_per_million: 0.30
      cache_write_per_million: 3.75
```

规则：

- key 必须与 `model.default`、`fallbacks`、`auxiliary.*.model` 或 provider 请求里使用的
  model spec 一致；`factory` 启动时解析并注册到 router，未知 spec 会报配置错误。
- provider 返回的 input token 总数已包含缓存 token，因此可计费 input =
  `input - cache_read - cache_write`（不小于 0）；缓存读写按各自费率计费，避免重复计费。
- 成本是估算值，按 micro-dollar（6 位小数）取舍；provider 账单仍是最终依据。
- 成本在调用时写入 `usage_events`，之后修改 `model.pricing` 只影响新调用，不会重算历史。
- 未配置价格的模型成本为 0，但 token 仍会计入聚合。

每次模型调用记录 provider、model、input/output/cache read/cache write/reasoning
tokens、成本、延迟和 UTC 时间。压缩摘要调用同样记录，因此 `usage` 总量与 provider
请求次数一致。

## 4. 审计

### 4.1 JSONL

审计日志路径由 `logging.audit_file` 决定：默认 `${SHELTON_HOME}/logs/audit.jsonl`，
实际写入同一目录下 `<前缀>-YYYY-MM-DD.jsonl`（默认即
`<profile>/logs/audit-YYYY-MM-DD.jsonl`）：

- 目录 `0700`，文件 `0600`；按事件时间（UTC）分日，追加写。
- 每行一个 JSON 对象，字段包括 `time`、`type`、`session_id`、`conversation_id`、
  `turn_id`、`tool_call_id`、`tool_name`、`approval_id`、`decision`、`status`、
  `job_id`、`platform`、`duration_ms`、`detail`。
- 审计属于管理输出：这里的 `session_id` 是内部 session 段 id，`conversation_id`
  是内部 conversation id；公共 Local API/SSE/Dashboard/ACP 响应使用稳定
  `session_id` 且不包含内部 conversation/segment 字段。完整可见性分级见
  [architecture-contracts.md](./architecture-contracts.md)。
- `detail` 会再次脱敏并截至 2000 rune；命令/参数原文不会写入。
- 写入是 best-effort：失败只记 warn，不阻塞 turn；磁盘满时可能丢失审计行，需通过
  监控日志或 doctor 的磁盘检查发现。
- v1.3 起 `serve`/`chat` 在启动后与每天按 `logging.audit_retention_days`
  （默认 30）清理早于窗口的历史每日文件；只匹配 `<前缀>-YYYY-MM-DD.jsonl`，
  当天文件与目录中其他文件永不删除。清理结果写 `retention.prune` 审计事件
  （仅计数，不含路径）。

事件类型：

| type | 来源 |
|---|---|
| `session.start` | 新 session 段创建（含压缩子段与恢复段） |
| `turn.start` / `turn.end` | 每轮开始/结束；`turn.end` 的 detail 含 token 与成本 |
| `tool.call` | 每次工具调用（含状态、耗时、关联审批 id） |
| `approval.request` / `approval.decision` | 审批请求与最终决定（含 risk/reasons） |
| `context.compressed` | 上下文压缩 |
| `session.error` | 会话错误（含 error_code） |
| `cron.run.start` / `cron.run.end` | cron 执行 |
| `subagent.completed` | 子 Agent 批次完成 |
| `gateway.denied` | gateway 授权拒绝（不含消息正文） |
| `retention.prune` | artifacts/审计/cron run 清理（仅计数；无删除时不写） |

### 4.2 SQLite

- `tool_audit`：每个执行的工具调用一行，保存 `session_id`、`turn_id`、
  `tool_call_id`、`tool_name`、脱敏参数摘要、结果摘要、状态、耗时与时间；可据此
  把 turn → tool call 串起来。`approval_id` 字段保留给能提供审批 id 的调用方。
- `approvals`：请求时插入 pending 行（含调用方提供的 turn/tool call），决定后用
  同一 id upsert，保存 command 摘要、risk、decision、created_at/resolved_at。
  当前 shell/MCP 工具审批至少带 `tool_call_id`（`turn_id` 通常为空），可与
  `tool_audit` 按 `tool_call_id` 关联。
- 审计写入不改变工具执行结果；数据库或磁盘错误只产生 warn 日志。

## 5. `/healthz`

`GET /healthz` 不需要认证，用于本地探针或 systemd/容器健康检查：

```bash
curl --unix-socket ~/.shelton/run/shelton.sock http://localhost/healthz
# TCP 模式（假设 --listen tcp://127.0.0.1:8788；healthz 不需 bearer token）
curl http://127.0.0.1:8788/healthz
```

响应示例：

```json
{
  "status": "ok",
  "version": "0.1.0",
  "checks": [
    {"name": "database", "status": "ok", "detail": "schema version 4"},
    {"name": "profile_lock", "status": "ok", "detail": "held"},
    {"name": "gateway", "status": "disabled", "detail": "no adapters enabled"},
    {"name": "cron", "status": "ok", "detail": "scheduler running"}
  ]
}
```

状态语义：

- 单检查：`ok`、`degraded`、`error`、`disabled`。
- 总体：取最严重项；`disabled` 不影响总体状态。
- HTTP 状态：仅总体为 `error` 时返回 `503`；`degraded` 仍返回 `200`，便于探针区分
  “可服务但需关注”。
- 检查内容：数据库 ping 与 schema 版本、profile 锁是否持有、gateway 适配器数量、
  cron scheduler 是否运行。响应不包含 profile 路径或凭据。

超时为 3 秒，避免数据库卡死拖住探针。

## 6. `/local/metrics`

v1.3 起 Local API 提供 Prometheus 文本格式的只读指标端点。它使用与其余
`/local/*` 端点相同的 Bearer 认证（复用 `GET /local/metrics`，TCP token 或
Unix socket）：

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8788/local/metrics
```

响应 `Content-Type: text/plain; version=0.0.4; charset=utf-8`，手写 exposition，
不引入第三方依赖。每次抓取最多 5 秒，只读：不创建 session、不触发 turn、不写
数据库。端点只做聚合查询，指标标签只含固定枚举、渠道名与 build 信息，不含
session key/id、conversation id、principal id、chat id、消息正文或模型名。

冻结指标集：

| 指标 | 类型 | 标签 | 说明 |
|---|---|---|---|
| `shelton_build_info` | gauge | `version`,`commit` | 恒为 1 |
| `shelton_uptime_seconds` | gauge | — | 进程运行秒数 |
| `shelton_sessions_active` | gauge | — | 常驻 session actor 数 |
| `shelton_sessions_over_cap` | gauge | — | 超过 LRU 软上限的数量 |
| `shelton_sessions_evictions_total` | counter | — | LRU 驱逐次数 |
| `shelton_turns_total` | counter | `status` | `completed`/`canceled`/`budget_exceeded`/`failed`/`unknown` |
| `shelton_budget_warnings_total` | counter | — | 80% 预算警告次数 |
| `shelton_budget_exceeded_total` | counter | — | 预算终止次数 |
| `shelton_gateway_inbox_messages` | gauge | `status` | 持久 inbox 按状态计数 |
| `shelton_gateway_outbox_messages` | gauge | `status` | 持久 outbox 按状态计数 |
| `shelton_gateway_oldest_pending_seconds` | gauge | `queue` | 最老非终态行的年龄 |
| `shelton_gateway_channels` | gauge | `channel`,`healthy` | 已启用渠道健康，恒为 1 |
| `shelton_gateway_rate_limited_total` | counter | — | 被入站限流拒绝的消息数 |
| `shelton_cron_jobs` | gauge | `state` | `active`/`paused` |
| `shelton_metrics_collect_errors_total` | counter | `source` | `runtime`/`inbox`/`outbox`/`channels`/`cron` |

降级语义：

- `gateway.control_plane.enabled=false` 时不输出任何 `shelton_gateway_*` 指标，
  也不在 collect-errors 中列出 gateway 来源；`cron.enabled=false` 时同理省略
  `shelton_cron_jobs`。
- 单个数据源失败（例如 SQLite 查询错误）只跳过该分组，并递增
  `shelton_metrics_collect_errors_total{source="..."}`；抓取仍返回 200，使
  Prometheus 能区分“进程在但数据源坏了”和“进程不在”。
- 认证失败返回 401，未装配指标（例如测试或旧构造方式）返回 404。
- 计数器是进程内值，重启后清零；`shelton_turns_*` 只统计常驻 Runtime 的
  session turn，cron/subagent 的预算计数进入共享 budget 计数器，但它们的 turn
  状态不进入 `shelton_turns_total`。

## 7. Gateway 事件游标 (`GET /local/gateway/events`)

控制面开启时（`gateway.control_plane.enabled=true`），Local API 提供一个只读的
`gateway_events` 观测游标，用于运维脚本或客户端追赶事件投影：

```bash
curl -H "Authorization: Bearer $(cat ~/.shelton/run/api.token)" \
  "http://127.0.0.1:8788/local/gateway/events?session=gw:telegram:private:123&limit=100"
```

参数：

| 参数 | 规则 |
|---|---|
| `session` | 必填，必须通过 `session.ValidateKey`（至少两段，`[A-Za-z0-9._-]+`） |
| `cursor` | 可选，`evt_<seq>`；省略表示从最老保留事件开始 |
| `limit` | 可选，1–1000，默认 100 |

响应：

```json
{
  "events": [
    {"seq": 4, "event_id": "gwe_...", "type": "gateway.inbound",
     "channel": "telegram", "session_key": "gw:telegram:private:123",
     "summary": "inbound message", "created_at": "2026-12-03T10:00:00Z"}
  ],
  "cursor": "evt_4",
  "has_more": false,
  "reset": false,
  "oldest_seq": 2,
  "latest_seq": 4
}
```

语义：

- 正向 keyset 分页，`has_more` 由 `limit+1` 探测；`oldest_seq`/`latest_seq` 是
  整个投影的全局边界。
- `reset=true` 表示原 cursor 已不可续读（保留期裁剪、投影为空、cursor 超前或
  数据库被替换）。客户端应丢弃本地事件位置，从返回的 `cursor` 继续。
- 控制面关闭（或服务端未装配 reader）时返回 404；不会回退读取旧事件。
- 端点不创建 session、不触发 turn、不写数据库；它不是聊天消息重放，也不提供
  local ack/replay。在线增量用 `/local/events` SSE，会话历史用
  `/local/sessions/{key}/messages`。
- 投影只含 `seq/event_id/type/channel/session_key/summary/created_at`；不返回
  `principal_id`、inbox/outbox id、envelope/payload 或原始错误。`summary` 在写入
  `gateway_events` 时已脱敏并截断。

Go 客户端可使用 `localapi.Client.GatewayEvents(ctx, key, cursor, limit)`。

### 7.1 SSE 实时跟随 (`GET /local/gateway/events/stream`)

控制面开启时，同一投影还提供 SSE 版本：先按游标回放，再增量跟随新事件。它
只读、零写入，不创建 session、不触发 turn，也不经过 Runtime 事件总线。

```bash
curl -N -H "Authorization: Bearer $(cat ~/.shelton/run/api.token)" \
  -H "Accept: text/event-stream" \
  "http://127.0.0.1:8788/local/gateway/events/stream?session=gw:telegram:private:123&cursor=evt_3"
```

帧格式：

```text
id: 4
event: gateway.event
data: {"seq":4,"event_id":"gwe_...","type":"gateway.inbound","channel":"telegram","session_key":"gw:telegram:private:123","summary":"inbound message","created_at":"2026-12-06T10:00:00Z"}

: heartbeat
```

语义：

- `id` 是事件序号（纯十进制，供浏览器 `Last-Event-ID` 自动回传）；
  `event` 固定为 `gateway.event`；`data` 与 REST 响应中的事件对象完全一致。
- 每 15 秒发送一次 `: heartbeat` 注释，避免空闲连接被中间层回收。
- 服务端每 500ms 轮询一页（最多 100 条）；`has_more` 的积压会立即续读，不等待
  下一次轮询。心跳只在跟随空闲时发送。
- query `cursor` 优先于 `Last-Event-ID`；`Last-Event-ID` 的纯十进制序号会被
  归一化为 `evt_<seq>`，因此可直接用 REST 游标续传。
- 游标被裁剪或超前时先发送 `event: reset`，`data` 为
  `{"oldest_seq":N,"latest_seq":M}`，随后从最老保留事件回放。客户端应丢弃
  本地位置并按新帧继续。
- 并发连接上限 16，超出返回 429（`RATE_LIMITED`）；客户端断开、请求取消或
  serve 关闭时连接结束，重连可带 `Last-Event-ID`。
- 控制面关闭（或服务端未装配 reader）时返回 404；投影与 REST 一样不含
  `principal_id`、inbox/outbox id、envelope/payload 或正文。

## 8. `shelton doctor`

```bash
shelton doctor
shelton doctor --json
shelton doctor --connectivity
shelton doctor help
```

检查项（按输出顺序）：

| 名称 | 内容 | 失败/告警 |
|---|---|---|
| `profile` | profile 目录存在且权限 `0700` | 不存在为 warn；权限过宽为 warn |
| `config` | `config.yaml` 可解析、`Validate`、warnings | 解析/校验失败为 error，warnings 为 warn |
| `secrets` | `.env` 存在且权限 `0600`（不读取内容） | 权限过宽为 error |
| `database` | `state.db` 存在、`quick_check`、schema 版本、WAL 大小 | 损坏/不可读为 error；不存在为 warn |
| `migrations` | schema 版本与内嵌最新版本比较 | 落后为 warn，超前为 error |
| `lock` | profile 锁是否被活跃运行时持有 | 读不了 lock 为 error；被持有报信息性 `ok`（含 PID/版本） |
| `disk` | profile 所在文件系统剩余空间 | <1 GiB 为 warn，<100 MiB 为 error |
| `capacity` | 只读统计 DB+WAL、artifacts、审计与 checkpoints 大小及最大子目录 | 合计 >2 GiB 为 warn；扫描失败/截断为 warn；从不删除 |
| `provider` | `--connectivity` 时对默认模型发一次极小请求 | 失败为 error；未启用为 skip |

退出码：`0` 无 error（允许 warn/skip），`1` 存在 error 或运行失败，`2` 参数错误。

doctor 以只读方式打开数据库，不会触发迁移，也不启动运行时；因此可以在 `serve`
运行时诊断。锁被持有是正常状态，doctor 只报告占用进程信息。`--connectivity` 会
消耗少量 token，默认关闭。

## 9. 限制与后续

- `/local/metrics` 是聚合快照：没有 histogram/summary，没有按 session/model
  的维度，也不包含队列最老行的具体时间戳；需要细粒度排查时使用 `usage`、
  `doctor` 与审计 JSONL。
- 预算预警与硬停止已在 v1.3/M7-01 接入；语义见
  `docs/configuration.md` 的 `agent.max_tokens_per_turn` 与
  `agent.max_cost_per_session_usd`。
- 成本依赖用户配置的 `model.pricing`，未配置时为 0；缓存 token 的计费规则以
  provider 返回的 input 总数包含缓存为前提，若某些 provider 语义不同，需要调整
  定价配置或后续引入 provider 级计费策略。
- JSONL 审计按天自动删除历史文件，但不压缩；窗口内文件不会因大小或总量提前清理。
- doctor 的磁盘检查在 Windows 上返回 skip；容量扫描最多遍历 200,000 个条目，
  超出后报告截断；两者都不会自动删除数据。
- gateway token/凭据有效性检查尚未单独实现（仅检查 `.env` 权限）。
- `usage` 只按时间/session/model 聚合，没有导出 CSV 或按 conversation 聚合。
- 审计写入 best-effort，磁盘满或 SQLite 不可写时可能丢失；关键合规场景需配合
  SQLite 备份与外部日志收集。

## 10. 验证

```bash
go test ./internal/app -run 'TestUsage|TestDoctor|TestHealth|TestAudit|TestLocalGatewayEvents|TestMetrics|TestControlPlaneLimits|TestRetention|TestPruneArtifacts' -count=1
go test ./internal/localapi -run 'TestGatewayEvents|TestMetrics' -count=1
go test ./internal/gateway -run 'TestEventCursor|TestInboundRateLimiter|TestRecovery' -count=1
go test ./internal/observability -run 'TestAudit|TestPruneAuditLogs' -count=1
go test ./internal/store/sqlite -run 'TestUsage|TestToolAudit|TestInspect|TestPruneCronRuns' -count=1
go test ./cmd/shelton -run 'TestRunUsage|TestRunDoctor' -count=1
go test ./... -count=1
go test -race ./... -count=1
make check
```

测试全部使用临时 `SHELTON_HOME`；不会读取真实 `~/.shelton`、真实密钥或真实模型。
