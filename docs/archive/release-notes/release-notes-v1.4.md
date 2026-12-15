# Shelton v1.4.0 发布说明

> 状态：已发布（2026-12-06；tag `v1.4.0` → `81da482`，Release run
> `47654673255` 的 verify/verify-windows/publish/docker 全部通过；GitHub
> Release 7 个资产与 GHCR `ghcr.io/victorllm/shelton:v1.4.0` 已发布）。
> 本机发布日门禁与结果见
> [v1.4-release-checklist.md](./v1.4-release-checklist.md)；真实平台/72h
> soak 留发布后人工验收。
> v1.4 是“会话连续性与统一入口”版本，把只读检索、命令面、在线删除、
> gateway 事件跟随和会话标题在所有入口上对齐。零迁移，schema 仍为 v5；
> 零新增配置键。

v1.4 不新增数据库表、列或索引；v1.2/v1.3 的 profile 可直接打开，v1.3.0
二进制也能读取 v1.4 创建的数据库（`make m8-gate` 会实际验证）。本版本
没有新渠道、新 Provider 或新工具，重点是让已有能力在 CLI、attach、ACP、
Web chat 与外部渠道上语义一致，并让 serve 运行期间也能做只读检索与
显式确认的会话删除。

## 亮点

- **只读在线检索**：`shelton session search` 改用
  `config.Load` + `sqlite.OpenReadOnly`，不取 profile 锁、不
  `EnsureDirs`、零写入；查询、过滤、游标、`--json` 与退出码不变。`serve`
  持有 profile 锁时也可搜索，损坏数据库仍然 fail-closed。`session
  list`/`show` 此前已只读，v1.4 起 `session search` 与它们语义一致。
- **统一命令面与 attach 恢复**：Local API 新增只读
  `GET /local/sessions/resolve`，按 session id 跟随压缩后的 active 段返回
  绑定 key（未知/已结束/未绑定分别 404/409/409，不创建会话）。`shelton
  attach --resume <session-id>` 与 `--session` 互斥，连上 serve 后解析
  key；serve 不可达或解析失败退出 1，attach 仍不打开 SQLite。控制面开启
  （默认）时 attach 命令面新增 `/model [name]`（无参数显示当前模型；切换
  仅 idle 且无排队，校验目标、重建 Runner、写回 active 段
  `sessions.model`、失败回滚并写 `session.model.changed` 审计）与
  `/skills reload`（仅 idle，重建 prompt 快照）；`/compact`、只读
  `/skills`/`/memory` 保留。standalone chat、ACP、Web chat 与外部私聊共享
  同一实现。
- **外部渠道私聊命令策略**：外部 Telegram/Webhook 会话中，内容型命令
  `/memory`、`/skills`、`/skills reload`、`/model` 只在私聊可用；群聊、
  频道、缺失或损坏的 chat metadata 一律 fail-closed 拒绝并返回稳定提示。
  本地、ACP、Web chat 与外部私聊不受影响，legacy Router 路径不变。判定只
  依据 gateway 规范化后的 `ChannelKind` 与 `chat_type`，不信任消息内容自报。
- **在线安全删除**：Local API 新增 Bearer 认证的
  `POST /local/sessions/{key}/delete`；`dry_run` 零写入且免 `confirm`，
  真实删除要求请求体 `confirm`。CLI 新增
  `session delete <session-id|key> --online [--yes] [--dry-run]`：id→key
  用只读 `session show` 解析，serve 不可达时提示改用离线模式（真实删除需
  `--yes`，`--dry-run` 免确认）。在线删除要求 Actor
  idle、无排队消息、无 SSE 订阅者、无 pending 审批、无未完成子 Agent、
  无第二个 resident key 共享同一 conversation；删除期间同 key 的
  Submit/Subscribe/命令/Open/New 返回 `SESSION_DELETING`（HTTP 409，
  CLI 报错）。复用单事务级联与零残留校验，提交后写无正文
  `session.deleted` 审计；失败清除标记并惰性重建。离线删除行为不变。
- **Gateway 事件 SSE**：Local API 新增 Bearer 认证的
  `GET /local/gateway/events/stream`，与既有 REST
  `GET /local/gateway/events` 共用投影 reader。先回放再每 500ms 轮询一页
  （100 条）跟随，`has_more` 积压立即续读；帧为 `id: <seq>`、
  `event: gateway.event`、data 与 REST 投影完全一致；裁剪/超前/空投影先
  发 `event: reset`（`oldest_seq`/`latest_seq`），每 15 秒
  `: heartbeat`。query `cursor` 优先，`Last-Event-ID` 的纯十进制序号归一化
  为 `evt_<seq>`；并发连接上限 16，超出 429；控制面关闭 404；请求取消或
  serve 关闭时结束。只读零写入，投影不含 principal、队列或正文。
- **自动会话标题**：每个交互会话（source 为 CLI，覆盖 CLI/ACP/Web
  chat/gateway 附着的会话）首次成功 turn 后异步生成一次标题，已有标题永不
  覆盖；cron/subagent 跳过，`budget_exceeded` 或空最终回答跳过，每个
  conversation 单飞（最多 2 个并发、非阻塞降级）。配置
  `auxiliary.title` 时调用辅助模型（15 秒超时、不重试；首条 user/assistant
  各取 2 KiB；输出清洗为单行 ≤40 rune 并经 `security.ScanMemory` 扫描），
  未配置/失败/空输出回退首条 user 首行的确定性标题。标题写入
  `conversations.metadata["title"]`（零迁移），`session list`/`show` 与
  Dashboard `conversation_title` 展示，v1.3 二进制忽略该 metadata。
