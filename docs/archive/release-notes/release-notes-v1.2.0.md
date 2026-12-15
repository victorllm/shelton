# Shelton v1.2.0 发布说明

> 状态：已于 2026-12-03 发布。发布后 CI 发现 windows/amd64 归档无法打开
> SQLite 数据库（`invalid uri authority: C:`），已由
> [v1.2.1](./release-notes-v1.2.1.md) 修复并发布；Windows 用户请直接使用
> v1.2.1。v1.2.2 进一步加入 ACP per-session workspace 与 `session/load`；
> 请优先使用 [v1.2.2](./release-notes-v1.2.2.md)。
> 发布检查清单见 [v1.2-release-checklist.md](./v1.2-release-checklist.md)。

v1.2 是“多入口与本地连续性”版本。它在**不引入第二个 runtime、不新增数据库
迁移**的前提下，把常驻 `shelton serve` 暴露给编辑器（ACP v1）和浏览器（Web
chat），并补上 gateway 观测游标与会话 actor 的内存回收。Shelton 仍是单二进制、
单 profile、单写者的本地优先 agent。

## 亮点

- **ACP v1 编辑器桥**：`shelton acp` 通过 stdin/stdout 说 JSON-RPC 2.0，附着
  到已运行的 `serve`。支持 `initialize`、`session/new`、`session/prompt`、
  `session/update`、`session/request_permission` 与 `session/cancel`；会话 key
  为 `acp:local:<hex>`。ACP 进程不打开 SQLite、不取 profile 锁、不自动启动
  第二个 runtime；`cwd` 必须等于 runtime workspace，prompt 仅文本（≤64 KiB），
  非空 `mcpServers` 与 image/audio 块被拒绝。审批只暴露 once/session/deny，
  取消一律先停 turn 再返回 `cancelled`。
- **Web chat shell**：Dashboard 新增 Chat 面板，只经 Local API 工作。token 仅
  存 `sessionStorage`；默认 key `web:local:default` 并可校验切换；`fetch` +
  Authorization 读取 SSE；控制面开启时走 `/commands` 且 `message`/`skill`
  不重复提交 `/messages`；关闭时降级为 `/messages` 并拒绝斜杠命令。支持流式
  文本、thinking、工具活动、审批、压缩提示、Stop 与 New session，全部用
  `textContent`/`pre` 渲染。
- **本地 gateway 事件游标**：`GET /local/gateway/events` 复用
  `gateway.EventCursor`，提供 `evt_<seq>` 分页、会话过滤与 `Reset` 语义。投影
  仅含 `seq/event_id/type/channel/session_key/summary/created_at`，不含
  principal、队列 id 或 payload；控制面关闭时返回 404。它是
  `gateway_events` 的观测读取面，不是聊天消息重放或 local ack/replay。
- **Session actor LRU**：`server.session_cache_size`（默认 128）与
  `server.session_idle_timeout_seconds`（默认 45 分钟）限制常驻 actor 内存。
  只淘汰 idle、无排队、无订阅、无待审批且无未完成子 Agent 批次的会话；全部
  受保护时保留超额（软上限）并在 `/healthz` 报 `over_cap=true`。被淘汰的
  session 再次访问时从 SQLite 恢复同一 conversation/session 与历史。
- **零迁移**：v1.2 不新增/修改表、列、索引或迁移，schema 仍为 v5。v1.1 与
  v1.2 的数据库可互开；ACP/Web 只写既有 canonical 表。
- **Windows 配置 smoke 修复**：`config.example.yaml`、文档示例与测试夹具中
  引用 `${SHELTON_HOME}` 的路径改为 YAML 单引号，避免 Windows home
  （`C:\Users\...`）在双引号标量中触发 `\U` 非法转义；`Release smoke
  (windows-latest)` 恢复为 CI 必过项。
- **M6 集成门禁**：新增 `make m6-gate`，用真实二进制与 fake provider 驱动
  ACP、Web chat、事件游标、LRU 与零迁移；有 `v1.1.0` tag 时再构建 v1.1
  二进制验证互开。

## 升级

v1.2 没有数据库迁移，升级只需替换二进制并重启 `serve`：

```bash
shelton backup --out ~/shelton-pre-v1.2.0.tar.gz
bash install.sh --version v1.2.0
shelton doctor
```

- 现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
- 新增的 `server.session_cache_size` 与
  `server.session_idle_timeout_seconds` 可省略，默认 128 / 2700 秒；`0` 表示
  使用默认值。
- 升级后 schema 仍为 v5。`doctor` 的 migrations 检查应报告当前版本。

## 回滚

1. 停止 `serve`。
2. 如曾写入 v1.2 专属配置，先从 `config.yaml` 移除
   `server.session_cache_size` 与 `server.session_idle_timeout_seconds`。
   v1.1 使用严格 YAML 解码，遇到未知字段会拒绝启动。
3. 安装并启动 v1.1.0 二进制。v1.2 创建的 profile、会话与消息可直接读取；
   不降级 schema。
4. 如需完全回到升级前状态，使用升级前 `shelton backup` 归档执行
   `restore --from <archive> --yes`。

回滚后 ACP、Web chat Chat 面板与 `/local/gateway/events` 不再可用（v1.1 没有
这些入口）；会话历史、Telegram/Webhook、cron 与 subagent 行为不变。
`TestM6VersionInterop` 使用 v1.1 二进制打开 v1.2 profile（v1.1 兼容配置），
验证 schema 仍为 v5 且 `doctor` 与 `session search` 可用。

## 已知限制

- ACP 仅文本 prompt、单一 workspace；无 `session/load`/历史重放、ACP MCP、
  client `fs/*`/`terminal/*`、图片/音频/嵌入上下文与多用户。
- ACP 每个 session 同时只允许一个 prompt，不做隐式排队；紧随 end_turn 发送
  下一条 prompt 可能收到 `-32000`，客户端应等到 runtime 报告 idle。
- Web chat 仅纯文本、最多 100 条历史、单 session key，需要回环 TCP；不写
  `gateway_inbox`/`gateway_outbox`，沿用 v1.0 本地同步边界。
- 事件游标只读 `gateway_events` 观测投影，不提供聊天消息重放、local ack 或
  跨 session 聚合；单页最多 1000 条。
- LRU 是内存缓存而非会话保留策略；排队消息仍在内存中，重启不恢复。受保护
  会话同时存在时可能短暂超过软上限。
- 发布日人工门禁未执行：真实 Docker/macOS/Windows/WSL、真实
  Telegram/Webhook、72h soak、干净 VM/真实 systemd reboot 与离机加密备份。
- `make m6-gate` 的 v1.1 互开检查依赖本地 `v1.1.0` tag；没有该 tag 时该项
  明确报告 skipped。

## 验证

本地门禁结果见 [m6-gate-report.md](./m6-gate-report.md) 与
[v1.2-release-checklist.md](./v1.2-release-checklist.md)。
