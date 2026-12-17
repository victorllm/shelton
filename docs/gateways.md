# Gateway：Telegram 与 Webhook

> Gateway 把外部消息接入常驻运行时。所有平台共用同一套授权、命令、会话和投递
> 逻辑；默认拒绝未知用户。Gateway 只在 `shelton serve` 中启动。

## 1. 总开关

```yaml
gateway:
  enabled: true
  default_deny: true
  allowed_users: []
  allow_all_users: false
  pairing:
    enabled: true
  telegram:
    enabled: true
  webhook:
    enabled: false
```

`gateway.enabled` 是总开关。代码默认 true，但 Telegram/Webhook 两个 adapter 默认
关闭；未启用任何 adapter 时不会监听端口。`gateway.default_deny: false` 是文档化
的 opt-out，会放开未匹配用户；只应在完全可信的部署中使用。

### 1.1 v1.1 控制面（默认开启）

`gateway.control_plane.enabled` 自 v1.1.0 起默认 `true`。外部消息的路径是：

```text
平台事件 → Channel 鉴权/规范化 → Gateway 授权
        → principal + binding → 持久 inbox（Envelope）
        → 统一 Command Service / Runtime turn
        → 持久 outbox → Channel.Send
```

- 入站在 `gateway_inbox` 落盘后才向平台确认；重复平台 `message_id` 返回已有
  行，不重复执行。
- 命令、消息、技能与审批使用同一套 `internal/command` 语义；未知斜杠命令在
  进入模型前拒绝。
- 外部渠道的每个出站助手回复、审批请求、cron 结果和可选子 Agent 外部投递
  都先写 `gateway_outbox`，由单个 worker 按优先级发送并记录 receipt；本地
  同步响应直接返回，不写 outbox。
- cron 与子 Agent 是 internal origin：使用 `system` principal、受限 scope，
  不伪装成用户；cron 结果走 outbox，子 Agent 通知走父会话 inbox。
- 限流作用于普通消息/技能（每 principal 60 条/分钟、每 channel 120 条/分钟），
  命令与审批旁路；超限返回 `GATEWAY_RATE_LIMITED`。

**同步本地边界**：`chat`、`attach` 和 `POST /local/sessions/{key}/commands`
仍把输入规范化为 Envelope 并经过同一个 Command Service，但响应是 HTTP/REPL
的同步返回值，不写入异步 outbox；本地消息也不创建持久 inbox 行。这样保持了
v1.0 的请求/响应协议与低延迟，同时统一了身份、命令、审批与运行策略。需要
崩溃后可恢复投递的外部渠道和 cron/subagent 才使用持久队列语义。该边界已于
2026-12-03 由维护者确认，记录在 design.md §26.18.9；§26.15 第 2 条据此限定
为“外部渠道与 internal origin 的出站先写 outbox”。本地同步请求/响应不在
崩溃恢复、幂等或重试保证内；未来需要断线重放时应增加 local cursor/ack/replay。

**升级与回滚**：v1.0 → v1.1 只新增 0005 五表，不修改既有表；升级前用
`shelton backup` 备份。把开关设回 `false` 并重启即可恢复 v1.0 路径，已持久化
的 inbox/outbox 行保留；重新开启后继续处理。回滚不降级数据库 schema。演练
步骤与验收见 [v1.1-release-checklist.md](./archive/reports/v1.1-release-checklist.md)。

**未实现**：ACP、Web 入口和新的消息平台不在 v1.1 范围内；Dashboard 仍只通过
Local API 读取，不直接打开 SQLite。

## 2. 授权

### 2.1 顺序

对每条入站消息：

1. 平台全放行（`<platform>.allow_all_users`）；
2. 已批准的 DM 配对（仅私聊，且 `pairing.enabled`）；
3. 平台 allowlist（`<platform>.allowed_users`）；
4. 全局 allowlist（`gateway.allowed_users`，支持 `telegram:<id>` 前缀）；
5. 全局全放行（`gateway.allow_all_users`）；
6. 未被以上规则授权的私聊（且 `pairing.enabled`）：发放配对码；
7. 默认拒绝。

