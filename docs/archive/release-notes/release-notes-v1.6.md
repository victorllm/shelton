# v1.6 发布说明：模型与上下文韧性

> 状态：已发布（2026-12-07；tag `v1.6.0` → `7c4cf69`，Release run
> `47823294043`；GitHub Release 7 资产与 GHCR `v1.6.0`/`latest`）。零迁移，
> schema 仍为 v5。

## 亮点

- **模型元数据可控**：新增 `model.metadata`，按 provider/model、裸模型或
  alias 覆盖上下文窗口、最大输出与工具/视觉/推理/流式能力；内置目录补充
  Claude 5 家族。未知模型回退保守 32k/8k，不再静默使用错误窗口。
- **Provider 超时与重试**：总超时、SSE 空闲 watchdog、可见输出前有界重试；
  尊重 `Retry-After`，已输出内容不重放。默认 `max_attempts=1`，保持 v1.5
  行为，显式配置后启用。
- **诊断不再误报**：`doctor` 新增模型元数据/定价检查；`--connectivity`
  使用 256 token/30s 探测并接受 thinking-only 响应，DeepSeek 思考模型不再
  因“无可见文本”被误判。
- **上下文与服务韧性**：`session show` 显示只读上下文估算；gateway 成功
  turn 后达到 `context.gateway_threshold` 时后台压缩，长会话下一轮不再同步
  等待压缩；`0` 可关闭。

## 配置变更

```yaml
model:
  metadata:
    local/qwen3-32b:
      context_window: 131072
      max_output_tokens: 16384
      supports_tools: true
providers:
  local:
    timeout_seconds: 180
    stream_idle_timeout_seconds: 60
    retry:
      max_attempts: 3
      initial_backoff_ms: 500
      max_backoff_ms: 5000
context:
  gateway_threshold: 0.85   # 0 关闭后台压缩
```

详见 [models.md](./models.md) 与 [configuration.md](./configuration.md)。

## 升级与回滚

- 数据库 schema 仍为 v5，可原地升级；建议先 `shelton backup`。
- 回滚到 v1.5 前，从 `config.yaml` 删除 `model.metadata`、
  `providers.*.timeout_seconds`、`providers.*.stream_idle_timeout_seconds`
  与 `providers.*.retry`，否则 v1.5 的严格 YAML 校验会拒绝启动。
- `context.gateway_threshold=0` 是 v1.6 新增语义；v1.5 会把它视为非法值。

## 已知限制

- 上下文估算按 rune，不是精确 tokenizer；`session show` 的百分比用于趋势，
  不作为计费依据。
- 后台压缩只覆盖 gateway/telegram/webhook；CLI/cron/subagent 仍用 preflight
  或手动 `/compact`。
- 重试只在进程内；重试耗尽后进入现有 fallback/熔断链。
- `make m10-gate` 的 v1.5 互开需要本地存在 `v1.5.0` tag；缺失时明确 SKIPPED。

## 验证

- `make check`（fmt/vet/test/全量 `-race`/build）通过。
- `make m10-gate`：`TestM10GateDemo` 0.84s、`TestM10VersionInterop` 0.82s。
- 零迁移；schema v5；无已知 P0。
- 真实公网 provider、Telegram/Webhook、Docker/macOS/Windows 与 72h soak
  仍需发布日人工验收。
