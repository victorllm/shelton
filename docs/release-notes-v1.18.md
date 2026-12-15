# v1.18.0 发布说明：工具快照与技能兼容边界

> 状态：2026-12-15。零迁移，schema 仍 v7；外部外部 HTTP/SSE/ACP/Telegram/Webhook 协议不变。

## Added

- `internal/tool` 版本化 `ToolSnapshot` / `SnapshotStore`：
  - 不可变工具快照；
  - 单调版本；
  - 按 workspace 独立；
  - 有界 history；
  - 原子发布。
- Runtime 按 workspace 发布工具快照；
- Session 绑定 snapshot，并在 turn 边界刷新 stale 工具；
- MCP `ReloadDetailed`：
  - 返回每个 server 的 ok/stale/failed 状态；
  - 失败 server 保留 last-known-good 工具；
  - 全部失败时保留旧快照并报错。
- `Runtime.ReloadMCPDetailed` 不再要求所有 session idle；
- Local API/ACP reload 响应增加 `version/servers/warnings`；
- 新增 `internal/skill/importer`：
  - Hermes/Claude 兼容字段归一化；
  - 原始内容与归一化内容双重安全扫描；
  - 核心 `skill.ParseDocument` 只接受 canonical schema；
  - manager 与 hub 加载接入 importer；
- 新增 `make v118-gate`。

## Changed

- `internal/skill` 核心不再包含 `metadata.hermes`、顶层兼容字段和合并逻辑；
- Hub/manager 加载外部格式前先 normalize；
- Skill 安装保留原始文件内容，加载时统一 normalized 校验；
- MCP reload 当前运行中的 turn 继续使用旧 snapshot，下一 turn 使用新版本。

## Limits

- ToolSnapshot 是内存对象，不持久化到 SQLite；
- 不做 per-session MCP server；
- 不自动执行技能脚本；
- 旧版客户端协议保持兼容。

## Verification

```text
go test ./...
make check
make v118-gate
make release-smoke
```
