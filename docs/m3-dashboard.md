# M3-05 Web Dashboard

Shelton Dashboard 是嵌入单二进制的本地运维界面，用只读页面查看会话、记忆、技能、cron、配置、审计日志、用量与健康状态，并对 cron 提供确认后的暂停/恢复/立即运行操作。

## 打开方式

Dashboard 与本地 API 共用同一个监听器，没有独立端口：

```bash
# 浏览器可访问的入口：仅回环 TCP，随机 bearer token 写入 0600 文件
./bin/shelton serve --listen tcp://127.0.0.1:7788
# 打开 http://127.0.0.1:7788/dashboard/

# 查看 token；不要把 token 贴进日志或截图
cat "${SHELTON_HOME:-$HOME/.shelton}/run/api.token"
```

首次打开会弹出 Token 对话框。粘贴 token 后，它只保存在当前浏览器标签页的 `sessionStorage`，刷新同标签页仍可用，关闭标签页即清除；页面不会再次显示 token。命名 profile 的 token 位于 `<home>/profiles/<name>/run/api.token`。

默认的 Unix socket 模式同样挂载 `/dashboard/`，但浏览器不能直接连接 Unix socket。需要浏览器访问时使用上面的回环 TCP 模式；`shelton attach` 继续使用 Unix socket 时无需 token。

## 页面

| 页面 | 内容 | 数据来源 |
|---|---|---|
| Overview | 总体健康、最近用量 | `/healthz`、`/local/dashboard/usage` |
| Sessions | 每个 conversation 一行，显示稳定 session id（优先 v1.4 自动标题，回退 title/id）；点开查看最近 transcript、token/成本；绑定中的会话可实时跟随 SSE | `store.ListSessions`、`store.RecentMessages`、`/local/events` |
| Memory | `MEMORY.md` 与 `USER.md` 的条目、字符上限与百分比 | memory manager |
| Skills | 已发现技能、类别、版本、来源、只读标记与标签 | skill manager |
| Cron | 任务、下一次/上次运行、最近状态；确认后暂停/恢复/立即运行，并查看最近运行 | cron service |
| Usage | 按模型/UTC 日期/会话聚合；支持 since/until/model/session 过滤 | `usage_events` |
| Logs | 最新每日 JSONL 审计文件的最近事件 | `logging.audit_file` |
| Config | 模型、provider、auxiliary 路由与各子系统限制的只读安全视图 | 已加载配置 |
| Health | `/healthz` 的逐项检查 | localapi health reporter |

Sessions 详情在 v1.12 提供 Resume / Fork / Archive：Resume 会把 Chat 切换到目标
session key；Fork 创建独立 conversation；Archive 隐藏但保留历史。archived
conversation 不会出现在默认列表；Sessions 面板支持 include-archived 过滤，
也可使用 `shelton session list --include-archived` 与 `session unarchive`。

会话详情固定最多返回最新 500 条消息（页面默认 300 条）；超出时标记 `truncated`。工具调用消息只显示工具名摘要，不渲染原始参数。消息、技能描述、cron 输出与错误都会再经过凭据脱敏和有界截断。

用户与 assistant 消息使用安全的 Markdown 子集渲染（标题、列表、代码块、引用、链接、表格等），全部通过 DOM 文本节点构建，不使用 `innerHTML`；原始 HTML、图片和外部嵌入不渲染。窗口内的流式输出在 turn 完成后转换为 Markdown。

## 导航与布局

Dashboard 是固定应用外壳，不是把所有页面纵向堆在一个长文档里：

- 默认页面是 Chat（`#/chat`）；桌面端使用分组侧边栏，按 Workspace、
  Knowledge、Automation、Observe、System 分组；
- 侧边栏显示最近会话和连接/版本状态；
- 移动端侧边栏变为抽屉，底部导航提供 Chat、Sessions、Overview 和 More；
- 所有页面使用 hash 路由：`#/overview`、`#/chat`、`#/sessions` 等；
- 刷新、浏览器前进/后退和直接打开 hash 都能恢复当前页面；
- 页面本身不滚动，只有当前 panel 或表格/聊天记录内部滚动；
- Overview 使用两栏卡片；Sessions 使用左侧列表、右侧详情；
- Chat 的消息区独立滚动，输入区固定在 panel 底部；
- Cron 的 job 列表与运行记录分栏显示；
- 移动端把分栏折叠为单列，并保留键盘可访问的 tab 切换；
- 移动端 Sessions 使用列表/详情单页切换，点击会话进入详情，Close 返回列表；
- 移动端表格自动转换为带字段标签的卡片列表，避免横向滚动；
- 移动端隐藏多余的副标题、压缩表单并适配安全区域和软键盘。

## 数据 API

静态页面在 `web/static/`，通过 `go:embed` 编入二进制：

