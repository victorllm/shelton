# Shelton v1.1.0 发布说明

> 发布日期：2026-12-03 · 版本：`v1.1.0` · 状态：已发布
> （tag `v1.1.0` → `956f6ef`；本地同步边界已确认）。GitHub Release 包含五平台
> 归档、`SHA256SUMS` 与 `install.sh`。发布检查清单见
> [v1.1-release-checklist.md](./v1.1-release-checklist.md)。

v1.1 把 Gateway 从“消息平台适配层”升级为统一控制面：外部渠道、Local API 与
内部 origin 共用同一套身份、路由、命令、审批和投递语义；Telegram/Webhook 的
入站与出站具备持久队列、崩溃恢复与幂等。Shelton 仍是单二进制、单 profile、
单写者的本地优先 agent。

## 亮点

- **持久入站**：Telegram/Webhook 事件先写 `gateway_inbox`，幂等键抑制重复
  平台消息；崩溃后 `dispatched`/`running` 行安全转为 `unknown`，不会自动重复
  执行。
- **持久出站**：外部渠道的助手回复、审批请求、cron 结果先写
  `gateway_outbox`，由单个 worker 按优先级发送；失败按 8 次上限、指数退避与
  `Retry-After` 重试，永久失败进入 `failed`/`dead`。本地同步响应直接返回，
  不写 outbox。
- **统一命令**：Local API、attach、交互式 chat 与外部渠道复用同一个 Command
  Service；`/new`、`/stop`、`/status`、`/queue`、`/approve`、`/deny` 与技能
  展开语义一致，未知斜杠命令不进入模型。
- **统一审批**：审批绑定 `(session_key, principal_id, approval_id)`；跨
  session/principal 的 `/approve` 被拒绝，Broker 仍是唯一决策点。外部渠道的
  审批生命周期投影到 `gateway_events`，summary 不含命令正文。
- **internal origin**：cron 结果经持久 outbox 投递并支持启动恢复；子 Agent
  完成通知经父会话持久 inbox，稳定幂等键避免重复写入。
- **恢复与观测**：启动时有界恢复（重分类、租约回收、unknown 和解、保留期
  裁剪）；`/healthz` 增加 inbox/outbox 深度、worker、渠道健康与限流计数；
  入站限流默认每 principal 60 条/分钟、每 channel 120 条/分钟。
- **安全加固**：principal 只来自已验证的传输凭证；附件仅按引用传递并经
  PathGuard 解析；敏感文件名、绝对路径和 `..` 在准入前拒绝。

## 升级

v1.1 只新增迁移 0005 的五张表，不修改既有表；升级前仍建议备份：

```bash
shelton backup --out ~/shelton-pre-v1.1.0.tar.gz
bash install.sh --version v1.1.0
shelton doctor
```

`install.sh` 保留现有 `config.yaml`、`.env`、记忆、SQLite 与 cron 数据。
`gateway.control_plane.enabled` 在 v1.1.0 中默认为 `true`；已有配置若显式写了
`false`，升级后仍保持旧路径。

## 回滚

1. 停止 `serve`。
2. 在 `config.yaml` 设置 `gateway.control_plane.enabled: false`。
3. 重启 `serve`。

回滚后 attach/chat 恢复客户端命令解析，cron 直接调用 gateway 投递，子 Agent
通知直接写父会话；Telegram/Webhook 使用 v1.0 Router。0005 表和已持久化的
inbox/outbox 行保留，不降级 schema；重新开启后继续恢复处理。应用回滚可重新
安装 v1.0.0 归档，但 v1.0.0 不认识 0005 表，旧代码只读取既有 canonical 表，
仍建议保留升级前备份。

演练步骤与预期结果见
[v1.1-release-checklist.md](./v1.1-release-checklist.md)。

## 兼容性

- Local API 协议没有破坏性修改；新增 `POST /local/sessions/{key}/commands`
  与 `/local/health` 的 `control_plane` feature 广告。
- 旧 Telegram/Webhook Router 在开关关闭时保持可用；关闭状态不启动 inbox/
  outbox worker、Local 命令面与 internal origin 投递。
- CLI/attach/Local API 的回复是同步请求响应，不写异步 outbox；持久“不丢最终
  回复”保证适用于外部渠道与 cron/subagent。
- Linux/macOS 为一级平台；Windows 仍为 best-effort，建议 WSL2。

## 验证记录

| 门禁 | 结果 |
|---|---|
| `make check`（fmt/vet/test/test-race/build） | 通过 |
| `go test -race ./...` | 通过 |
| 15 秒缩放 soak（2 workers） | PASS：60 turns、0 失败、WAL 0 |
| kill -9 inbox/outbox 持久性 | PASS |
| Webhook HMAC 端到端（入站→inbox→turn→outbox→回调） | PASS |
| Telegram fake 端到端（inbox/outbox、重复抑制、命令旁路） | PASS |
| 审批投影与跨 session 拒绝 | PASS |
| v1.0↔v1.1 开关回滚、备份、历史可读 | PASS |
| 安全语料（七类威胁） | PASS |

真实 Telegram、真实 Docker/SSH、macOS/Windows/WSL、干净 VM 与 72h soak 仍需
在发布日按 [testing.md](./testing.md) 执行。

## 已知限制

- 单个 inbox worker 串行处理；队列容量、限流阈值和健康阈值硬编码为 10,000 /
  60 / 120 / 8,000，暂无可配置项。
- CLI/attach/Local API 本地消息不创建持久 inbox，回复不走 outbox；这是保留
  v1.0 请求/响应协议的同步边界。该边界已于 2026-12-03 由维护者确认，并记录
  在 design.md §26.18.9；§26.15 第 2 条据此限定为外部渠道与 internal origin。
  本地请求/响应不在崩溃恢复、幂等或重试保证内。
- outbox `unknown` 的自动重放是 at-least-once，原发送若实际成功可能重复；
  非消息、损坏 payload 与重放行保持 `unknown` 等待人工。
- 事件游标 `evt_<seq>` 尚未通过 Local API/SSE 暴露。
- 子 Agent 外部投递没有配置入口；通知只回父会话。
- 没有 Prometheus `/metrics`；`/healthz` 只提供聚合计数与时长。
- ACP、Web 入口与新消息平台不在 v1.1 范围内；Dashboard 仍只通过 Local API
  读取。

完整列表见 [limitations.md](./limitations.md)。
