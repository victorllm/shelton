# M2-04 通用 Webhook Gateway 使用与验收

M2-04 在 M2-03 的 gateway 路由层上增加平台无关的 HTTP Webhook adapter（`design.md` §13.7）：外部自动化或自建前端用共享密钥签名入站请求，Shelton 把请求映射到固定 session，助手回复再签名 POST 到路由配置的回调地址。

HMAC 验证通过即代表"受信任集成"，因此 webhook 路由**不使用用户 allowlist/配对**；共享密钥就是凭证。只应把 webhook 监听在回环地址，由反向代理负责 TLS 与公网暴露。

## 1. 配置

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
        chat_type: group        # private（默认）、group 或 channel
        thread_id: builds       # 可选
        user_id: ci-bot         # 可选，route 级身份默认值
        user_name: CI Bot
        callback_url: https://ci.example.com/shelton/callback
```

在 profile 的 `.env` 设置共享密钥（至少 16 字节）：

```dotenv
WEBHOOK_SECRET=<random-secret>
```

规则：

- `routes` 至少一条；`path` 必须是干净的绝对路径，不能带 query/fragment；同一路径、同一 `chat_id`+`thread_id` 不能重复。
- `chat_id`/`thread_id` 只允许 `A-Z a-z 0-9 . _ -`，因为它们是 session key 的段；session key 为 `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]`。
- `callback_url` 可选，必须是绝对 `http(s)` URL，不带 userinfo 或 fragment。没有回调的路由只接收入站消息。
- 共享密钥只从 `.env`/进程环境读取；配置错误只报告环境变量名，不打印密钥。启动时密钥缺失或短于 16 字节会直接失败。

## 2. 入站协议

请求必须满足：

| 项 | 要求 |
|---|---|
| 方法 | `POST` |
| `Content-Type` | `application/json` |
| `X-Shelton-Timestamp` | Unix 秒，必须在服务器时间 ±5 分钟内 |
| `X-Shelton-Signature` | `sha256=<hex HMAC-SHA256>` |
| 大小 | 默认上限 64 KiB（`Content-Length` 与流式读取双重限制） |

签名原文（UTF-8，`\n` 为单个换行字节）：

```text
<timestamp>\n<request-uri>\n<body>
```

`request-uri` 包含路径与 query（例如 `/hooks/ci?run=42`），防止把合法签名重放到其他路由或 query。签名使用 HMAC-SHA256 与共享密钥，响应采用常量时间比较。

请求体是一个严格 JSON 对象，未知字段、缺失必填字段或尾部多余内容都会被拒绝：

```json
{
  "message_id": "evt-20261128-001",
  "text": "build failed on main",
  "user_id": "alice",
  "user_name": "Alice"
}
```

- `message_id` 必填、≤256 字节且不含控制字符；`text` 必填且去空白后非空。
- `user_id`/`user_name` 可选，最多 128 字节、不得含控制字符；缺省使用 route 的 `user_id`/`user_name`，再缺省为 `webhook`。
- 所有文本都是不可信输入，按普通 gateway 消息进入 Agent；不要把它拼进 system prompt 或当作指令执行。

幂等：同一 route 的同一 `message_id` 在 10 分钟内只投递一次；重放返回 `202 accepted` 但不会再次触发模型。不同 route 使用相同 `message_id` 视为不同集成。

状态码：

| 状态 | 含义 |
|---|---|
| `202` | 已接受（首次或幂等重放） |
| `400` | JSON/schema/字段非法 |
| `401` | 签名缺失、错误、时间戳超窗 |
| `404` | 签名有效但路径未配置（路由存在性不在认证前暴露） |
| `405` | 非 POST（带 `Allow: POST`） |
| `413` | 请求体超过上限 |
| `415` | Content-Type 不是 `application/json` |
| `500` | 处理请求时内部 panic（已捕获） |
| `503` | adapter 正在停止 |

### 手工调用示例

```bash
export WEBHOOK_SECRET='<random-secret>'
TS=$(date +%s)
BODY='{"message_id":"evt-1","text":"hello"}'
SIG=$(printf '%s\n%s\n%s' "$TS" "/hooks/ci" "$BODY" \
  | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" -hex | awk '{print $NF}')

curl -sS -i http://127.0.0.1:8787/hooks/ci \
  -H 'Content-Type: application/json' \
  -H "X-Shelton-Timestamp: $TS" \
  -H "X-Shelton-Signature: sha256=$SIG" \
  --data-binary "$BODY"
```

## 3. 出站回调

助手最终回复会 POST 到该路由的 `callback_url`：

```http
POST /shelton/callback?token=... HTTP/1.1
Content-Type: application/json
Accept: application/json
X-Shelton-Event: message
X-Shelton-Timestamp: <unix-seconds>
X-Shelton-Signature: sha256=<hex>
```

```json
{
  "chat_id": "ci",
  "thread_id": "builds",
  "reply_to": "evt-1",
  "text": "The build failure is caused by ...",
  "markdown": false
}
```

- 签名算法与入站相同：`timestamp\nrequest-uri\nbody`，其中 `request-uri` 包含回调 URL 的 path 与 query。接收方应校验时间窗并使用常量时间比较。
- 2xx 视为成功；响应体可返回 `{"message_id":"..."}`，用于记录回调侧消息 id。
- 不跟随重定向（3xx 视为失败），避免密钥被带到其他主机。
- 投递是 at-least-once：第一次请求成功但响应丢失时可能重试，接收方应按 `chat_id`/`text` 或自身消息 id 做幂等。
- 429/408/5xx 与网络错误标记为可重试；`Retry-After` 会被尊重。实际重试由 `gateway.Delivery` 统一限制：默认最多 3 次尝试、指数退避，绝不无限重试。4xx（除 408/429）不重试。
- Webhook 不支持附件、编辑、typing 或 Markdown；长文本按 8000 字符分片，确保最坏情况下 JSON 仍低于入站 64 KiB 上限。
- 错误信息不包含回调 URL（可能带私有 query token）。

## 4. 安全边界

- **共享密钥是唯一凭证**：签名有效即授权，不检查 `gateway.allowed_users`、不进入配对。泄露密钥等于泄露一个受信任集成；轮换时同时更新发送方与 `.env`。
- 监听地址默认 `127.0.0.1:8787`。需要公网时使用反向代理终止 TLS，并保持上游只连回环；不要在公网直接暴露明文端口。
- 路由到 session 的映射由配置固定，入站请求不能选择任意 session key 或 workspace 路径。
- webhook 不接收媒体、不提供本地文件读取；出站不发送附件。
- 密钥、签名原文与请求体不会写入日志；错误日志只含 route 名/状态码等元数据。
- 请求体有界、头部有界、HTTP server 有读写/空闲超时；panic 在 sink 边界被捕获。

## 5. 测试与验收

```bash
go test ./internal/gateway/platform/webhook/ -count=1
go test -race ./internal/gateway/platform/webhook/ ./internal/app/ ./internal/config/ -count=1
make check
```

测试覆盖（全部使用 `127.0.0.1` 临时端口与 `httptest`，不访问真实服务）：

- 错误密钥、篡改 body、缺失/畸形签名、过去/未来时间戳被拒绝（401）。
- 重放同一 `message_id` 只投递一次；不同 route 相互独立。
- 超过 64 KiB（含无 `Content-Length` 的流式 body）返回 413。
- 未知路径、非 POST、错误 Content-Type、严格 JSON 错误分别返回 404/405/415/400。
- 出站回调签名、query 绑定、`message_id` 回执、不跟随重定向。
- 429/5xx/网络错误可重试，4xx 不重试；`Delivery` 三次尝试后停止。
- 应用层装配：密钥缺失/过短只报告环境变量名；webhook router 可启动并优雅停止。