- `GET /dashboard/`、`/dashboard/index.html`、`/dashboard/app.js`、`/dashboard/style.css`
- `GET /local/dashboard/sessions?limit=`
- `GET /local/dashboard/sessions/{id}?limit=`
- `GET /local/dashboard/memory`
- `GET /local/dashboard/skills`
- `GET /local/dashboard/cron`
- `GET /local/dashboard/cron/{id}/runs?limit=`
- `POST /local/dashboard/cron/{id}/pause`
- `POST /local/dashboard/cron/{id}/resume`
- `POST /local/dashboard/cron/{id}/run`
- `GET /local/dashboard/config`
- `GET /local/dashboard/logs?limit=`
- `GET /local/dashboard/usage?since=&until=&session=&model=`

时间参数接受 RFC3339、`YYYY-MM-DD` 或 Unix 秒。`limit` 由服务端夹紧（会话 1–200，transcript 1–500，日志 1–500）。

## 安全模型

- **静态外壳无数据且公开**：浏览器导航不能带 `Authorization`，所以外壳必须先能在 token 输入前加载。外壳只含 HTML/CSS/JS，不含会话、配置或密钥。
- **数据 API 继承本地 API 认证**：TCP 模式下所有 `/local/dashboard/...` 请求必须带 `Authorization: Bearer <token>`；错误 token 返回 401。Unix socket 模式依赖文件权限，与现有 local API 一致。
- **secret-free 配置视图**：只返回 provider 的 `api_key_env` 名称、key 数量和 `has_key` 布尔值；字面量 `api_key`/`keys` 的值从不复制到响应。`/local/dashboard/config` 的测试会断言响应不含配置中的字面量密钥。
- **严格 CSP**：`default-src 'none'`、`script-src 'self'`、`style-src 'self'`、`connect-src 'self'`、`frame-ancestors 'none'`；没有 `innerHTML`、内联脚本或内联样式。静态资源 `Cache-Control: no-store`。
- **CSRF/同源**：变更请求必须带 `X-Shelton-Dashboard: 1`，`Sec-Fetch-Site` 不能是 `cross-site`，若带 `Origin` 必须与 `Host` 完全一致，且 JSON body 必须包含 `{"confirm":true}`。缺少任一条件都会被拒绝。
- **操作有审计**：cron 暂停/恢复/立即运行成功后写入 `dashboard.action` JSONL 事件（`platform=dashboard`、`job_id`、动作与 job 名）；失败也记录脱敏后的失败原因。secret 不进审计。
- **不直接打开 SQLite**：Dashboard 只依赖 `dashboard.Data` 接口，由 `app.Runtime` 实现并复用 Store、memory、skill 与 cron service；写操作只经过 cron service。

## 实时事件

会话详情页对仍绑定 key 的会话（API 以 `live:true` 标记，不暴露 key）使用稳定 session id 启动 `/local/events?session=<稳定 id>` 订阅，服务端内部解析到 key。由于浏览器 `EventSource` 不能设置 `Authorization` 头，前端使用 `fetch` 读取 SSE 流并手动解析 `event:` / `data:` 帧。可实时看到 `model.delta` 文本、工具开始/结束与 turn 结束；turn 结束后自动重新加载 transcript。未绑定或已归档的会话不提供实时流，只显示持久化消息。Dashboard JSON 不再输出 `conversation_id`、`session_key` 等内部绑定字段；完整字段白名单见 [architecture-contracts.md](./architecture-contracts.md)。

## 测试与验证

```bash
go test ./internal/dashboard/...
go test ./internal/app/ -run Dashboard
go test ./internal/store/sqlite/ -run 'ListSessions|RecentMessages|ActiveSession'
```

覆盖：

- 嵌入资源、CSP/缓存头、未知静态路径与非法方法；
- session limit 夹紧、transcript 有界读取与绑定 key 解析；
- 无 token / 错误 token 拒绝、静态外壳公开；
- 同源头、`X-Shelton-Dashboard`、`confirm` 缺失与跨源拒绝；
- 记忆/技能/cron/配置/日志/用量读取；
- transcript 与 memory 响应不含 API key；
- cron 操作写入 `dashboard.action` 并在日志页可读；
- usage 时间参数解析与错误映射。

## 限制

- 只有 cron 的暂停/恢复/立即运行可写；记忆、技能、配置与会话内容在本版只读。
- 没有多用户/RBAC；持有 token 的本地进程等价于 profile owner。
- 只显示最新一份每日审计文件；更早的 `audit-YYYY-MM-DD.jsonl` 需要用文件工具查看。
- Unicode 日志/transcript 依赖浏览器字体；无分页（每页固定上限），无全文搜索 UI。
- 配置页不展示 `SOUL.md`、`.env` 内容或任何密钥，也不允许在线修改配置。
- Dashboard 不替代 `shelton doctor`、`shelton usage` 或审计文件的完整性校验。
