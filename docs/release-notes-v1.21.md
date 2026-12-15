# v1.21.0 发布说明：文档与旧 gate 归档

> 状态：2026-12-15。零迁移，schema 仍 v7；无运行时行为变化。

## Changed

- 历史 release notes（v1.0.0–v1.17）移至 `docs/archive/release-notes/`；
- 历史报告、发布检查清单、已完成 plan 移至 `docs/archive/reports|plans/`；
- 历史 milestone gate 脚本移至 `scripts/archive/gates/`；
- Makefile 只保留 `check` / `gate` / `gate-full` 等当前主入口；
- 文档索引与当前 gate 引用已更新；
- `CLAUDE.md`、`PLAN.md` 精简，完整历史归档到 `docs/archive/design|plans/`。

## Limits

- 归档文件不描述当前行为；以当前文档为准。
- 不删除历史文件，仅移动归档以保留追溯。

## Verification

```text
make check
make gate
make release-smoke
```
