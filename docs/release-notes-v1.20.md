# v1.20.0 发布说明：配置热更新并发安全与真实 Apply

> 状态：2026-12-15。零迁移，schema 仍 v7；无新增必需配置键。

## Added

- 完整配置字段 Registry，所有字段显式分类；
- `RuntimeSettings` 不可变快照 + `atomic.Pointer` 发布；
- 热更新只允许 hot 字段，restart/forbidden 整体拒绝；
- `.env`/环境变化按重启要求拒绝，不泄漏值；
- 动态日志 Leveler，`logging.level` 热更新真正生效；
- retention/health thresholds 从最新 settings 读取；
- config reload 响应增加 revision；
- config reload metrics 统计。

## Changed

- Runtime 不再直接替换/并发写 `r.cfg`；
- 一次操作读取一个 settings 快照；
- hot reload 失败保持旧 settings；
- 不重建 Session/Runner/tool snapshot。

## Limits

- 不做 fsnotify watcher；
- 不支持在线修改 provider/model/MCP/listener/安全策略；
- 不自动重启 serve。

## Verification

```text
go test ./...
make check
make gate
make release-smoke
```