### 2.2 用户标识

- 优先使用数字 user id；
- 用户名可以被修改或回收，不建议作为唯一凭证；
- 全局 allowlist 的裸值匹配任意平台，带 `<platform>:` 前缀只匹配该平台；
- 未知群组消息静默丢弃，不回复。

### 2.3 DM 配对

未授权私聊用户会收到一次性 8 位配对码。管理员在本机：

```bash
shelton pairing list
shelton pairing approve telegram <code>
shelton pairing revoke telegram <user-id>
```

规则：

- 8 位无歧义码；
- 1 小时 TTL；
- 每用户 10 分钟限流；
- 每平台最多 3 个 pending；
- 5 次错误锁定 1 小时；
- 状态文件 `<home>/gateway/pairings.json`，0600，跨进程文件锁；
- `pairing list` 不显示码，也不显示平台 token。

Webhook 不走配对：HMAC 签名通过即视为可信集成。

## 3. Telegram

### 3.1 配置

```yaml
gateway:
  enabled: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users: []
    allow_all_users: false
    group_require_mention: true
```

```bash
# ~/.shelton/.env
TELEGRAM_BOT_TOKEN=123456:...
```

token 只从 `.env`/进程环境读取；错误信息只显示变量名。启动后 `serve` 使用
long polling 接收消息。

### 3.2 消息类型

- 私聊、群组、超级群组、forum topic；
- 文本、caption、photo、document、audio、video；
- 群组默认只响应 @bot 和斜杠命令；
- `@otherbot` 消息过滤；
- 入站附件写入 workspace 内 `.shelton/gateway-inbox`（0700/0600），拒绝符号
  链接逃逸；
- 入站附件只以不可信文本注释（类型、文件名、大小、保存路径）加到 user 消息，
  不作为模型原生图片/音频内容块；模型需用工具处理这些文件；
- 出站图片按图片发送；不支持的媒体降级为文档；
- 出站分片按 UTF-16 安全上限，保护围栏代码块；Markdown 发送失败降级纯文本。

### 3.3 命令

| 命令 | 说明 |
|---|---|
| `/new` | 新会话 |
| `/stop` | 停止当前 turn |
| `/status` | 状态 |
| `/queue [msg]` | 查看/设置排队模式，或排队一条消息 |
| `/approve [id] [once\|session\|always\|confirm]` | 批准 |
| `/deny [id]` | 拒绝 |
| `/help` | 帮助 |
| `/compact` | 压缩当前上下文（仅 idle） |
| `/skills [reload]` | 技能索引；`reload` 重建 prompt 快照（仅 idle，私聊） |
| `/memory` | 记忆用量与条目（私聊） |
| `/model [name]` | 查看/切换模型（切换仅 idle，私聊） |
| `/<skill> [args]` | 注入技能正文 |

运行中普通消息默认中断当前 turn；queue 模式排队。审批/停止/状态命令旁路
Actor。`/model`、`/compact`、`/skills reload` 等 idle-only 命令在运行中被拒绝。

控制面开启（v1.1 起默认）时，外部渠道按 `content.metadata.chat_type` 收敛：
私聊允许 `/skills`、`/skills reload`、`/memory` 与 `/model`；群聊/频道拒绝这些
private-only 命令并返回稳定提示，判定只依据 gateway 规范化后的渠道事实。
`/resume` 不进入外部渠道，仍用 standalone `shelton chat --resume` 或
`shelton attach --resume`。控制面关闭时回到 legacy Router，不提供新增命令。

### 3.4 投递

- 按平台上限分片；
- Markdown 失败降级纯文本；
- 429 使用 `Retry-After`，指数退避，有界重试；
- 媒体单独发送；
- 凭据型文件名阻断；
- reply/topic 支持。

