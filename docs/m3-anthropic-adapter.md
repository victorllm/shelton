# M3-03 Anthropic Messages Adapter

> 状态：已完成（2026-12-02）。设计依据 `design.md` §6.1/§7.3，任务见 `PLAN.md` M3-03。

## 1. 它解决什么

`internal/provider/anthropic` 把统一的 `provider.Request` 映射到 Anthropic Messages API，并把响应/SSE 流还原为统一的 `provider.Event` 与 `model.Message`。它覆盖 agent 循环真正需要的部分：

| 能力 | 行为 |
|---|---|
| system prompt | `Request.System` 转为有序 `text` blocks，不进入 messages |
| 工具调用 | assistant `tool_use`（对象参数）与 user `tool_result` 双向转换 |
| thinking | `thinking`/`redacted_thinking` 与签名按原始顺序持久化并原样重放 |
| prompt cache | 每请求最多 3 个显式 `cache_control` 断点，API 上限 4 |
| 流式 | SSE 文本/推理/签名/工具参数增量；普通 JSON 响应自动降级 |
| 用量 | input/output/cache write/cache read 归一化为 `model.Usage` |
| 错误 | HTTP 状态与 SSE `error` 事件映射为类型化 `model.Error` |

## 2. 配置

```yaml
model:
  default: anthropic/claude-sonnet-5-5
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
    cache_ttl: 1h          # 可选：5m（默认）或 1h
```

- 密钥只从 `.env`/进程环境读取，适配器不打印、不写日志、不在错误中回显。
- `base_url` 可以是 `https://api.anthropic.com`、以 `/v1` 结尾的代理地址，或完整 `/v1/messages` 端点；不允许 URL userinfo、query 或 fragment。
- 每个请求发送 `x-api-key`、`anthropic-version: 2023-06-01`、`X-Client-Request-Id`（随机、不含用户数据）。
- `cache_ttl: 1h` 在断点上写 `{"type":"ephemeral","ttl":"1h"}`；默认 5m 省略 `ttl`。上游代理若不支持 1h 会返回 provider 错误。
- 未配置 `model.max_output_tokens` 时请求默认 `max_tokens: 8192`；Messages API 要求该字段。

## 3. 请求转换

### 3.1 消息与工具结果

- user 文本/图片直接转为 `text`/`image` block；本地文件路径不会读取，必须由调用方先转成 data URI 或 http(s) URL。
- assistant 顺序固定为：thinking/redacted_thinking → text/image → tool_use。
- 连续多个 tool-role 消息合并成一个 user 消息的多个 `tool_result` block（API 要求同一 assistant turn 的结果放在一条 user 消息中）；`Extras["is_error"]` 转为 `is_error: true`。
- tool 参数必须是 JSON object；数组/标量会被拒绝。

### 3.2 Thinking 重放

provider 返回的 thinking 块按原始顺序写入：

```json
{
  "anthropic_thinking": [
    {"type": "thinking", "thinking": "...", "signature": "..."},
    {"type": "redacted_thinking", "data": "..."}
  ]
}
```

下一轮请求优先读取该字段并原样重放。`Reasoning.Text`/`Reasoning.Signature` 只用于展示和旧数据回退；没有签名的 thinking 块不会重放（无法通过 API 校验），但仍会显示。

### 3.3 缓存断点

每请求放置 3 个显式断点：

1. 最后一个标记为 `Cacheable` 的 system block；
2. 最后一个 tool definition；
3. 最后一条消息的最后一个可标记 content block（text/image/tool_use/tool_result）。

thinking 块不能携带 `cache_control`，会被跳过。适配器在序列化前统计断点，超过 API 上限 4 时返回内部错误；当前布局不会超过 3 个。同一请求内所有断点使用相同 TTL，满足 Anthropic 对 TTL 顺序的约束。

## 4. 响应与流式解析

非流式响应与 SSE 最终都经过同一个 `assembleMessage`：

- text 块拼接为 `Content`；thinking 文本拼接为 `Reasoning.Text`，签名和 redacted payload 保存到 `Extras`。
- tool_use 参数规范化后成为 `model.ToolCall`，ID/名称校验；同一消息内重复 ID 会被拒绝。
- `stop_reason` 写入 `FinishReason`，`usage.output_tokens` 写入 `TokenCount`。

SSE 支持的事件：

