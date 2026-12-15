# v1.8 发布说明：持久自动化与恢复

> 状态：已发布（2026-12-07；tag `v1.8.0` → `bd3266d`，Release run
> `47860423606`；GitHub Release 7 资产与 GHCR `v1.8.0`/`latest`）。首次迁移
> 0006，schema v6。

## 亮点

- **排队消息落盘**：Runtime CLI/attach、Web chat、ACP 的本地 actor 队列写入
  `session_queue`；正常关闭保留 queued，崩溃后恢复。
- **at-most-once 恢复**：`queued` 重新执行；`dispatched`/运行中转
  `interrupted`，不重放模型调用或工具副作用。
- **队列可观测**：`GET /local/sessions/{key}/queue`、
  `shelton session queue list|clear`，只返回非正文摘要；`doctor` 显示队列计数。
- **后台压缩扩展**：`context.gateway_threshold` 现在覆盖 Runtime CLI/ACP/Web
  交互式会话；新 turn 取消后台压缩。
- **审批重启语义**：未决审批在重启时标记 `interrupted`，不自动批准或伪造。

## 迁移与回滚

- 新增迁移 0006：`session_queue` 表、索引与 conversation 级联。
- schema 升至 v6；v1.7 二进制不能直接读取 v1.8 数据库。回滚前必须保留
  v1.7 备份，或使用 v1.8 恢复后再迁移。
- backup/restore 自动包含 `session_queue`；附件 refs 计入 retention 扫描。

## 已知限制

- standalone `shelton chat` 的 actorless 顺序模式、cron、subagent 尚未接入
  durable queue；cron/subagent 继续使用各自恢复机制。
- 子 Agent 预算树（M12-07）未实现；每个子 Agent conversation 仍独立计预算。
- Dashboard 队列面板未实现（Local API/CLI/doctor 已提供）。

## 验证

- `make check`（fmt/vet/test/全量 `-race`/build）。
- `make m12-gate`：schema 0006、queue 生命周期/恢复、delete 级联、CLI 队列、
  doctor schema 6。
- 15s soak：6 turns / 0 失败 / WAL 0；Markdown 链接/围栏检查通过。