### 3.5 限制

- 不支持语音发送、消息编辑；
- 轮次间后台压缩未接入；
- 真实 Telegram 端到端需要在发布前手工验收；
- Webhook 不能替代 Telegram 的媒体能力。

详见 [m2-telegram-gateway.md](./m2-telegram-gateway.md)。

## 4. Webhook

### 4.1 配置

```yaml
gateway:
  enabled: true
  webhook:
    enabled: true
    listen: 127.0.0.1:8787
    shared_secret_env: WEBHOOK_SECRET
    routes:
      - path: /hooks/ci
        chat_id: ci
        chat_type: group
        thread_id: builds
        user_id: ci-bot
        user_name: CI Bot
        callback_url: https://ci.example.com/shelton/callback
```

```bash
# ~/.shelton/.env，至少 16 字节
WEBHOOK_SECRET=...
```

路由：

- `path` 精确匹配；
- `chat_id` 映射到 session key
  `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`；
- `chat_type`：`private`（默认）、`group`、`channel`；
- `callback_url` 可选，用于接收助手回复；
- 路径、chat_id/thread_id 组合必须唯一。

### 4.2 签名

调用方对以下字节串做 HMAC-SHA256：

```text
timestamp + "\n" + request-uri + "\n" + body
```

请求头：

```text
X-Shelton-Timestamp: <unix seconds>
X-Shelton-Signature: sha256=<hex>
```

示例：

```bash
TS=$(date +%s)
BODY='{"message_id":"evt-1","text":"build failed"}'
SIG=$(printf '%s\n%s\n%s' "$TS" "/hooks/ci" "$BODY" \
  | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" -hex | awk '{print $NF}')
curl -sS http://127.0.0.1:8787/hooks/ci \
  -H 'Content-Type: application/json' \
  -H "X-Shelton-Timestamp: $TS" \
  -H "X-Shelton-Signature: sha256=$SIG" \
  --data-binary "$BODY"
```

### 4.3 协议

- 时间戳必须在 ±5 分钟内；
- 请求体上限 64 KiB；
- `Content-Type: application/json`，严格 JSON；
- 同一 route 的同一 `message_id` 在 10 分钟内幂等；
- 只接受 `POST`；
- 状态码：401（签名）、400（JSON/字段）、413（超限）、415（Content-Type）、
  404（route）、405（方法）、500（内部）、503（关闭）；
- 入站不接收附件、编辑、typing 或 Markdown。

### 4.4 回调

助手回复签名 POST 到 `callback_url`：

- 签名算法相同；
- 不跟随重定向；
- 控制面开启时，回调先写持久 outbox，由 outbox worker 按 8 次上限、指数退避
  和 `Retry-After` 重试；关闭开关时由旧 `Delivery` 有界重试（默认 3 次）；
- 按 route 绑定 query；
- 不发送媒体。

### 4.5 安全

- HMAC 即凭证：签名有效即授权，绕过用户 allowlist/配对；
- 共享密钥只从 `.env` 读取，不写日志；
- 设计上只监听回环地址，公网暴露必须经反向代理终止 TLS；
- 密钥泄露后立即轮换；
- 每个 route 的 `chat_id` 是独立会话，不要把不同信任级别混在同一 route。

详见 [m2-webhook-gateway.md](./m2-webhook-gateway.md)。

## 5. 会话与命令

Gateway 消息按 session key 路由：

- Telegram：`gw:telegram:<chat_type>:<chat_id>[:<thread_id>]`；
- Webhook：`gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`。

同一 session key 同时只有一个运行中 turn。Gateway 复用 Runtime 的 Actor、工具
冻结、审批 Broker 和记忆/技能快照。`/new` 创建新会话，`/stop` 取消当前 turn，
`/status` 查看状态。

## 6. 投递失败

