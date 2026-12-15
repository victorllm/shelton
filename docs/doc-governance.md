# 文档治理基线（v1.28.0）

> 状态：已完成并随 v1.28.0 发布（2026-12-15）；审计基线为 v1.27.0，schema v8；零迁移。
> 目标：当前文档只描述当前事实，历史资料可追溯但不干扰入口导航；版本、schema、
> 公共字段和链接由自动检查守护。

## 1. 唯一事实来源

| 信息类型 | 唯一来源 |
|---|---|
| 当前版本与快速开始 | `README.md` |
| 文档导航 | `docs/README.md` |
| 版本变更时间线 | `CHANGELOG.md` |
| 当前任务与基线 | `PLAN.md` |
| 架构边界与公共/管理/内部字段可见性 | `docs/architecture-contracts.md` |
| 当前行为限制 | `docs/limitations.md` |
| 发布流程 | `docs/release.md` |
| 历史发布记录 | `docs/release-notes-v*.md`、`docs/archive/release-notes/` |
| 历史计划/报告/gate | `docs/archive/` |

`design.md`、`ARCH.md`、`Agent.md`、`playbook.md` 是根目录参考文档；涉及当前
公共契约时应链接到 `docs/architecture-contracts.md`，不得形成第二套与当前实现
冲突的字段规范。

## 2. 文档分类

### 当前用户文档

```text
README.md
docs/getting-started.md
docs/configuration.md
docs/providers.md
docs/models.md
docs/deploy.md
docs/troubleshooting.md
docs/faq.md
docs/limitations.md
docs/security.md
docs/security-governance.md
docs/update.md
docs/migration.md
docs/windows.md
```

### 接口与契约文档

```text
docs/architecture-contracts.md
docs/m2-serve-attach.md
docs/acp.md
docs/web-chat.md
docs/m3-dashboard.md
docs/session-lifecycle.md
docs/m2-session-search.md
docs/m2-observability.md
docs/gateways.md
docs/m2-*.md
docs/tools.md
docs/attachments.md
docs/memory.md
docs/skills.md
docs/m2-mcp.md
docs/automation.md
docs/m2-cron.md
docs/m2-subagent.md
docs/m2-telegram-gateway.md
docs/m2-webhook-gateway.md
docs/m2-serve-attach.md
docs/m3-*.md
```

### 开发与发布文档

```text
CLAUDE.md
PLAN.md
CHANGELOG.md
docs/development.md
docs/testing.md
docs/release.md
docs/deprecations.md
docs/doc-governance.md
```

### 历史归档

```text
docs/archive/README.md
docs/archive/design/
docs/archive/plans/
docs/archive/reports/
docs/archive/release-notes/
```

历史 release notes 与归档计划不改写正文；只允许修正索引/链接和移动路径（同步
更新所有引用）。

## 3. v1.27.0 审计发现

### 过期版本/schema 陈述

- `docs/limitations.md`：顶部写 v1.26.0，应为当前 v1.27.0；
- `docs/attachments.md`：`适用版本：v1.7（M11）`、`schema 仍为 v5`；
- `docs/models.md`：`适用版本：v1.6（M10）`、`schema 仍为 v5`；
- `docs/session-lifecycle.md`：标题中 `schema 仍为 v5`；
- `docs/testing.md`：历史 schema v5 / 旧 gate 脚本描述过多；
- `docs/windows.md`：适用版本停留在 M4/M6；
- `docs/acp.md`、`docs/web-chat.md`、`docs/durable-automation.md`、
  `docs/security-governance.md`：顶部适用版本停在历史版本；
- `docs/automation.md` 中 `gateway.control_plane.enabled=false` 历史回滚路径
  描述需要明确标注为历史兼容，不作为当前默认路径。

### 错误功能描述

- `docs/faq.md` 仍写“当前版本没有 ACP 入口”；ACP 自 v1.2.2 起提供，
  当前已有稳定 session ID、生命周期扩展与 workspace 校验。

### 导航混杂

- `README.md`、`docs/README.md` 同时混合当前手册、当前契约、最近 release
  notes、历史 release notes、release checklist、milestone gate 报告；
- 历史资料应主要经由 `docs/archive/README.md` 检索。

### 字段规则重复

当前公共/管理/内部字段可见性规则分散在：

```text
docs/architecture-contracts.md
docs/deprecations.md
docs/m2-serve-attach.md
docs/session-lifecycle.md
docs/m3-dashboard.md
docs/m2-session-search.md
docs/m2-observability.md
```

目标是 `docs/architecture-contracts.md` 作为唯一完整表，其余文档只写本入口
必须说明的摘要并链接。

## 4. 文档编写规则

1. 当前文档只描述当前版本事实；历史行为写入“兼容/历史”小节或 release notes。
2. 当前版本号只要求在 `README.md`、`docs/README.md`、`PLAN.md`、
   `CHANGELOG.md` 保持一致；其他文档用“自 vX 引入”描述，不重复“当前版本”。
3. 历史 release notes、archive 文档不重写正文。
4. 公共响应使用稳定 `session_id`；`conversation_id`、`active_session_id`、
   `parent_session_id`、segment/binding 不得描述为公共字段；search/audit/delete
   plan 明确标注为管理/审计输出。
5. 新增或移动文档必须更新 `docs/README.md` 或 `docs/archive/README.md`。
6. 发布前必须同步 CHANGELOG、release notes、README/docs README 版本、
   PLAN 基线，并通过 `make docs-check`。

## 5. 自动检查计划

新增 `scripts/check-docs.sh` 并由 `make docs-check` / `make gate` 调用：

- 必需文件存在；
- `README.md` / `docs/README.md` / `PLAN.md` / `CHANGELOG.md` 当前正式版本一致；
- 最新 release notes 文件存在并被索引；
- 相对 Markdown 链接目标存在；
- 当前文档禁止出现过期版本标记与错误描述（允许 archive/release notes）；
- 保护公共字段可见性口径（详细允许列表见脚本）。

## 6. 执行任务

- [x] v1.28-00 文档盘点与治理基线；
- [x] v1.28-01 修复过期版本/schema/功能事实；
- [x] v1.28-02 重构 README/docs README 导航；
- [x] v1.28-03 收口公共契约与字段可见性说明；
- [x] v1.28-04 归档已完成计划并清理索引；
- [x] v1.28-05 增加 check-docs 自动检查并纳入 gate/CI；
- [x] v1.28-06 固化发布流程检查；
- [x] v1.28-07 最终验证与记录。

验证：

```text
make docs-check
make check
make gate
```
