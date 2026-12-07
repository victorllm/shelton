# Provider 配置

> Shelton 通过 provider adapter 访问模型。当前支持 OpenAI Chat Completions、
> OpenAI Responses 与 Anthropic Messages。所有类型都支持 SSE 流式；流在产生可见
> 输出前失败时会单次回退为普通 JSON 请求。

## 1. 模型 spec 与 provider 解析

`model.default` 和 `model.fallbacks` 使用以下形式：

- `provider/model`：显式 provider 前缀优先；
- 裸模型 id：路由到默认 provider；
- 模型 id 本身含 `/`（如 `anthropic/claude-sonnet-4.6`）时，只要第一段不是已注册
  provider，就整体作为默认 provider 的模型 id；
- 已注册的 alias 也可使用。

```yaml
model:
  default: openrouter/anthropic/claude-sonnet-4.6
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
```

这里把请求发给 `openrouter` provider，模型名是
`anthropic/claude-sonnet-4.6`（OpenRouter 的模型 id）。

内置模型目录只收录部分模型；未收录模型使用保守的 32k 上下文 / 8k 输出元数据。
可以用 `model.max_output_tokens` 调整输出上限；上下文窗口元数据不开放单独配置。

## 2. 三种 provider 类型

### 2.1 `openai_chat`

```yaml
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
```

- 端点：`<base_url>/chat/completions`；
- `base_url` 为空时使用 `https://api.openai.com/v1`；
- 支持 system/user/assistant/tool 消息、文本与图片 URL、工具调用、SSE 与 JSON；
- 适配 OpenAI、OpenRouter、vLLM、LM Studio、Ollama 的 OpenAI-compatible 接口等。

注意：adapter 不会自动补 `/v1`。如果端点需要 `/v1/chat/completions`，把
`base_url` 写成 `https://host/v1`；如果代理直接暴露 `/chat/completions`，写裸域名。

### 2.2 `openai_responses`

```yaml
providers:
  openai:
    type: openai_responses
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
```

端点解析：

| `base_url` | 实际请求 |
|---|---|
| 空 | `https://api.openai.com/v1/responses` |
| `https://host` | `https://host/v1/responses` |
| `https://host/v1` | `https://host/v1/responses` |
| `https://host/v1/responses` | 原样使用 |

行为：

- system 合并为 `instructions`；
- user/assistant/tool 转为 input items（`input_text`、`input_image`、
  `output_text`、`function_call`、`function_call_output`）；
- 扁平 function tools；
- `prompt_cache_key` 与 `store: false`；
- message/function_call item id 保存在消息 extras 中，后续轮次回放；
- 支持 text/refusal/reasoning delta、`completed`/`incomplete`/`failed`/`error`；
- usage 归一化为 input（含 cached）/cache read/output/reasoning。

不实现 server-side tools、remote MCP、files API、background mode 与 stored
responses。

### 2.3 `anthropic_messages`

```yaml
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
    cache_ttl: 5m
```

端点解析：

| `base_url` | 实际请求 |
|---|---|
| 空 | `https://api.anthropic.com/v1/messages` |
| `https://host` | `https://host/v1/messages` |
| `https://host/v1` | `https://host/v1/messages` |
| `https://host/v1/messages` | 原样使用 |

行为：

- 请求头 `x-api-key` + `anthropic-version: 2023-06-01`；
- system 转为 text blocks，最后一个 cacheable block 打 `cache_control`；
- 最后一个 tool definition 与历史尾部各打一个断点，每请求最多 3 个（API 上限 4）；
- assistant 的 `thinking`/`redacted_thinking` 块按原始顺序保存在消息 extras，
  后续轮次优先重放；签名缺失的块不重放；
- `tool_use`/`tool_result` 转换，连续 tool 消息合并为单个 user 消息的 result 块；
- `cache_ttl` 仅支持 `5m`（默认）与 `1h`；
- usage 归一化为 input 总量（含 cache write/read），并保留 cache read/write 子集。

不实现 Anthropic server tools、citations、files API 与 message batches。

## 3. API key

### 3.1 单一 key

```yaml
api_key_env: OPENROUTER_API_KEY
```

```bash
# ~/.shelton/.env
OPENROUTER_API_KEY=...
```

变量从进程环境或 `.env` 读取；缺失时启动报错，错误只显示变量名。完全不配置
`api_key_env`/`api_key`/`keys` 时按无认证端点处理（适合本地服务）。

### 3.2 多 key credential pool

```yaml
api_key_env: [OPENAI_API_KEY, OPENAI_API_KEY_BACKUP]
# 或
keys: ["sk-...", "sk-..."]
```

