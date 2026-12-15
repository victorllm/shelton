# PLAN

当前版本基线：v1.26.0（2026-12-15，tag v1.26.0）。schema v8；零迁移。
历史完整计划与进度：`docs/archive/plans/PLAN-v1.20.md`。

## v1.21.0 文档与 gate 归档

- [x] v1.21-00 盘点与归档规则
- [x] v1.21-01 归档目录结构
- [x] v1.21-02 归档旧 release notes
- [x] v1.21-03 归档历史报告与计划
- [x] v1.21-04 归档旧 gate 脚本（保留 make gate / gate-full）
- [x] v1.21-05 文档索引与链接清理
- [x] v1.21-06 精简 CLAUDE.md / PLAN.md
- [x] v1.21-07 验证与发布 v1.21.0

## v1.26 隐藏 session segment/binding

计划与任务清单：`docs/v1.26-plan.md`。

- [x] v1.26-00 公开字段盘点与设计
- [x] v1.26-01 stable SessionRef 与 root-session resolver
- [x] v1.26-02 统一 legacy 标识符解析
- [x] v1.26-03 SessionService 生命周期稳定 ID
- [x] v1.26-04 Local API 隐藏内部字段
- [x] v1.26-05 ACP 稳定 ID 边界
- [x] v1.26-06 CLI/attach 隐藏内部显示
- [x] v1.26-07 Dashboard 隐藏内部字段
- [x] v1.26-08 gateway binding 内部化
- [x] v1.26-09 Store/Repository 收口
- [x] v1.26-10 兼容测试、文档与 gate
- [ ] v1.26-11 schema 简化（deferred；非 v1.26.0 范围）

## 门禁

- 每个提交：`make check`
- 集成：`make gate`
- 慢门禁：`make gate-full`（opt-in）
- 发布：`make release VERSION=...` + `make release-smoke`

## 下一步约定

- 新功能/优化按文档化 task 顺序执行，一个 task 一次提交。
- 兼容逻辑放边界；核心只保留 canonical 模型。
- 审计/诊断/metrics/release 结果必须真实可复现。