- Telegram：分片、Markdown 降级、指数退避、`Retry-After`；
- Webhook：签名回调、有界重试、不跟随重定向；
- 投递失败写入日志和审计；
- 凭据型文件名被阻断，避免泄露密钥。

### 6.1 控制面恢复与幂等

`gateway.control_plane.enabled=true` 时，`shelton serve` 会在任何 Channel 或
worker 开始接收前执行一次有界启动恢复（30 秒），顺序为：

1. inbox 中遗留的 `dispatched`/`running` 行标记为 `unknown`；超过排队超时的
   `admitted`/`queued` 行标记为 `expired`；
2. outbox 中遗留的 `sending` 行标记为 `unknown`；未发送的 `pending` 行保留；
3. 回收已过期的 worker 租约；
4. 对 `unknown` 行执行和解；
5. 按保留期裁剪终态行与 `gateway_events`（默认终态 7 天、失败/`unknown` 30 天，
   事件 7 天且最多 100,000 行；可由 `gateway.control_plane.limits` 调整）。

和解策略是确定性的：

- inbox `unknown` 只在能证明副作用已完成时自动关闭。当前唯一实现是子 Agent
  批次通知：当 `subagent_jobs.delivered_at` 全部置位时，行以
  `reconciled_delivered` 关闭为 `completed`，不会重写父会话消息。
- outbox `unknown` 只在 payload 是普通消息（`kind=message`）且不是重放行时自动
  重放一次：用新的确定性幂等键 `replay_<outbox_id>` 入队同内容的新行，原行保留
  `unknown`。这带来 at-least-once 语义——如果原发送实际成功，用户可能看到
  重复消息；平台侧幂等键是唯一收敛手段。重放行再次进入 `unknown` 时不再自动
  重试。
- 非消息（cron/subagent/系统事件）、损坏 payload 与重放行保持 `unknown`，需人工
  或后续策略通过 `ResolveUnknown` 收敛，不会自动重发。

重分类或租约回收失败会阻止 `serve` 启动，避免在不确定状态下接收新事件；裁剪
失败只记录警告并计入恢复报告的 `errors`。运行期间每分钟回收租约并重试和解，
每 6 小时裁剪一次；关闭 `serve` 时先停止恢复循环，再关闭 outbox/gateway 与
Runtime。

### 6.2 可观测性、限流与附件边界

控制面开启后，`/healthz` 在原有检查之外增加：

- `gateway_inbox`：非终态深度（容量 10,000）、最老待处理时长、
  `dispatched`/`running`/`unknown` 计数与恢复循环状态；
- `gateway_outbox`：`pending`/`sending`/`retry_wait` 深度、`unknown`/`dead`
  计数与 worker 状态；
- `gateway`：已启用渠道的 `name=status` 聚合（`healthy`/`degraded`/
  `unavailable`）与入站限流计数
  （`allowed`/`denied_principal`/`denied_channel`/`tracked`）；任一渠道
  `unavailable` 使该检查为 `error`，`degraded` 使检查降级。

阈值（默认值，可用 `gateway.control_plane.limits` 调整）：深度 ≥ 8,000、最老
待处理 ≥ 5 分钟、inbox `unknown` > 0、outbox `unknown`/`dead` > 0 时降级；
`retry_wait` 只作为计数展示（瞬时重试不单独触发降级）。缺少 worker/恢复循环、
统计不可用或 worker 已停止时该检查为 `error`。只有总体 `error` 才返回
HTTP 503。检查详情只包含计数和时长，不含消息正文、principal、session key 或
附件路径。

限流与容量：

- 每 principal 默认 60 条/分钟，每 channel 默认 120 条/分钟，突发额度为每分钟
  额度的 1/4（至少 1）；超限返回结构化 `GATEWAY_RATE_LIMITED` 和重试等待
  时长，普通消息/技能入口被拒绝，命令与审批不受消息限流影响；
- 持久 inbox/outbox 的非终态容量各为 10,000，超限返回
  `GATEWAY_QUEUE_FULL`，不会静默丢弃；