| 事件 | 处理 |
|---|---|
| `message_start` | 记录 role 与初始 usage |
| `content_block_start` | 按 index 建立 text/thinking/redacted_thinking/tool_use 块 |
| `content_block_delta` | `text_delta`/`thinking_delta` 实时发出；`signature_delta` 累积；`input_json_delta` 累积工具参数 |
| `content_block_stop` | 标记块完成 |
| `message_delta` | 记录 `stop_reason`，用最终 `output_tokens` 更新 usage |
| `message_stop` | 结束并组装消息 |
| `ping` | 忽略 |
| `error` | 转为类型化 provider 错误 |

未知事件类型被忽略以兼容代理；未知 content block/delta 类型、index 错位、重复 `message_start`、缺失 `message_stop` 或未完成块视为契约错误。文本/推理增量在 block 完成前就发送，因此前端可以实时显示。

### 4.1 非流式降级

- 端点返回的 Content-Type 不是 `text/event-stream` 时，按普通 JSON 响应解析。
- SSE 在任何可见文本/推理之前失败（连接中断、畸形事件、`error` 事件等）时，适配器重试一次非流式请求；重试仍失败则发送最终错误。
- 已产生可见输出后不重试，避免重复生成和重复计费；调用方取消或超时也不重试。

## 5. 用量与错误

Anthropic 的 `input_tokens` 只统计既未读缓存也未写缓存的 token。适配器归一化为：

```text
InputTokens      = input_tokens + cache_creation_input_tokens + cache_read_input_tokens
CacheReadTokens  = cache_read_input_tokens
CacheWriteTokens = cache_creation_input_tokens
```

这样与 `provider.Pricing.Estimate` 的“input 总数扣除 cache 子集”约定一致；嵌套的 `cache_creation`/`cache_read` 明细（5m/1h）在顶层字段缺失时用于求和。

错误映射：

| 来源 | 错误码 |
|---|---|
| 401 / `authentication_error` | `UNAUTHORIZED` |
| 403 / `permission_error` | `FORBIDDEN` |
| 404 / `not_found_error` | `NOT_FOUND` |
| 408 / `timeout_error` | `TIMEOUT`（可重试） |
| 429 / `rate_limit_error` | `RATE_LIMITED`（可重试） |
| 413 / `request_too_large` / 上下文超限文本 | `CONTEXT_OVERFLOW` |
| 5xx / `overloaded_error` / `api_error` | `PROVIDER`（可重试） |
| `invalid_request_error` | `PROVIDER`，含上下文超限标记时为 `CONTEXT_OVERFLOW` |
| 传输失败 | `UNAVAILABLE`（可重试）；调用方取消 → `CANCELED` |

错误文本先移除客户端实际 API key，再经统一脱敏并截断到 400 rune；HTTP 错误体最多读取 8 KiB。

## 6. 测试

- `testdata/request_multiturn.golden.json`：golden 多轮请求，覆盖 thinking/redacted 顺序、tool_result 合并、3 个断点位置与 1h TTL。
- `testdata/response_tool_thinking.json`：非流式 thinking/redacted/text/tool_use 与 cache usage。
- `testdata/stream_tool_thinking.sse`：SSE thinking/signature/text/tool input 增量、`message_delta` 最终 output tokens、`message_stop`。
- 单元测试覆盖端点解析、请求头、图片 data URI/URL、错误分类与密钥脱敏、SSE 契约错误、多工具调用、事件名回退、非流式降级、可见输出后不降级与取消。
- factory/config 测试覆盖 `anthropic_messages` 注册、缺失/无效 TTL 与 YAML 加载。

运行：

```bash
go test ./internal/provider/anthropic -count=1
go test -race ./internal/provider/anthropic -count=1
go test ./internal/provider/factory ./internal/config -count=1
```

## 7. 已知限制

- 不支持 Anthropic server tools、citations、files API、message batches、prompt-cache 预热或 token counting endpoint。
- 内置模型目录尚未收录 Claude 模型；未收录模型使用保守的 32k 上下文/8k 输出元数据，需要时通过 `model.max_output_tokens` 与压缩阈值调整。
- 非流式回退仅覆盖“尚无可见输出”的失败；已有输出但流被截断时返回错误，不自动重试。
- `cache_ttl: 1h` 需要上游端点支持；代理可能拒绝并返回 provider 错误。
- 图片只支持 base64 data URI 或 http(s) URL；不读取本地文件路径。
