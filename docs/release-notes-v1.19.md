# v1.19.0 发布说明：配置、运维与文档收口

> 状态：2026-12-15。零迁移，schema 仍 v7；未新增必需配置键。

## Added

- 配置差异分类器：`hot` / `restart_required` / `forbidden`；
- `Runtime.ReloadConfig` 原子热更新，仅应用安全运维字段；
- Local API `POST /local/config/reload` 与 `shelton config reload`；
- 共享诊断状态词汇（ok/warn/error/disabled/skip）；
- doctor 新增 MCP 配置检查；
- `shelton_config_reload_total{result}` metrics；
- 统一 `make gate` / `make gate-full` 入口；
- 历史文档归档目录 `docs/archive/`；
- ADR 0001：v1.19 保持单 listener。

## Changed

- 热更新拒绝任何 restart/forbidden 字段，整体不部分应用；
- 当前文档索引链接 ADR 与统一 gate。

## Limits

- 不做自动文件 watcher；
- 不实现 Unix + TCP 双 listener；
- 历史 milestone gate 暂保留脚本，主入口为 check/gate/gate-full；
- 零数据库迁移。

## Verification

```text
go test ./...
make check
make gate
make release-smoke
```
