# Web chat shell

> 状态：当前功能文档（自 v1.2/M6-03 引入；当前版本 v1.33.0）。浏览器聊天面板
> 位于既有 Dashboard 静态外壳内，只通过 Local API 与运行中的 `shelton serve`
> 通信。

## 1. 它是什么

`http://<listen>/dashboard/` 的 **Chat** 标签页提供一个最小可用的浏览器聊天
入口，复用 Dashboard 的 bearer token、页面外壳与 CSP。它不打开 SQLite、不取
profile 锁、不启动第二个 runtime；所有 turn、工具、审批和持久化都由
`shelton serve` 完成。

适合的场景：

- 在同一台机器上临时使用浏览器与 agent 对话；
- 观察流式文本、工具活动与审批卡片；
- 在 CLI/attach 之外验证同一 session key 的多入口连续性。

不适合：公网暴露、多用户、富文本/图片 UI。TCP listener 仍只接受回环地址。

## 2. 启动与连接

```bash
shelton serve --listen tcp://127.0.0.1:7788
# 另一个终端
cat "$SHELTON_HOME/run/api.token"
```

浏览器打开 `http://127.0.0.1:7788/dashboard/`，在 token 对话框中粘贴
`run/api.token` 的内容。token 只保存在当前标签页的 `sessionStorage`
（键 `shelton.token`），刷新页面后仍在，关闭标签页即清除；不使用 cookie、
`localStorage` 或 URL 参数。

连接后 Chat 面板会：

1. 调用 `GET /local/health`，读取 `features` 与 `workspace`；
2. 调用 `GET /local/sessions/{key}` 与 `GET /local/sessions/{key}/messages?limit=100`
   加载当前段历史；
3. 用 `fetch` + `Authorization: Bearer` 读取 `GET /local/events?session={key}`
   的 SSE（不使用 `EventSource`，因此可以带认证头）。

## 3. Session key

默认 key 是 `web:local:default`。输入框允许切换，但必须满足
`internal/session` 的规则：

- 非空、≤200 字节；
- 至少两段，以 `:` 分隔；
- 每段只允许 `A-Z a-z 0-9 . _ -`。

非法 key 在客户端直接拒绝，不会发请求。切换 key 会中止旧 SSE、清空内存中的
turn/审批状态并重新加载历史；不同 key 的会话互不影响。

> 同一个 key 也可以被 `shelton attach --session web:local:default` 使用。两个
> 前端同时附着时，turn 串行仍由 SessionActor 保证；历史以 SQLite 为准。

## 4. 发送语义（重要）

### 4.1 控制面开启（`gateway.control_plane.enabled=true`，默认）

普通文本、`/skill args` 和内置斜杠命令都提交到：

```text
POST /local/sessions/{key}/commands
{"text": "...", "queue": false}
```

服务端 `CommandService` 返回四种 outcome：

| outcome | 前端行为 |
|---|---|
| `message` / `skill` | 消息已由命令端点提交给 runtime；前端只追加本地 user 气泡并等待 SSE。**绝不再次 POST `/messages`**，否则同一 turn 会执行两次。 |
| `handled` | 展示 `text` 回复；若 `session_id` 变化（如 `/new`），清空 transcript。 |
| `rejected` | 展示拒绝原因；不进入模型。 |

运行中再次发送普通消息时，客户端要求勾选 “Queue while a turn is running”
或先 Stop；斜杠命令仍可直接发送（审批/状态/停止类命令旁路运行守卫）。

控制面共享命令面还提供 `/skills`、`/memory`（只读）、`/skills reload` 与
`/model [name]`（仅 idle，下一轮生效）；ACP 与 Web chat 自动继承，无需前端
额外实现。`/resume` 不进入命令面，继续使用 `chat --resume` 或
`attach --resume`。

### 4.2 控制面关闭（降级路径）

`GET /local/health` 不再广告 `control_plane`，面板显示 `legacy` badge：

- 普通文本走 `POST /local/sessions/{key}/messages`；
- 斜杠命令在客户端直接拒绝，并提示控制面已关闭；不尝试解析或转发；
- 审批、停止、新会话仍通过既有 `/local/approvals/*`、`/stop`、`/new` 端点。

这条路径用于回滚/兼容验证，功能上等价于 v1.0 的本地同步协议。

## 5. 事件与渲染

SSE 只作为**实时提示**，不作为持久事实来源。每个 turn 结束、连接恢复或切换
key 后都会重新拉取历史，因此丢失的帧不会造成永久缺失。

| 事件 | 渲染 |
|---|---|
| `turn.started` | 创建 assistant turn 卡片，状态 Running |
| `model.delta` | 追加 assistant 文本 |
| `model.reasoning` | 折叠的 Thinking 区域 |
| `tool.started/progress/finished` | 折叠的 Tool activity 行，输出截断到 8 KiB |
| `approval.requested` | 审批卡片：命令、风险、原因；按钮 Allow once / Allow session / Deny |
| `approval.resolved` | 标记卡片已解决并禁用按钮 |
| `context.compressed` | 提示已切换到新的 child session 段 |
| `turn.finished` | 状态 `completed`/`canceled`/`failed`/`budget_exceeded`/`unknown`，随后重拉历史 |
| `session.error` | 错误条与失败状态 |

