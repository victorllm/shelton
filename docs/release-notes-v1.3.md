# Shelton v1.3.0 发布说明

> 状态：已发布（2026-12-06；tag `v1.3.0` → `da46091`，Release run
> `47622668098` 的 verify/verify-windows/publish/docker 全部通过；GitHub
> Release 7 个资产与 GHCR `ghcr.io/victorllm/shelton:v1.3.0` 已发布）。
> 本机发布日门禁与结果见
> [v1.3-release-checklist.md](./v1.3-release-checklist.md)。
> v1.3 是“可靠运营”版本，加入预算硬保护、会话生命周期 CLI、Prometheus
> 指标、可配置 gateway 限制、保留期与磁盘治理，并把 attach 命令补齐。
> 零迁移，schema 仍为 v5。

v1.3 不新增数据库表、列或索引；v1.2.x 的 profile 可直接打开，v1.2.2 二进制
也能读取 v1.3 创建的数据库（`make m7-gate` 会实际验证）。本版本的重点不是新
入口，而是让已有的常驻 Agent 在预算、会话、指标、磁盘和 CLI 上可预期、可
运营。

## 亮点

- **预算硬保护**：`agent.max_tokens_per_turn` 现在按 turn 累计所有模型调用
  （含压缩摘要）的输入+输出 token；`agent.max_cost_per_session_usd` 按
  conversation（含压缩段，`0` 关闭）累计 `usage_events` 估算成本。模型调用
  边界越界后不再发起新的模型调用或执行工具；工具调用越界时写入 assistant
  tool-call 与全部 `CANCELED` 结果，落盘确定性预算摘要并以 `budget_exceeded`
  结束。已生成的最终回答会正常完成。80% 时每 turn/维度记录一次
  `budget.warning`；未配置 `model.pricing` 时每 turn 记录一次
  `budget.cost_unknown`（token 上限仍生效）。事件与审计只含
  dimension/used/limit/percent，不含 prompt、回复或工具参数正文。chat、
  serve、gateway、cron 与 subagent 全部装配；子 Agent 预算摘要带
  `[budget reached]` 前缀，cron 以摘要作为 run 输出并仍标记 success。
- **会话生命周期 CLI**：`shelton session list`（默认 20、上限 200、可按
  source 过滤）与 `shelton session show <session-id|session-key>` 使用只读
  连接，不取 profile 锁，可在 `serve` 运行时执行；输出会话元数据、usage、
  绑定与压缩/子 Agent 血缘，不打印 transcript。`shelton session delete` 以
  conversation 为单位在单个事务内级联删除消息/FTS、usage、审批与工具审计、
  绑定、gateway 终态队列及子 Agent 记录；`cron_runs.session_id` 置 NULL
  保留历史，`gateway_principals`/`gateway_events` 保留。删除需独占 profile
  锁（先停止 `serve`）、`--yes`，支持 `--dry-run` 零写入预览与 `--json`；
  存在活跃子 Agent job 或非终态 gateway 队列时整体拒绝并回滚。删除不可
  恢复，提交后写一条不含正文的 `session.deleted` 审计行。
- **Prometheus 指标**：Local API 新增 Bearer 认证的 `GET /local/metrics`，
  手写 Prometheus 文本（`text/plain; version=0.0.4; charset=utf-8`），导出
  build/uptime、session LRU、turn 状态、预算、gateway inbox/outbox 状态与
  最老待处理时长、渠道健康、入站限流拒绝与 cron 任务计数。控制面关闭时省略
  gateway 分组，cron 关闭时省略 cron 分组；单个数据源失败只跳过该分组并递增
  `shelton_metrics_collect_errors_total{source}`，抓取仍返回 200 且总超时
  5 秒。标签只含固定枚举、渠道名与 build 信息，不含 session key/id、
  principal、chat id、正文或模型名；抓取只读、不创建会话、不写数据库。
- **可配置 gateway 限制**：新增 `gateway.control_plane.limits`（13 个字段），
  覆盖入站限流速率/key 上限、inbox/outbox 容量、`/healthz` 积压与最老待处理
  阈值、inbox/outbox/event 保留期与 `gateway_events` 行数上限。默认值等于
  v1.2 的硬编码值，所有值 `0` 也取默认；越界值被 `shelton config check`
  拒绝。控制面关闭时不影响旧路径。
- **保留期与磁盘治理**：`context.artifact_ttl_days` 现在生效，`serve`/
  standalone `chat` 启动后立即、之后每 6 小时删除 `<home>/artifacts` 下
  mtime 超窗的普通文件（符号链接/目录跳过，`0` 关闭）。新增
  `logging.audit_retention_days`（默认 30）与 `cron.run_retention_days`
  （默认 90，`0` 取默认），启动后与每天清理历史 `audit-YYYY-MM-DD.jsonl`
  （当天文件永不删除）与超窗终态 cron run（每个 job 及其最近一次终态结果
  保留，`running` 不删除），使用 1000 行有界批次与短事务，失败 best-effort
  并写仅含计数的 `retention.prune` 审计。`shelton doctor` 新增只读
  `capacity` 检查，报告 DB+WAL、artifacts、审计与 checkpoints 大小及最大
  子目录；超过 2 GiB 只告警，从不删除。清理不触碰 messages、usage、sessions、
  记忆或 gateway 队列。
- **attach 命令对齐**：控制面开启（默认）时，`shelton attach` 经既有
  `POST /local/sessions/{key}/commands` 支持 `/compact`（仅 idle，经
  Runtime Actor 压缩并跟随新 session 段）、只读 `/skills` 与 `/memory`，
  输出与 standalone chat 一致，不新增端点或事件。`/model`、`/resume` 与
  `/skills reload` 仍只在 standalone chat 提供，`/help` 会说明差异；控制面
  关闭时三个新命令被客户端拒绝并提示需要控制面。客户端仅为 `/compact` 使用
  5 分钟超时（摘要模型调用可能超过普通命令的 15 秒）。
