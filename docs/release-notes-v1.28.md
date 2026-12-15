# v1.28.0 发布说明：文档治理与一致性门禁

> 状态：2026-12-15。零迁移，schema 仍 v8；无运行时行为变化。

## Added

- `docs/doc-governance.md`：文档事实来源、分类、维护规则与审计基线；
- `scripts/check-docs.sh` 与 `make docs-check`：
  - 必需文档存在检查；
  - README/docs README/PLAN/CHANGELOG 当前版本一致性；
  - 最新 release notes 存在并被索引；
  - 当前文档过期版本/schema/ACP 表述检查；
  - 公共契约导航检查；
  - Markdown 相对链接检查（当前文档与归档索引）；
- CI 与 Release workflow 执行 `make docs-check`，`make gate` 同时执行边界与文档检查。

## Changed

- README/docs README 重构为清晰分区：当前用户文档、接口契约、开发发布、版本说明、历史归档；
- 修正 FAQ 的 ACP/MCP/Dashboard/附件等过期描述；
- 修正 attachments/models/session-lifecycle/limitations/testing/ACP/Web chat 等当前版本与 schema 口径；
- `docs/architecture-contracts.md` 成为公共字段白名单与 public/admin/internal 可见性唯一入口；
- 已完成计划 v1.21–v1.27 移入 `docs/archive/plans/`，重建归档索引并更新引用；
- release/development 文档固化文档同步与发布前检查清单。

## Limits

- 零迁移，schema 仍 v8；不改变 Local API/ACP/CLI/Dashboard/gateway 行为；
- 历史 release notes 与归档正文不重写，仅整理索引/路径并保留历史资料；
- 不新增第三方依赖、cgo、schema/config 键或平台支持。

## Verification

```text
make docs-check
make check
make gate
make release-smoke
```
