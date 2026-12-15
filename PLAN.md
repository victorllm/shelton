# PLAN

当前版本基线：v1.20.0（2026-12-15，tag v1.20.0）。schema v7；零迁移。
历史完整计划与进度：`docs/archive/plans/PLAN-v1.20.md`。

## v1.21.0 文档与 gate 归档

- [x] v1.21-00 盘点与归档规则
- [x] v1.21-01 归档目录结构
- [x] v1.21-02 归档旧 release notes
- [x] v1.21-03 归档历史报告与计划
- [x] v1.21-04 归档旧 gate 脚本（保留 make gate / gate-full）
- [x] v1.21-05 文档索引与链接清理
- [x] v1.21-06 精简 CLAUDE.md / PLAN.md
- [~] v1.21-07 验证与发布 v1.21.0

## 门禁

- 每个提交：`make check`
- 集成：`make gate`
- 慢门禁：`make gate-full`（opt-in）
- 发布：`make release VERSION=...` + `make release-smoke`

## 下一步约定

- 新功能/优化按文档化 task 顺序执行，一个 task 一次提交。
- 兼容逻辑放边界；核心只保留 canonical 模型。
- 审计/诊断/metrics/release 结果必须真实可复现。