- 选择策略：least-recently-failed + round-robin；
- 401/403/429：轮换到下一个 key，并将失败的 key 冷却 60 秒；
- 5xx/超时：不换 key，交给 fallback 链；
- 所有 key 都在冷却时返回 `UNAVAILABLE`；
- pool 的 `String()`/统计不包含 key；
- 冷却只在进程内，重启复位。

字面量 `keys` 会触发配置警告；优先使用环境变量。

### 3.3 base URL 约束

所有 provider 的 `base_url`：

- 必须是 `http` 或 `https`；
- 必须有 host；
- 不允许 userinfo（`https://user:pass@host`）；
- 不允许 query 或 fragment；
- 末尾 `/` 会被去掉。

## 3.4 模型目录、超时与重试

内置目录之外的模型用 `model.metadata` 覆盖；Provider 可设置
`timeout_seconds`、`stream_idle_timeout_seconds` 与 `retry.*`。重试只发生在
可见文本/推理/工具调用之前，尊重 `Retry-After`，默认关闭（`max_attempts=1`）。
详见 [models.md](./models.md)。

## 4. Fallback 链

```yaml
model:
  default: openrouter/anthropic/claude-sonnet-4.6
  fallbacks:
    - openrouter/deepseek/deepseek-chat
    - local/qwen3-8b
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
  local:
    type: openai_chat
    base_url: http://127.0.0.1:8000/v1
```

按配置顺序尝试。可回退的错误：

- 429；
- 5xx；
- 认证/权限错误；
- 超时；
- provider `UNAVAILABLE`。

不回退：

- 非 retryable provider 错误；
- 上下文超限；
- 无效请求；
- 已取消的请求。

其他行为：

- 连续 3 次可回退失败触发 60 秒熔断；成功后清零；
- 全部 provider 熔断时返回 `UNAVAILABLE`；
- 切换时改写请求 model，并按目标模型的 `MaxOutputTokens` 收敛；
- 成功事件标注实际 provider/model 与 Info；
- 已经产生可见输出后不再切换；
- fallback 不改变会话默认模型：下一轮仍从主模型开始；
- 链本身不做指数退避重试。

## 5. 辅助任务路由

```yaml
auxiliary:
  compression:
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
    fallbacks:
      - local/qwen3-8b
```

辅助任务有独立 fallback 链，不受 `model.fallbacks` 影响。`compression` 已接入
上下文压缩，`title` 接入 v1.4 自动会话标题（未配置时使用确定性标题），
`curator` 为可选审查。辅助任务不改变主会话模型。

## 5.1 诊断与上下文

`shelton doctor` 会报告默认模型的 provider/model、元数据来源、上下文窗口、
最大输出与定价状态；`doctor --connectivity` 使用 256 token/30s 探测并接受
thinking-only 响应。`session show` 输出当前活动段的只读上下文估算。

## 6. 定价与 usage

```yaml
model:
  pricing:
    openrouter/anthropic/claude-sonnet-4.6:
      input_per_million: 3
      output_per_million: 15
      cache_read_per_million: 0.30
      cache_write_per_million: 3.75
```

- 单位：USD / 百万 token；
- 输入总量已包含缓存 token，计费时先减去 cache read/write，再按各自费率计算；
- 成本按 micro-dollar 取舍；
- 未配置价格的模型仍记录 token，成本为 0；
- 修改价格只影响后续调用；
- `shelton usage` 聚合 token 与估算成本，Dashboard 也展示。

## 7. 流式与超时

- 默认请求 SSE；服务返回普通 JSON 时按非流式处理；
- 流在产生任何可见文本/推理前失败时，单次回退非流式请求；
- 已产生可见输出后不再重试；
- 当前由单一 120 秒超时覆盖整个响应，连接/首字节/流空闲的分层超时尚未实现。

## 8. 诊断

```bash
shelton config check
shelton doctor --connectivity
```

`doctor --connectivity` 会向默认模型发一次最小请求，可能产生少量费用。日志中
的 provider 错误会脱敏 API key。

常见问题：

| 现象 | 排查 |
|---|---|
| 401/403 | `.env` 变量名是否与 `api_key_env` 一致；key 是否过期 |
| 404 | `base_url` 是否缺少 `/v1` 或多了错误路径；模型 id 是否正确 |
| 429 | 触发限流；配置 fallback 或多 key，或降低并发 |
| `context_length_exceeded` | 降低 `max_output_tokens`、使用 `/compact` 或换更大窗口模型 |
| 模型不存在 | `model.default` 的 provider 前缀与模型 id 是否匹配 |
| 响应一直不结束 | 检查网络/代理；当前只有 120 秒总超时 |

更多运行期错误见 [troubleshooting.md](./troubleshooting.md)。
