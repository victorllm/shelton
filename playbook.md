# Shelton Playbook

## DeepSeek 工具调用 JSON 被输出上限截断（2026-12-04）

### 现象

ACP/Paseo 会话中的 turn 运行多轮后失败：

```text
invalid assistant message: tool call 0 has malformed JSON arguments
code: -32603
```

日志（`~/.shelton/logs/shelton.log`）同时可见：

```text
turn failed ... iterations=28 ... error="openai_chat.response: provider_error:
invalid assistant message: tool call 0 has malformed JSON arguments"
summary provider failed; using deterministic summary
  ... The supported API model names are deepseek-flash, deepseek-v4-pro,
      but you passed deepseek/deepseek-chat
```

### 根因

1. `model.max_output_tokens: 8192` 是**输出总预算**；DeepSeek thinking 模式的
   reasoning token 也计入其中。生成较大的脚本/命令时在 8,192 token 处被截断
   （`finish_reason=length`），tool call 的 JSON 字符串未闭合，Shelton 拒绝
   组装 assistant 消息。
2. `deepseek-flash` 不在内置模型目录中，Shelton 按保守值 32K 上下文 / 8K 输出
   处理，导致会话在 ~16K token 就频繁压缩。
3. `auxiliary.compression` / `title` 配置了 DeepSeek 不支持的
   `deepseek/deepseek-chat`，压缩摘要请求返回 HTTP 400，退化为确定性摘要，
   进一步降低上下文质量。

### 修复

代码（`9fcdd4f`）：

- `internal/provider/catalog.go`：新增 `deepseek-flash`、`deepseek-v4-pro`
  目录项（1M 上下文、384K 输出、tools/reasoning/streaming）。
- `internal/provider/openai_chat/response.go`、`stream.go`：tool call 参数
  解析失败时附带 `finish_reason`；`length`/`max_tokens` 明确提示输出被截断，
  建议提高 `model.max_output_tokens` 或拆分任务；不回显原始参数。
- `internal/provider/openai_chat/stream.go`：拼接后的参数 JSON 非法时，若最后
  一个分片是完整 JSON 对象且此前每个分片都是它的前缀，则采用最后快照。用于
  兼容重复发送“累计参数”的端点；正常增量流不受影响。
- 新增截断、累计参数、增量参数和非流式响应路径的回归测试。

本地配置（`~/.shelton/config.yaml`）：

```yaml
model:
  default: deepseek-flash
  fallbacks:
    - deepseek-v4-pro
  max_output_tokens: 32768
  pricing:
    deepseek-flash:
      input_per_million: 0.30
      output_per_million: 1.20
      cache_read_per_million: 0.006
    deepseek-v4-pro:
      input_per_million: 1.32
      output_per_million: 3.96
      cache_read_per_million: 0.044

auxiliary:
  compression:
    provider: openrouter
    model: deepseek-flash
  title:
    provider: openrouter
    model: deepseek-flash
```

### 部署步骤

```bash
make check
cp -p ~/.local/bin/shelton ~/.local/bin/shelton.v1.2.1.bak
install -m 0755 bin/shelton ~/.local/bin/shelton
systemctl --user restart shelton.service
shelton doctor --home ~/.shelton
curl -s --unix-socket ~/.shelton/run/shelton.sock http://localhost/healthz
```

验证：真实最小对话返回 `SHELTON_OK`（证明新目录与 32K 输出预算在真实端点上
生效）；`/healthz` 全部 `ok`。原失败会话保持 `idle`，可直接重试。

### 排查要点

- 看到 `malformed JSON arguments` 先查 `finish_reason`；若为 `length`，优先
  提高输出预算，而不是怀疑工具或数据库。
- 检查日志中是否出现 `summary provider failed`；辅助模型名必须属于当前
  provider 支持的模型列表。
- 修改 `model.default`/fallbacks/auxiliary 后，用 `config check` 加一次真实
  最小对话验证模型解析；重启 `serve` 会让 Paseo 等 ACP 客户端断开重连。
- 备份二进制位于 `~/.local/bin/shelton.v1.2.1.bak`，可用于回滚。

## 编辑器重启后 ACP 会话无法恢复（2026-12-04）

### 现象

Paseo 等 ACP 客户端在编辑器或 `shelton acp` 进程重启后报：

```text
acp does not support ACP session resume
```

### 根因

- ACP session 只保存在 `shelton acp` 进程内；`initialize` 未广告
  `loadSession`，客户端重启后没有恢复入口。
- 会话本身已持久化在 SQLite（`acp:local:<hex>`），缺的是从持久绑定恢复
  ACP 会话并重建编辑器时间线的只读路径。
- 不能直接用 `GET /local/sessions/{key}` 探测，因为该端点会为未知 key
  **创建空会话**。

### 修复（M7-07）

- `initialize` 广告 `loadSession: true`，新增 `session/load`：
  `acp_<32 小写 hex>` 严格映射为 `acp:local:<hex>`，`cwd`/`mcpServers`
  与 `session/new` 同校验。
- 先用只读 `GET /local/sessions/{key}/exists` 探测持久绑定：未知 id 返回
  `-32602` 且不创建会话；旧 serve 无该端点（404）返回 `-32001`。
- 按时间顺序重放最近 100 条 user/assistant 展示消息
  （`user_message_chunk`/`agent_message_chunk`，每条 ≤4 KiB），随后返回
  `{}`；工具调用、审批与更早/已压缩历史不重放；同进程重复 load 不二次重放。
- Local API 新增只读 exists 端点与 `messages?max_text_bytes` 展示截断
  （先复制切片再截断，不改存储）；ACP 侧对旧 runtime 再做 rune 安全截断。
- 真实 `serve`+`acp` E2E 增加“ACP 重启后用同一 sessionId 加载并重放历史”
  断言。

### 验证

```bash
make check       # fmt/vet/test/全量 -race/build
make m6-gate     # ACP demo + v1.1 互开
```

Markdown 链接/围栏检查通过；零迁移，schema 保持 v5。

### 排查要点

- 先确认连接的 `serve` 已是含 M7-07 的版本并重启；旧运行时返回 `-32001`。
- `sessionId` 必须是 `acp_<32 小写 hex>`；`cwd` 必须等于该 session 保存的
  workspace（M7-08 起一个 runtime 可服务多个项目目录，旧版本则等于 runtime
  workspace）。
- 恢复只重建最近展示历史，不是断线事件补偿；工具调用与审批不会重放。
- 更早历史或完整会话仍可用 `shelton attach --session acp:local:<hex>` 或
  `session_search` 查看。