- **安全前置补丁**：`security.protected_paths` 现在真正传给 local/docker
  执行环境；有效列表为 profile/base home、内置默认列表与配置项的并集，配置
  只增不减。`--home` 指定的 profile home 即使未导出 `SHELTON_HOME` 也受
  保护。SSH 继续使用远端固定列表。
- **零迁移与互开**：schema 仍为 v5；新增 `make m7-gate`，用真实二进制 +
  fake provider 驱动预算、指标、会话删除与 cron/subagent 预算，并在有
  `v1.2.2` tag 时构建 v1.2.2 二进制验证 `doctor`、`session search` 与
  备份/恢复。

## 配置变更

v1.3 没有必需的新配置；以下键可选，省略时行为与 v1.2 默认一致：

| 键 | 默认 | 说明 |
|---|---|---|
| `agent.max_tokens_per_turn` | 120000 | 已存在；v1.3 起真正按 turn 硬停止（必须 > 0） |
| `agent.max_cost_per_session_usd` | 5 | 已存在；v1.3 起按 conversation 硬停止，`0` 关闭 |
| `context.artifact_ttl_days` | 30 | 已存在；v1.3 起真正清理 artifacts，`0` 关闭 |
| `logging.audit_retention_days` | 30 | 新增；`0` 取默认，范围 0–3650 |
| `cron.run_retention_days` | 90 | 新增；`0` 取默认，范围 0–3650 |
| `gateway.control_plane.limits` | 13 项默认等于 v1.2 | 新增；`0` 取默认，越界拒绝 |

完整字段与范围见 [configuration.md](./configuration.md)。

## 升级

无需数据库迁移，替换二进制并重启 `serve` 即可：

```bash
shelton backup --out ~/shelton-pre-v1.3.0.tar.gz
bash install.sh --version v1.3.0
shelton doctor
```

- 现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
- 如果配置里已有 `agent.max_tokens_per_turn`/`max_cost_per_session_usd`，
  升级后它们开始真正阻断；请先确认数值适合当前工作负载。默认 120000 token/
  turn 与 $5/conversation 对多数交互足够，但长时间自主任务可能更早结束。
- `context.artifact_ttl_days` 升级后开始删除超过窗口的 `artifacts/` 普通
  文件；需要保留时先备份或设为 `0`。
- 新增保留期清理只删除历史审计文件与旧终态 cron run，不删除消息、usage、
  会话、记忆或 gateway 队列。
- 升级后 schema 仍为 v5；`doctor` 的 migrations 检查应报告当前版本，并新增
  `capacity` 报告。

## 回滚

1. 停止 `serve`。
2. 从 `config.yaml` 删除 v1.3 新增键：`gateway.control_plane.limits` 整块、
   `logging.audit_retention_days` 与 `cron.run_retention_days`。v1.2.2 使用
   严格 YAML 解码，未知键会导致启动失败。
3. 安装并启动 v1.2.2 二进制。v1.3 创建的 profile、会话与消息可直接读取；
   不降级 schema。
4. 如需完全回到升级前状态，使用升级前 `shelton backup` 归档执行
   `restore --from <archive> --yes`。

回滚后预算不再硬停止、`/local/metrics` 与 `session list/show/delete` 不再
可用、attach 不再提供 `/compact`/`/skills`/`/memory`；历史数据与既有入口
不受影响。`session delete` 删除的数据无法通过回滚二进制恢复，只能使用备份。

## 已知限制

- 预算检查以模型调用为边界：正在生成的单次回答不会被中途截断；该回答越限时
  仍会完成，下一次模型调用前才终止。单次在途调用可能让实际用量略超上限。
- 未配置 `model.pricing` 的模型成本记为 0，成本上限无法触发（token 上限仍
  生效，并每 turn 记一次 `budget.cost_unknown`）；`doctor` 只告警，不阻止
  启动。
- `session list/show` 只输出元数据与血缘，不打印 transcript；`session search`
  仍持有 profile 锁，需先停止 `serve`。`session delete` 仅离线、一次一个
  conversation、不可恢复，没有批量/按时间清理。
- `/local/metrics` 是聚合快照：无 histogram/summary、无 session/model 维度，
  进程重启后计数器清零；不承诺 Prometheus 服务端、pushgateway 或
  OpenTelemetry。
- 保留治理只按时间窗口清理，不按总大小触发；`doctor` 的容量报告只读、只
  告警，从不自动删除用户数据。
- attach 的 `/compact` 仅 idle；`/model`、`/resume`、`/skills reload` 仍只
  在 standalone chat 提供；Telegram/Webhook gateway 也不提供这些命令。
- `make m7-gate` 的 v1.2.2 互开检查依赖本地 `v1.2.2` tag；没有该 tag 时报告
  skipped，不伪造通过。
- 发布日人工门禁未执行：真实 Docker/SSH、Telegram/Webhook、macOS/Windows/
  WSL、干净 VM、真实 systemd reboot、72 小时 soak 与离机加密备份。

## 验证

本地结果见 [v1.3-release-checklist.md](./v1.3-release-checklist.md)。
`make check`、未缓存 `go test -race ./...`、`make m7-gate`、15 秒 soak、
安全语料与 Markdown 检查通过；`make release VERSION=v1.3.0`、
`sha256sum -c`、`release-smoke`、`deploy-smoke` 与 `upgrade-smoke` 通过。
发布 workflow（run `47622668098`）重新运行 `make check` 与
`windows-latest` 冒烟后发布归档与镜像，四个 job 全部 success。