- **v1.4 集成门禁**：新增 `cmd/shelton/m8_demo_test.go`
  （`TestM8GateDemo`/`TestM8VersionInterop`）、`scripts/m8-gate.sh` 与
  `make m8-gate`。真实二进制 + fake provider + 回环 TCP 与 Webhook
  gateway 覆盖全部 §30.10 验收项；有 `v1.3.0` tag 时构建该版本验证
  `doctor`、`session search`、`session list`、`backup` 与 v1.4 `restore`。

## 行为变化

以下变化只影响已有入口的语义，不改变数据格式：

1. `shelton session search` 可在 `serve` 运行时执行，且保证不写数据库；
   离线行为不变。
2. 外部群聊/频道拒绝 `/memory`、`/skills`、`/skills reload`、`/model`；
   私聊与本地/ACP/Web 允许。
3. 在线删除必须显式使用 `--online`；不带该 flag 仍要求停止 `serve` 并持有
   独占 profile 锁。
4. `attach` 新增 `--resume <session-id>`，并默认经共享命令面提供
   `/model` 与 `/skills reload`（控制面关闭时仍由客户端拒绝）。
5. 交互会话会自动写入标题；默认不发起额外模型调用，只有配置
   `auxiliary.title` 时才使用辅助模型。

## 配置与隐私

v1.4 没有必需的新配置，也没有新增配置键：

| 键 | 默认 | 说明 |
|---|---|---|
| `auxiliary.title` | 未配置 | 可选；配置后标题由辅助模型生成，否则确定性回退。15 秒超时、不重试 |

标题隐私边界：配置 `auxiliary.title` 时，Shelton 会把该 conversation 首条
user 与 assistant 消息各最多 2 KiB 发送给该辅助 provider，用于生成标题；
usage 按实际服务的 provider/model 定价记入会话。标题输出会清洗为单行
≤40 rune 并做注入/凭据扫描；不配置时标题完全本地生成，不产生额外网络
请求。标题只写入本地 `conversations.metadata`，不进入记忆或系统 prompt。

## 升级

无需数据库迁移，替换二进制并重启 `serve` 即可：

```bash
shelton backup --out ~/shelton-pre-v1.4.0.tar.gz
bash install.sh --version v1.4.0
shelton doctor
```

- 现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
- schema 仍为 v5；`doctor` 的 migrations 检查应报告当前版本。
- 如需自动标题，配置 `auxiliary.title`（可复用现有 provider）；不配置时
  每个 CLI 会话仍会得到确定性标题。
- `session search` 不再需要停止 `serve`；`session delete --online` 是新增
  可选路径，离线删除仍按 v1.3 文档执行。

## 回滚

1. 停止 `serve`。
2. 安装并启动 v1.3.0 二进制；无需从 `config.yaml` 删除任何键（v1.4 未
   新增配置键）。
3. v1.3 可直接打开 v1.4 profile：schema 仍为 v5，标题 metadata 与
   `sessions.model` 写回均为兼容的既有存储。
4. 如需完全回到升级前状态，使用升级前 `shelton backup` 归档执行
   `restore --from <archive> --yes`。

回滚后 `session search` 重新需要停止 `serve`；`attach --resume`、共享
`/model`/`/skills reload`、在线删除、gateway 事件 SSE 与自动标题不再可用；
外部渠道私聊限制回到 v1.3 行为。历史数据与既有入口不受影响。
`session delete` 删除的数据无法通过回滚二进制恢复，只能使用备份。

## 已知限制

- 在线删除是“安全删除”而非强制删除：运行中 turn、排队消息、SSE
  订阅者、pending 审批、未完成子 Agent 或共享 conversation 都会返回 409；
  需要先 `/stop` 或等待完成。一次只删除一个 conversation，不可恢复。
- 在线删除要求 serve 可达且目标会话已绑定；未知/已结束会话返回 404/409，
  与离线 id→key 解析一致。删除期间同 key 的请求返回 `SESSION_DELETING`。
- `session search` 只读连接不取 profile 锁，但仍是 SQLite 快照读取；搜索
  语义、每页 50 条与 FTS/LIKE 边界与 v1.3 相同。
- attach 的 `/model` 与 `/skills reload` 仅 idle；`/resume` 仍只作为
  `attach --resume` 启动参数，控制面关闭时不可用。
- Gateway SSE 是 500ms 轮询跟随，不是推送总线；单连接并发上限 16；
  长时间断线后按 `reset` 处理，不保证逐条补发被裁剪的事件。
- 自动标题异步生成，turn 完成后可能短暂看不到标题；模型输出过长会截断
  到 40 rune；已有标题不覆盖，也没有手动编辑标题的命令。
- `make m8-gate` 的 v1.3 互开检查依赖本地 `v1.3.0` tag；没有该 tag 时报告
  skipped，不伪造通过。
- 发布日人工门禁未执行：真实 Docker/SSH、Telegram/Webhook、macOS/Windows/
  WSL、干净 VM、真实 systemd reboot、72 小时 soak 与离机加密备份。

## 验证

本地结果见 [v1.4-release-checklist.md](./v1.4-release-checklist.md)。
`make check`、未缓存 `go test -race ./...`、`make m8-gate`、15 秒 soak、
安全语料与 Markdown 检查通过后，才进入发布日流程。
