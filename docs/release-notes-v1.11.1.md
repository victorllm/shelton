# v1.11.1 发布说明：ACP 命令发现修复

> 状态：已发布（2026-12-09；tag `v1.11.1` → `624f9bc`，Release run
> `48296277053`；GitHub Release 7 资产与 GHCR `v1.11.1`/`latest`）。零迁移，
> schema 保持 v6。

## 修复

v1.11.0 只把 `availableCommands` 放在 `session/new` 返回结果中，ACP v1
客户端（包括 Paseo）不会读取该字段，因此输入 `/` 没有命令补全列表。

v1.11.1 在 `session/new` 与 `session/load` 后发送 ACP v1 标准通知：

```json
{"method":"session/update","params":{"update":{"sessionUpdate":"available_commands_update","availableCommands":[...]}}}
```

同时保留 `session/new` 的 `availableCommands` 字段，兼容 v2 风格客户端。

## 影响

- Paseo 输入 `/` 应能看到 Shelton 命令列表；
- `/help` 行为不变；
- 无数据库迁移，schema 仍为 v6；
- 旧 ACP 客户端可忽略新增通知。
