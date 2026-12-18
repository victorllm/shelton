# Shelton 文档

> 当前版本：v1.56.0（2026-12-18，schema v16）。
> 最新发布：PolicyEngine 唯一决策点、ApprovalService 拆分、资源绑定纵深防御与统一策略审计。
> 版本历史见 [CHANGELOG.md](../CHANGELOG.md)；历史资料见
> [docs/archive/README.md](./archive/README.md)。
>
> 本页是文档导航：当前文档只描述当前版本事实；历史发布记录与归档资料单独索引。
> 文档维护规则见 [doc-governance.md](./doc-governance.md)。

## 1. 当前用户文档

| 文档 | 内容 |
|---|---|
| [README](../README.md) | 项目简介、安装与 5 分钟快速开始 |
| [getting-started.md](./getting-started.md) | 从零安装、配置 provider、chat/serve、验收 |
| [configuration.md](./configuration.md) | `config.yaml` / `.env` / profile 完整参考 |
| [providers.md](./providers.md) | OpenAI-compatible、Anthropic、Responses、fallback、key pool |
| [models.md](./models.md) | 模型目录、`model.metadata`、超时重试、上下文估算 |
| [deploy.md](./deploy.md) | systemd/launchd/Compose、升级、备份恢复 |
| [update.md](./update.md) | 升级检查、回滚、Paseo Agent 重载 |
| [windows.md](./windows.md) | Windows 原生限制与 WSL2 |
| [troubleshooting.md](./troubleshooting.md) | 常见错误排查 |
| [faq.md](./faq.md) | 常见问题与设计取舍 |
| [migration.md](./migration.md) | 从 Hermes Agent 或 Claude Code 迁移 |
| [limitations.md](./limitations.md) | 当前已知限制与发布门禁 |

## 2. 接口、架构与契约

| 文档 | 内容 |
|---|---|
| [architecture-contracts.md](./architecture-contracts.md) | canonical core、兼容边界、public/admin/internal 可见性 |
| [m2-serve-attach.md](./m2-serve-attach.md) | serve、attach、Local API/SSE、崩溃恢复 |
| [session-lifecycle.md](./session-lifecycle.md) | 稳定会话 ID、list/show/delete、resume/fork/archive |
| [acp.md](./acp.md) | ACP v1 编辑器桥、workspace、审批、生命周期扩展 |
| [web-chat.md](./web-chat.md) | Web chat shell 与控制面 |
| [m3-dashboard.md](./m3-dashboard.md) | Dashboard 页面、API、认证与操作边界 |
| [m2-observability.md](./m2-observability.md) | usage、审计、doctor、healthz、metrics |
| [m2-session-search.md](./m2-session-search.md) | 跨会话检索、过滤与游标 |
| [deprecations.md](./deprecations.md) | deprecated 路径与字段可见性范围 |
| [gateways.md](./gateways.md) | Telegram/Webhook、配对、路由、投递 |
| [m2-telegram-gateway.md](./m2-telegram-gateway.md) | Telegram 详细配置与验收 |
| [m2-webhook-gateway.md](./m2-webhook-gateway.md) | Webhook 签名、协议与状态码 |
| [tools.md](./tools.md) | 内置工具、工具集、审批、执行后端、artifacts |
| [attachments.md](./attachments.md) | 图片/文本/PDF 附件 |
| [m2-mcp.md](./m2-mcp.md) | MCP server 配置、隔离与审批 |
| [m2-cron.md](./m2-cron.md) | Cron 详细配置与调度语义 |
| [m2-subagent.md](./m2-subagent.md) | 子 Agent 隔离、结果回传与取消 |
| [automation.md](./automation.md) | cron 与子 Agent 总览 |
| [durable-automation.md](./durable-automation.md) | durable queue、重启恢复与 at-most-once |
| [memory.md](./memory.md) | `MEMORY.md`/`USER.md`、冻结与 Curator |
| [skills.md](./skills.md) | `SKILL.md`、发现、Hub、bundles |
| [m3-docker-backend.md](./m3-docker-backend.md) | Docker 执行后端 |
| [m3-ssh-backend.md](./m3-ssh-backend.md) | SSH 执行后端 |
| [m3-anthropic-adapter.md](./m3-anthropic-adapter.md) | Anthropic Messages adapter |
| [m3-responses-fallback.md](./m3-responses-fallback.md) | Responses、fallback、credential pool |
| [m3-skills-hub.md](./m3-skills-hub.md) | Skills Hub 导入、lock 与 bundles |
| [m3-curator.md](./m3-curator.md) | Curator 建议、应用与回滚 |
| [m3-checkpoint.md](./m3-checkpoint.md) | Checkpoint/Rollback |
| [web.md](./web.md) | Web 工具、NetGuard、搜索 provider |
| [security.md](./security.md) | 威胁模型、审批、路径、密钥、gateway、备份 |
| [security-governance.md](./security-governance.md) | 审批策略、审计查询、age 加密备份 |

## 3. 开发与发布

| 文档 | 内容 |
|---|---|
| [development.md](./development.md) | 开发环境、目录、依赖规则、扩展点 |
| [testing.md](./testing.md) | 自动化 demo、测试覆盖与手工验收 |
| [release.md](./release.md) | 跨平台构建、校验和、签名、Docker、CI 发布 |
| [doc-governance.md](./doc-governance.md) | 文档事实来源、分类与维护规则 |
| [deprecations.md](./deprecations.md) | 兼容/弃用路径 |
| [CHANGELOG.md](../CHANGELOG.md) | 版本变更时间线 |
| [PLAN.md](../PLAN.md) | 当前任务、基线 |
| [CLAUDE.md](../CLAUDE.md) | Claude Code 工作约定 |
| [ARCH.md](../ARCH.md) | 当前实现架构摘要 |
| [design.md](../design.md) | 架构、数据模型与安全模型参考 |
| [Agent.md](../Agent.md) | AI Agent 概念参考 |

