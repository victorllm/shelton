# v1.12.0 发布说明：会话恢复、分支与归档

> 状态：已发布（2026-12-13；tag `v1.12.0` → `dfa30df`，Release run
> `49069565296`；GitHub Release 7 资产与 GHCR `v1.12.0`/`latest`）。迁移
> 0007，schema v6 → v7；旧二进制不能直接读取 v7 数据库，回滚需恢复 v6 备份。

## Added

- `shelton session resume <id> --key <key>`：继续 conversation；ended session
  创建新的续写 segment，compressed 段跟随 active child，interrupted 先恢复。
- `shelton session fork <id> --key <new-key>`：从完整 turn 边界复制 transcript
  到独立 conversation；不复制 usage/approvals/queue。
- `shelton session archive <id> --yes` / `unarchive <id>`：conversation 级隐藏，
  不删除消息/FTS/usage/audit。
- `shelton session list --include-archived`。
- Local API：
  - `POST /local/sessions/{id}/resume`
  - `POST /local/sessions/{id}/fork`
  - `POST /local/sessions/{id}/archive`
  - `POST /local/sessions/{id}/unarchive`
- Dashboard Sessions 详情：Resume / Fork / Archive 操作；Resume 切换 Chat key。

## Changed

- session 状态新增 `resume` 与 `fork` source；conversation 增加 archive/fork
  元数据。
- 默认 session list 隐藏 archived conversation。
- archived conversation 的 Chat 返回冲突，需先 unarchive。
- Resume 旧 key 绑定其他 conversation 时需要显式 switch，旧段以
  `resumed_other` 结束。

## Limits

- Dashboard 尚未提供 archived filter/Unarchive 按钮；使用 CLI。
- ACP/Paseo 仍只支持 `acp_<32hex>` / `acp:local:<hex>`，不能直接加载
  `web:local:*`；跨入口 key 扩展留待后续。
- Fork 是消息复制，不复制 usage、审批、队列或 gateway binding。
- Archive 不等于备份；Delete 仍是永久级联删除。

## Migration

- 迁移 0007 仅增加 conversations 列与索引；不重写 messages。
- 升级前执行备份：`shelton backup --out ...`（需停止 serve）。
- v1.11.3 及更早二进制不能打开 schema v7；回滚需恢复 v6 备份。
