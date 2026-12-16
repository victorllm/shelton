# 模型目录、超时、重试与上下文可见性

> 状态：当前功能文档（自 v1.6/M10 引入；当前版本 v1.31.0，schema v8）。本文
> 描述默认行为；配置键的完整列表见 [configuration.md](./configuration.md)，
> provider 适配器见 [providers.md](./providers.md)。

## 1. 模型目录与 `model.metadata`

Shelton 按 model spec（`provider/model`）解析模型。未知模型不会失败，但会
使用保守的 32k 上下文窗口和 8k 最大输出，并在 `doctor` 中标记为未识别。

内置目录包含当前 Claude 5 家族（100 万上下文 / 128k 输出）以及既有的
OpenAI、DeepSeek、OpenRouter 条目。未收录的模型可用 `model.metadata`
覆盖：

```yaml
model:
  default: local/qwen3-32b
  metadata:
    local/qwen3-32b:
      context_window: 131072
      max_output_tokens: 16384
      supports_tools: true
      supports_vision: false
      supports_reasoning: true
      supports_streaming: true
```

键可以是完整 `provider/model`、裸模型 id 或 alias；每个键先解析为 canonical
`provider/model`，再按该目标覆盖。解析优先级为：

1. `model.metadata` 配置覆盖；
2. 内置模型目录；
3. 保守 32k/8k 回退（`Known=false`）。

覆盖按 provider/model 隔离：`local/qwen3-32b` 的覆盖不会影响
`openrouter/qwen3-32b`。`supports_tools=false` 时 prompt 构建会拒绝向该模型
下发工具；`supports_reasoning` 只描述目录能力，不改变消息存储。

校验规则：窗口和输出必须为正；同时配置时输出不得超过窗口；能力字段为
布尔；spec 不能为空或含多余空白。`shelton config check` 会拒绝非法值。

## 2. Provider 超时与流空闲 watchdog

三个适配器（`openai_chat`、`openai_responses`、`anthropic_messages`）支持：

```yaml
providers:
  local:
    type: openai_chat
    base_url: http://127.0.0.1:11434/v1
    timeout_seconds: 180
    stream_idle_timeout_seconds: 60
```

- `timeout_seconds`：一次完整请求（含流式读取）的上限，默认 120 秒；
- `stream_idle_timeout_seconds`：SSE 两次数据之间的最长间隔，默认 120 秒。
  超过后关闭响应体并返回可重试的 `timeout` 错误，避免连接半开时永久挂死。

总超时和空闲超时是独立的：长输出可以提高总超时，同时保留较短的空闲超时
来发现停流。

## 3. 可见输出前的有界重试

```yaml
providers:
  local:
    retry:
      max_attempts: 3        # 0/1 = 不重试（默认），最大 5
      initial_backoff_ms: 500
      max_backoff_ms: 5000
```

重试只在**没有产生可见文本、推理增量或工具调用**时发生。可重试：
`429`、`5xx`、连接中断、请求超时、provider 临时不可用；不可重试：取消、
鉴权/权限、模型/参数非法、上下文溢出、非法响应。

退避为指数增长加 ±25% jitter，并尊重 `Retry-After`（秒数或 HTTP 日期），
延迟封顶 `max_backoff_ms`。一次重试成功后计数清零；重试耗尽后才进入
`model.fallbacks` 链。已经输出部分答案的流不会重放，避免重复文本或工具
副作用。

## 4. `doctor` 模型诊断

`doctor` 新增只读 `model` 检查，报告：

```text
provider/model source=builtin|config|conservative context=... output=... priced=true
```

未知元数据或未配置定价会标为 `warn`（不是启动失败）。`doctor --connectivity`
使用 256 token 的探测请求和 30 秒超时；thinking 模型只返回 reasoning、没有
可见文本时仍视为连通性正常，完全空的完成才报错。错误只包含 provider/model
和脱敏后的错误信息。

## 5. 上下文使用量

`shelton session show <session-id|key>` 在有 prompt 快照时输出只读估算：

```text
context: estimated=12370 window=100000 output=500 percent=12.4% source=prompt_snapshot+messages
```

估算使用与 preflight 压缩相同的 rune 估算器和校准器，包含系统 prompt 与
当前活动段消息；它不是精确 token 计费，也不写数据库或改变 prompt。旧会话
缺少/损坏快照时该字段省略。

## 6. 轮次间后台压缩（gateway）

```yaml
context:
  gateway_threshold: 0.85   # 0 关闭
```

gateway/telegram/webhook 会话在一个 turn 成功结束后，如果估算上下文达到
阈值且 actor 在短暂等待后仍 idle，会在后台压缩一次：

- 复用 `Actor.CompactWithReason("background")` 和既有 `CompactSession`；
- 跟随新压缩段并刷新 binding，清理旧段审批；
- 写 `context.compressed`，子段 `cache_invalidation_cause=background`；
- 新 turn、排队消息或模型切换优先；压缩冲突/失败只记录日志，不影响下一轮。

`gateway_threshold=0` 完全关闭后台压缩。preflight 阈值和同步 `/compact`
语义不变。

## 7. 已知限制

- 上下文估算按 rune + 固定开销，不是 provider 精确 tokenizer；
- 后台压缩只覆盖 gateway/telegram/webhook 来源，CLI/cron/subagent 仍使用
  preflight/手动压缩；
- 重试只在进程内生效，不持久化重试计数；重试耗尽后由 fallback/熔断接管；
- 内置目录不会自动跟随 provider 端新增模型，需要发布更新或用
  `model.metadata` 覆盖。


## 模型管理界面（v1.15）

- Local API：
  - `GET /local/models`：列出配置中可解析的模型；不返回密钥/headers；
  - `GET /local/sessions/{key}/model`：当前模型、provider、source、busy、archived、model_info、最近 turn 的 actual model/fallback；
  - `POST /local/sessions/{key}/model`：idle 时切换 active segment 模型。
- CLI：
  - `shelton model list [--json]`；
  - `/model` 命令保持兼容。
- ACP：
  - `shelton/session/model`（get/set）返回 enriched model state；
  - `shelton/models/list` 返回模型目录。
- Dashboard：
  - Chat 头部模型选择器；
  - busy/archived 时禁用切换；
  - fallback 显示实际模型，不修改 session model。