SSE 断线后以 1s→5s 指数退避重连，先重拉历史再重新订阅；页面不可见时也会在
`turn.finished` 后刷新历史，不依赖后台标签页的定时器精度。

审批决策只提供 **once / session / deny**（不提供两步 `always` + `confirm`）。
服务端仍以 `(sessionKey, principalID, approvalID)` 校验；返回 404/409 时前端
按“已在别处处理”结束卡片。审批超时仍由服务端 fail-closed。

## 6. 安全边界

- token 只进 `sessionStorage`，不出现在 URL、cookie、`localStorage`、日志或
  DOM 文本中（token 对话框使用 `type=password`）。
- 所有模型/工具/命令文本都用 `textContent` 或 `<pre>` 渲染；静态扫描禁止
  `innerHTML`/`insertAdjacentHTML`/`outerHTML`/`document.write`。
- 页面不加载第三方脚本；CSP 为 `default-src 'none'; script-src 'self'; ...;
  connect-src 'self'`，`frame-ancestors 'none'`，`nosniff`。
- 不使用 `EventSource`（无法带 Authorization），改用 `fetch` 流。
- 前端不直接访问 SQLite、不读取 profile 文件；workspace 路径只从
  `/local/health` 的 `workspace` 字段展示。
- 输入上限 64 KiB（与 CommandService/ACP 一致），空消息客户端拒绝。
- 控制面关闭时斜杠命令不会退化为模型输入。

## 7. 测试与验收

自动化：

```bash
go test ./internal/dashboard/ -count=1 -v          # 静态资源/CSP/禁止 innerHTML 扫描
go test ./internal/localapi/ -count=1 -v           # feature/降级/fake command runtime
go test ./cmd/shelton -run TestWebChatBrowserSmoke -count=1 -v   # 默认 skip
```

浏览器回环验收（opt-in，需要本机 Chrome/Chromium）：

```bash
SHELTON_WEB_BROWSER_SMOKE=1 \
  go test ./cmd/shelton -run TestWebChatBrowserSmoke -count=1 -v
```

测试构建真实二进制，以 `serve --listen tcp://127.0.0.1:<port>` + fake
OpenAI-compatible provider 运行，并用 Chrome DevTools pipe 驱动真实 headless
浏览器。覆盖：

- **控制面路径**：token 对话框 → Chat → `/commands` 提交 → SSE 文本 →
  `terminal` 审批卡（Allow once）→ 工具执行 → 最终回复 → New session →
  慢 turn Stop（provider 观察到请求被取消）；
- **降级路径**：`gateway.control_plane.enabled=false` → `legacy` badge →
  `/messages` 提交与回复 → 斜杠命令被客户端拒绝；
- **不重复提交**：控制面路径 provider 恰好收到 3 次请求（工具调用、最终回复、
  慢 turn），其中工具调用 1 次；若前端在 `message` outcome 后再调 `/messages`，
  请求数与审批卡数量都会增加。

本地记录（2026-12-03，Linux，Chrome 152.0.7977.64）：

```text
--- PASS: TestWebChatBrowserSmoke (4.29s)
    --- PASS: TestWebChatBrowserSmoke/control_plane (2.28s)
    --- PASS: TestWebChatBrowserSmoke/control_plane_disabled (1.05s)
```

## 8. 已知限制

- 支持安全的 Markdown 子集：标题、段落、粗体/斜体/删除线、行内代码、围栏代码块、列表、引用、分隔线、链接和简单表格；不改写原始消息存储。
- 不渲染图片、原始 HTML 或外部嵌入；链接只允许同源、`http`、`https` 和 `mailto`，并以新标签打开。
- 流式输出期间以纯文本显示，turn 完成后替换为渲染后的 Markdown。
- 输出区随消息内容增长，超过约 60vh 或 560px 后在内部滚动；输入区跟随在输出区之后。
- 历史固定最多 100 条（`?limit=100`）；更早内容用 Sessions 页或
  `session_search` 查看。
- 同一页面只跟随一个 session key；没有会话列表/多标签 UI。
- SSE 丢失的中间帧不会逐条补齐，只保证 turn 结束后历史一致。
- 审批只暴露 once/session/deny，不暴露 `always` + `confirm` 两步流程。
- Web 入口仍属于 v1.0 本地同步边界：不写 `gateway_inbox`/`gateway_outbox`，
  不参与外部渠道的持久重试；见 design.md §26.18.9。
- 需要回环 TCP；Unix socket 模式仅供 CLI/curl，浏览器无法直接使用。
- 不做浏览器视觉回归；验收脚本断言 DOM 文本与真实网络行为。
