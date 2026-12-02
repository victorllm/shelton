# M3-04 OpenAI Responses Adapter、Fallback 与 Credential Pool

> 状态：已完成（2026-12-02）。设计依据 `design.md` §5.5、§6.1–§6.3，任务见 `PLAN.md` M3-04。

## 1. 它解决什么

本任务补齐 provider 层的四个能力：

| 能力 | 实现 |
|---|---|
| OpenAI Responses adapter | `internal/provider/openai_responses`：input items、`function_call`、item id 保留、SSE/JSON |
| fallback 链 | `internal/provider/fallback.go`：按配置顺序切换，记录实际 serving provider/model |
| 熔断 | 同一目标连续 3 次可回退失败后跳过 60 秒，成功一次后复位 |
| credential pool | `internal/provider/pool.go`：多 key 轮换、失败冷却、least-recently-failed + round-robin |
| 辅助模型路由 | `model.fallbacks` 与 `auxiliary.<task>.fallbacks` 独立解析；压缩摘要可使用独立 provider/model |

## 2. 配置

### 2.1 Responses provider

```yaml
model:
  default: openai/gpt-5.1
  max_output_tokens: 8192
providers:
  openai:
    type: openai_responses
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
```

- `base_url` 可以是裸域名、以 `/v1` 结尾，或完整 `/v1/responses`；不允许 userinfo、query、fragment。
- 请求固定 `store: false`：历史由 SQLite 拥有并在每次请求完整重放，不依赖服务端会话。
- 每个请求发送 `Authorization: Bearer`、`Accept: text/event-stream` 与随机 `X-Client-Request-Id`（不含用户数据）。
- 密钥只从 `.env`/进程环境读取；`String()`/`GoString()` 与错误信息都不包含 key。

### 2.2 fallback 链

```yaml
model:
  default: openai/gpt-5.1
  fallbacks:
    - openrouter/anthropic/claude-sonnet-4.6
    - local/qwen3-32b
```

- fallback spec 使用与 `model.default` 相同的 `provider/model` 解析规则，按配置顺序尝试。
- 切换后请求的 `model` 字段改为目标模型；若目标元数据有 `MaxOutputTokens`，超过时会下调请求上限，避免小模型直接拒绝。
- 同一 provider/model 重复项会被去重；fallback 链不能包含 `model.default` 自身（配置校验报错）。

### 2.3 credential pool

```yaml
providers:
  openai:
    type: openai_responses
    api_key_env: [OPENAI_API_KEY, OPENAI_API_KEY_BACKUP]
    # 或者（不建议提交到仓库）：
    # keys: ["sk-...", "sk-..."]
```

- `api_key_env` 是字符串或字符串列表；环境变量按顺序读取，任一配置了但缺失即报错（通常是拼写或 `.env` 不完整）。
- 多 key 时 factory 为每个 key 创建一个 adapter 并包成一个 `CredentialPool`；单 key 保持原 adapter，不增加开销。
- 轮换策略：优先选择最久未失败且不在冷却期的 key，平局按 round-robin。
- 仅 401/403/429 触发换 key；5xx、超时、网络错误交给 fallback 链，避免把健康 key 误判为坏 key。
- key 失败后冷却 60 秒；冷却中的 key 被跳过。全部冷却时返回 `UNAVAILABLE`。
- `CredentialStats()` 只暴露索引、冷却状态、失败次数与时间，不包含 key 本身。

### 2.4 辅助模型路由

```yaml
auxiliary:
  compression:
    model: local/qwen3-8b
    fallbacks:
      - openrouter/deepseek/deepseek-chat
```

- `auxiliary.<task>.provider` 可选；只写 `model` 时使用默认 provider。
- 辅助任务拥有独立 fallback 链，不受 `model.fallbacks` 影响；主模型故障时压缩仍可用。
- 当前接入的是 `compression`：Runner 的上下文压缩摘要使用该目标，并按目标 Info 计算成本与写入 `usage_events`；子 session 的下一次对话仍使用主模型。
- 未配置该任务时继承主目标，行为与 M3-03 前一致。
- `base_url`/`api_key_env` 在 auxiliary 中是保留字段，配置后校验报错；凭据始终来自对应 provider。

## 3. Responses 请求映射

| 统一模型 | Responses input item |
|---|---|
| user 文本/图片 | `{type:"message", role:"user", content:[{type:"input_text"},{type:"input_image", image_url}]}` |
| assistant 文本 | `{type:"message", role:"assistant", content:[{type:"output_text"}], id?}` |
| assistant 工具调用 | `{type:"function_call", id?, call_id, name, arguments}` |
| tool 结果 | `{type:"function_call_output", call_id, output}` |
| tools | 扁平 `{type:"function", name, description, parameters}` |

- system blocks 按顺序用空行拼接为顶层 `instructions`，不进入 input items。
- 图片只支持 user 输入；支持 http(s) URL、data URI 或原始 base64 + MIME。只有本地路径的图片会被拒绝（adapter 从不读本地文件）。
- tool 参数必须是合法 JSON object；空参数写 `{}`。
- `Request.CacheKey` 映射为 `prompt_cache_key`；为空时省略。

### 3.1 item id 保留

响应中的 message/function_call item id 写入 assistant 消息：