## 4. 版本发布说明

当前版本及最近版本的发布说明：

| 文档 | 内容 |
|---|---|
| [release-notes-v1.56.0.md](./release-notes-v1.56.0.md) | v1.56.0 G1–G10 kernel 垂直迁移与收口 |
| [release-notes-v1.55.0.md](./release-notes-v1.55.0.md) | v1.55.0 半迁移增量与执行计划落地 |
| [release-notes-v1.54.0.md](./release-notes-v1.54.0.md) | v1.54.0 ContractCommandService 垂直迁移与 V2/V3 基础收口 |
| [release-notes-v1.51.0.md](./release-notes-v1.51.0.md) | v1.51.0 P0-2 kernel 端口、查询与适配器增量收口 |
| [release-notes-v1.50.0.md](./release-notes-v1.50.0.md) | v1.50.0 P0-2 kernel 端口与基础迁移收口 |
| [release-notes-v1.40.0.md](./release-notes-v1.40.0.md) | v1.40.0 P0-2 Runtime 端口与基础收口 |
| [release-notes-v1.39.0.md](./release-notes-v1.39.0.md) | v1.39.0 kernel Runtime ports 与事件/会话基础迁移 |
| [release-notes-v1.38.0.md](./release-notes-v1.38.0.md) | v1.38.0 AgentRunner 分解与 kernel Runtime 骨架 |
| [release-notes-v1.37.0.md](./release-notes-v1.37.0.md) | v1.37.0 Policy V2 唯一决策点、执行绑定与统一审计 |
| [release-notes-v1.36.md](./release-notes-v1.36.md) | v1.36.0 状态闭环、持久端口与 Runtime 薄化 |
| [release-notes-v1.35.md](./release-notes-v1.35.md) | v1.35.0 持久化投递、统一策略、Runtime 拆分与架构门禁 |
| [release-notes-v1.34.md](./release-notes-v1.34.md) | v1.34.0 主流程拆分、迁移硬门禁与 ToolSnapshot 持久化 |
| [release-notes-v1.33.md](./release-notes-v1.33.md) | v1.33.0 迁移硬门禁与增量核心拆分 |
| [release-notes-v1.32.md](./release-notes-v1.32.md) | v1.32.0 localapi 收口、事件身份与继续核心拆分 |
| [release-notes-v1.31.md](./release-notes-v1.31.md) | v1.31.0 contract/localapi 边界收口与依赖 allowlist |
| [release-notes-v1.30.md](./release-notes-v1.30.md) | v1.30.0 契约/状态收口与依赖边界强化 |
| [release-notes-v1.29.md](./release-notes-v1.29.md) | v1.29.0 internal/app 模块化拆解 |
| [release-notes-v1.28.md](./release-notes-v1.28.md) | v1.28.0 文档治理与一致性门禁 |
| [release-notes-v1.27.md](./release-notes-v1.27.md) | v1.27.0 公开契约与 SSE 会话身份收口 |
| [release-notes-v1.26.md](./release-notes-v1.26.md) | v1.26.0 隐藏 session segment/binding |
| [release-notes-v1.25.md](./release-notes-v1.25.md) | v1.25.0 兼容逻辑边界收口（并入 v1.26.0） |
| [release-notes-v1.23.md](./release-notes-v1.23.md) | v1.23.0 snapshot/config 版本进入审计 |
| [release-notes-v1.22.md](./release-notes-v1.22.md) | v1.22.0 诊断、指标与 gate 收口 |
| [release-notes-v1.21.md](./release-notes-v1.21.md) | v1.21.0 文档与旧 gate 归档 |
| [release-notes-v1.20.md](./release-notes-v1.20.md) | v1.20.0 配置热更新并发安全与真实 Apply |
| [release-notes-v1.19.md](./release-notes-v1.19.md) | v1.19.0 配置、运维与文档收口 |
| [release-notes-v1.18.md](./release-notes-v1.18.md) | v1.18.0 工具快照与技能兼容边界 |
| [CHANGELOG.md](../CHANGELOG.md) | 完整版本变更时间线 |

更早版本（v1.0.0–v1.17）发布说明、release checklist、gate/性能报告和设计快照见
[docs/archive/README.md](./archive/README.md)。

## 5. 阅读顺序建议

- **只想尽快对话**：README → [getting-started.md](./getting-started.md)；
- **配置真实 provider**：[providers.md](./providers.md) → [configuration.md](./configuration.md)；
- **部署到服务器**：[deploy.md](./deploy.md) → [security.md](./security.md) → [troubleshooting.md](./troubleshooting.md)；
- **接口/会话集成**：[architecture-contracts.md](./architecture-contracts.md) → [m2-serve-attach.md](./m2-serve-attach.md) / [acp.md](./acp.md)；
- **开发新工具或 provider**：[development.md](./development.md) → [design.md](../design.md) → [ARCH.md](../ARCH.md)；
- **从其他 Agent 迁移**：[migration.md](./migration.md)。

文档中的命令均使用 `shelton`；从源码运行时等价使用 `./bin/shelton`。示例 home
使用 `~/.shelton`，可通过 `SHELTON_HOME` 或 `--home` 覆盖。

## 历史归档

已完成版本的发布说明、历史报告、计划与发布检查清单位于
[docs/archive](./archive/README.md)。历史 milestone gate 脚本位于
`scripts/archive/gates/`；当前只推荐 `make check` / `make gate` / `make gate-full`。