- 以上数值、`/healthz` 阈值与恢复期保留策略由
  `gateway.control_plane.limits` 配置；`0` 使用 v1.2 默认值，越界值被
  `shelton config check` 拒绝，完整字段与范围见
  [configuration.md §13](./configuration.md#13-gateway)；
- 限流器是进程内 token bucket，重启后清零。
- 控制面开启后，Local API/attach/交互式 chat 与 Telegram/Webhook 共用同一
  限流器；关闭开关时 Telegram/Webhook 回到旧 Router，Local 命令面也不挂载。

`GET /local/metrics`（Bearer 认证）把同一批队列、渠道、限流与预算计数导出为
Prometheus 文本；控制面关闭时省略 gateway 指标，单个数据源失败只递增
`shelton_metrics_collect_errors_total`。指标集与降级语义见
[m2-observability.md §6](./m2-observability.md#6-localmetrics)。

附件始终按引用传递：

- Envelope 只携带 `ref`（平台文件 id 或相对引用）；绝对路径、`~`、盘符和
  `..` 在准入前被拒绝；
- 出站时由 Channel 在配置的 media root 下用 `PathGuard` 解析引用，越界或
  不存在的引用发送失败且错误信息不含原始路径；敏感文件名（`.env`、私钥、
  `*secret*` 等）被阻断；
- 解析后的宿主路径只存在于当次发送调用，不写回 outbox、事件或日志。

观测事件写入 `gateway_events`（有界投影）：

- inbox：`gateway.inbound`、`gateway.admitted`、`gateway.rejected`、
  `gateway.dispatched`、`gateway.error`（失败/未知）、`gateway.reconciled`；
- outbox：`gateway.delivery.pending`、`.sending`、`.sent`、`.retry`、
  `.failed`、`.dead`、`.unknown`、`.cancelled`、`.reconciled`；
- 恢复与绑定：`gateway.recovery`、`gateway.binding.created/updated/reassigned`。

审批请求/决定由 Runtime 事件总线发出（`approval.requested`/
`approval.resolved`），同时写入审计 JSONL（`approval.request`/
`approval.decision`）。控制面把外部渠道的审批生命周期投影为
`gateway_events` 的 `gateway.approval.requested`/`gateway.approval.resolved`；
summary 只含 approval id、工具名或决定，不含命令正文。`PolicyEngine` 是唯一决策点，`ApprovalService` 只负责交互与授权状态。
未授权与限流拒绝另写 `gateway.command.rejected` 审计，只含
channel/session/principal/rejection/error code，不含消息正文或参数。

## 7. 排查

| 现象 | 处理 |
|---|---|
| Telegram 无响应 | token 变量是否存在；`gateway.enabled`/`telegram.enabled` 是否为 true；查看日志 |
| 私聊只回配对码 | 用户未授权；`shelton pairing approve telegram <code>` |
| 群组不响应 | 默认只响应 @mention/斜杠命令；检查 allowlist |
| 401 | Webhook 签名/时间戳错误；检查 `request-uri` 是否包含 query |
| 413 | 请求体超过 64 KiB |
| 重放被忽略 | 同一 route + message_id 在 10 分钟内已处理 |
| `GATEWAY_RATE_LIMITED` | 该 principal/channel 超过每分钟消息额度；按返回的等待时长重试 |
| `GATEWAY_QUEUE_FULL` | inbox/outbox 非终态行达到 10,000；检查 `/healthz` 与 worker 日志 |
| `/healthz` 显示 `gateway_inbox`/`gateway_outbox` degraded | 积压 ≥8,000、最老 ≥5 分钟或存在 `unknown`/`dead`；查看恢复与投递日志 |
| 回调失败 | 检查 callback_url、TLS、签名和重试日志 |
| 未知群组静默 | 设计如此；先加入 allowlist |

更多见 [troubleshooting.md](./troubleshooting.md)。