```json
{
  "openai_responses_items": {
    "message_ids": ["msg_..."],
    "function_call_ids": {"call_abc": "fc_..."}
  }
}
```

下一轮重放 assistant 消息时带回首轮 id，保证 reasoning/tool continuation 稳定。`Extras` 缺失或损坏时按无 id 重放：id 是优化项，消息内容才是权威数据。

### 3.2 SSE 与降级

支持的事件：

| 事件 | 处理 |
|---|---|
| `response.output_text.delta` | 实时发出文本增量 |
| `response.refusal.delta` | 作为文本增量发出 |
| `response.reasoning_summary_text.delta` / `response.reasoning_text.delta` | 实时发出发推理增量 |
| `response.completed` / `response.incomplete` | 统一走 `convertResponse` 组装最终消息 |
| `response.failed` | 转为类型化 provider 错误 |
| `error` | 转为类型化 provider 错误 |
| `response.created` / `in_progress` / `output_item.*` | 忽略（终态事件才携带完整输出） |

- 端点返回非 `text/event-stream` 时直接按普通 JSON 响应解析。
- 流在尚无可见文本/推理之前失败时，适配器重试一次非流式请求；已产生可见输出、调用方取消或超时则不重试。
- 终态事件缺失、`response.failed` 或任何协议错误都作为 `EventError` 交付，调用方只会看到恰好一个 `EventCompleted` 或 `EventError`。

## 4. fallback 语义

可回退错误：

| 错误码 | 可回退 |
|---|---|
| `UNAUTHORIZED` / `FORBIDDEN` | 是（凭据问题，切 provider/key） |
| `RATE_LIMITED` | 是 |
| `TIMEOUT` / `UNAVAILABLE` | 是 |
| `PROVIDER` 且 retryable（429/5xx/overloaded/网络） | 是 |
| `PROVIDER` 非 retryable（400/schema/内容过滤） | 否 |
| `CONTEXT_OVERFLOW` / `INVALID_INPUT` / `CANCELED` | 否 |

行为：

1. 按顺序选择未熔断的目标；熔断中的目标直接跳过。
2. 目标返回可回退错误且尚未输出可见内容时，记录一次失败并尝试下一个目标。
3. 一旦观察到文本、推理或工具调用增量，不再切换，避免重复生成和重复计费。
4. 所有目标都不可用时返回 `UNAVAILABLE`；全部失败时返回最后一个错误。
5. 成功事件的 `ProviderName`/`Model`/`Info` 标注实际 serving 目标；Runner 用这些字段记录 `usage_events` 的 provider/model 与成本。
6. 只有基础设施失败（可回退错误）计入熔断；非法请求不会污染目标状态。

熔断参数固定为连续 3 次失败、冷却 60 秒（`DefaultBreakerThreshold`/`DefaultBreakerCooldown`）；成功一次清零。熔断状态在进程内共享，重启后复位。

## 5. 用量与计费

Responses usage 归一化：

```text
InputTokens     = input_tokens            // 已包含 cached tokens
CacheReadTokens = input_tokens_details.cached_tokens
OutputTokens    = output_tokens
ReasoningTokens = output_tokens_details.reasoning_tokens
```

`Pricing.Estimate` 会从 input 总数中扣除 cache 子集再分别计价，因此与 Responses 的计费口径一致；Responses 没有 cache write 计数。fallback 发生时，usage/completed 事件携带实际 provider/model/Info，Runner 据此写入正确的账单字段，而不是主模型。

## 6. 测试

- `internal/provider/openai_responses`：请求 item 映射与 item id 回放、图片 URL/data URI/本地路径拒绝、工具 schema 默认值、响应/SSE 共用组装、reasoning/refusal 增量、错误事件分类、HTTP 状态映射、非流式降级与可见输出后不降级、端点解析、密钥脱敏。
- `internal/provider/fallback_test.go`：provider 切换与 serving 元数据、可回退错误表、流中失败的前后可见输出、熔断跳过与全开、MaxTokens 收敛、构造校验。
- `internal/provider/pool_test.go`：401/403/429 轮换、5xx 不轮换、冷却/恢复、round-robin、密钥不泄漏。
- `internal/provider/router_test.go`：`SetFallbacks`/`ResolveChain`、重复/非法 spec、配置切片隔离。
- `internal/provider/factory/factory_test.go`：`openai_responses` 注册、多 key pool、fallback + auxiliary 装配、非法 fallback。
- `internal/config`：`api_key_env` 列表、`keys`、`model.fallbacks`、`auxiliary.fallbacks` 与保留字段校验、字面量密钥警告。
- `internal/agent/context_test.go`：手动压缩使用辅助目标，主 provider 0 次调用，usage 记录辅助模型与成本。

## 7. 限制

- fallback 不改变会话继续使用的默认模型：下一轮仍从主模型开始，主模型恢复后自动回归。
- 熔断与 key 冷却只在进程内，多进程/重启不共享状态。
- 没有指数退避重试；单次请求内的可重试错误直接走 fallback（`openai_chat` 的传输错误仍由其自身重试）。
- 辅助路由目前只接入了压缩摘要；标题、vision、审批评估等任务尚未使用。
- Responses adapter 不实现 server-side tools、remote MCP、files API、background mode 与 stored responses。
- `prompt_cache_key` 完全交给调用方；当前 Runner 不自动生成稳定缓存键。
