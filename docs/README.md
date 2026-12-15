# Shelton 文档

> 适用版本：M0–M15。v1.1.0 已发布（tag → `956f6ef`，2026-12-03；本地同步边界
> 已确认）；v1.2.0–v1.2.2 已发布（2026-12-05；v1.2.1 修复 v1.2.0 Windows
> SQLite URI 启动缺陷，v1.2.2 加入 ACP per-session workspace 与
> `session/load`）；v1.3.0（M7）已发布（tag `v1.3.0` → `da46091`，2026-12-06；
> Release run `47622668098`）；v1.4.0（M8）已发布（tag `v1.4.0` → `81da482`，
> Release run `47654673255`；零迁移，schema 仍 v5）。v1.5.0（M9，联网与
> 互操作）已发布（tag `v1.5.0` → `d05cc52`，Release run `47724063981`；
> 默认关闭的 Web 工具、NetGuard 与 MCP Streamable HTTP）。v1.6.0（M10，模型
> 与上下文韧性）已发布（tag `v1.6.0` → `7c4cf69`，Release run `47823294043`）：
> 模型元数据覆盖、Provider 超时/重试、doctor 模型诊断、上下文估算与 gateway
> 后台压缩。v1.7.0（M11，多模态与附件）已发布（tag `v1.7.0` → `2f5f8ee`，
> Release run `47847170939`）：图片/文本/PDF 附件统一入口、内容寻址存储、
> 视觉能力降级与 retention/EXIF。
> 本页是文档入口；README 提供最短上手路径，本目录提供完整参考、运维手册和开发
> 约定。

## 1. 第一次使用

| 文档 | 内容 |
|---|---|
| [README](../README.md) | 项目简介、5 分钟安装与首次对话 |
| [getting-started.md](./getting-started.md) | 从零安装、配置 provider、chat/serve、验收步骤 |
| [configuration.md](./configuration.md) | `config.yaml`/`.env`/profile 完整参考 |
| [providers.md](./providers.md) | OpenAI-compatible、Anthropic、Responses、fallback、多 key |
| [models.md](./models.md) | 模型目录、`model.metadata`、超时/重试、doctor 诊断、上下文估算与后台压缩 |
| [troubleshooting.md](./troubleshooting.md) | 常见错误、日志、锁、数据库、provider、gateway、权限 |
| [faq.md](./faq.md) | 常见问题与设计取舍 |
| [migration.md](./migration.md) | 从 Hermes Agent 或 Claude Code 迁移 |
| [release-notes-v1.0.0.md](./archive/release-notes/release-notes-v1.0.0.md) | v1.0.0 亮点、安装/升级与已知限制 |
| [release-notes-v1.1.0.md](./archive/release-notes/release-notes-v1.1.0.md) | v1.1.0 Gateway 控制面、升级/回滚与已知限制 |
| [release-notes-v1.9.md](./archive/release-notes/release-notes-v1.9.md) | v1.9.0 安全治理发布说明 |
| [release-notes-v1.10.md](./archive/release-notes/release-notes-v1.10.md) | v1.10.0 可观测性与自动化收尾发布说明 |
| [release-notes-v1.11.md](./archive/release-notes/release-notes-v1.11.md) | v1.11.0 CLI 与 Paseo 交互增强发布说明 |
| [release-notes-v1.11.1.md](./archive/release-notes/release-notes-v1.11.1.md) | v1.11.1 ACP 命令发现修复说明 |
| [release-notes-v1.8.md](./archive/release-notes/release-notes-v1.8.md) | v1.8.0 durable queue/恢复发布说明 |
| [release-notes-v1.7.md](./archive/release-notes/release-notes-v1.7.md) | v1.7.0 多模态与附件发布说明 |
| [release-notes-v1.6.md](./archive/release-notes/release-notes-v1.6.md) | v1.6.0 模型与上下文韧性说明 |
| [release-notes-v1.5.md](./archive/release-notes/release-notes-v1.5.md) | v1.5.0 Web 工具、NetGuard、MCP Streamable HTTP 发布说明 |
| [release-notes-v1.4.md](./archive/release-notes/release-notes-v1.4.md) | v1.4.0 只读在线检索、统一命令面、在线删除、事件 SSE 与自动标题 |
| [release-notes-v1.3.md](./archive/release-notes/release-notes-v1.3.md) | v1.3.0 预算硬保护、会话生命周期、指标、保留治理与 attach 对齐 |
| [release-notes-v1.2.2.md](./archive/release-notes/release-notes-v1.2.2.md) | v1.2.2 ACP 多项目工作区、会话恢复与 provider 修复 |
| [release-notes-v1.2.1.md](./archive/release-notes/release-notes-v1.2.1.md) | v1.2.1 Windows SQLite URI 启动修复与发布门禁 |
| [release-notes-v1.2.0.md](./archive/release-notes/release-notes-v1.2.0.md) | v1.2.0 ACP/Web/事件游标/LRU、升级/回滚与已知限制 |
| [v1.1-release-checklist.md](./archive/reports/v1.1-release-checklist.md) | v1.1.0 本地门禁、演练与发布日步骤 |
| [v1.2-release-checklist.md](./archive/reports/v1.2-release-checklist.md) | v1.2.0 发布结果、v1.2.1 补丁与发布日步骤 |
| [v1.2.2-release-checklist.md](./archive/reports/v1.2.2-release-checklist.md) | v1.2.2 本机门禁、升级/部署演练与发布日步骤 |
| [v1.5-release-checklist.md](./archive/reports/v1.5-release-checklist.md) | v1.5.0 本机门禁、发布材料与发布日步骤 |
| [v1.9-release-checklist.md](./archive/reports/v1.9-release-checklist.md) | v1.9.0 安全治理门禁与发布结果 |
| [v1.10-release-checklist.md](./archive/reports/v1.10-release-checklist.md) | v1.10.0 门禁与发布结果 |
| [v1.11-release-checklist.md](./archive/reports/v1.11-release-checklist.md) | v1.11.0 门禁与发布结果 |
| [v1.11.1-release-checklist.md](./archive/reports/v1.11.1-release-checklist.md) | v1.11.1 门禁与发布结果 |
| [v1.8-release-checklist.md](./archive/reports/v1.8-release-checklist.md) | v1.8.0 本机门禁、迁移与发布结果 |
| [v1.7-release-checklist.md](./archive/reports/v1.7-release-checklist.md) | v1.7.0 本机门禁、发布材料与发布结果 |
| [v1.6-release-checklist.md](./archive/reports/v1.6-release-checklist.md) | v1.6.0 本机门禁、发布材料与发布结果 |
| [v1.4-release-checklist.md](./archive/reports/v1.4-release-checklist.md) | v1.4.0 本机门禁、发布材料与发布日步骤 |
| [v1.3-release-checklist.md](./archive/reports/v1.3-release-checklist.md) | v1.3.0 本机门禁、发布材料与发布日步骤 |

## 2. 使用手册

| 文档 | 内容 |
|---|---|
| [tools.md](./tools.md) | 内置工具、工具集、审批、执行后端、artifacts |
| [attachments.md](./attachments.md) | 图片/文本附件、CLI/Telegram/Web/ACP 入口、存储、限额与回滚 |
| [durable-automation.md](./durable-automation.md) | durable queue、重启恢复、at-most-once、队列 CLI/API 与 schema v6 |
| [web.md](./web.md) | Web 工具、NetGuard SSRF 底线、搜索 provider、审计与限制 |
| [memory.md](./memory.md) | `MEMORY.md`/`USER.md`、格式、上限、冻结与 Curator |
| [skills.md](./skills.md) | `SKILL.md`、发现、调用、管理、Hub、bundles |
| [automation.md](./automation.md) | cron 定时任务与子 Agent 委派 |
| [gateways.md](./gateways.md) | Telegram、Webhook、配对、路由、投递；v1.1 持久 inbox/outbox 控制面 |
| [m2-serve-attach.md](./m2-serve-attach.md) | 常驻运行时、本地 API、attach、崩溃恢复 |
| [acp.md](./acp.md) | ACP v1 编辑器桥、workspace、审批、取消与限制 |
| [m3-dashboard.md](./m3-dashboard.md) | 本地 Web Dashboard、认证与操作边界 |
| [web-chat.md](./web-chat.md) | Web chat shell：token、session key、控制面/降级、审批与浏览器验收 |
| [m2-session-search.md](./m2-session-search.md) | 跨会话检索、过滤、游标 |
| [session-lifecycle.md](./session-lifecycle.md) | `session list/show/delete`、级联删除、审计与限制 |
| [m3-checkpoint.md](./m3-checkpoint.md) | workspace 快照与回滚 |
| [m3-curator.md](./m3-curator.md) | 记忆/技能使用审查与建议 |
| [m2-observability.md](./m2-observability.md) | usage、成本、审计与保留期、doctor（含容量报告）、`/healthz`、`/local/metrics` |
| [m2-mcp.md](./m2-mcp.md) | MCP server 配置（stdio/Streamable HTTP）、隔离与审批 |

## 3. 安全与运维

| 文档 | 内容 |
|---|---|
| [security.md](./security.md) | 威胁模型、审批、路径、密钥、gateway、备份 |
| [security-governance.md](./security-governance.md) | 审批策略、审计查询、age 加密备份与安全诊断 |
| [../SECURITY.md](../SECURITY.md) | 漏洞报告、支持版本与安全范围 |
| [limitations.md](./limitations.md) | 当前已知限制与发布门禁 |
| [deploy.md](./deploy.md) | 安装、systemd/launchd/Compose、升级、备份/恢复 |
| [update.md](./update.md) | 检查、升级、回滚与 Paseo Agent 重载 |
| [release-notes-v1.11.2.md](./archive/release-notes/release-notes-v1.11.2.md) | v1.11.2 一键自更新说明 |
| [v1.11.2-release-checklist.md](./archive/reports/v1.11.2-release-checklist.md) | v1.11.2 门禁与发布结果 |
| [release-notes-v1.11.3.md](./archive/release-notes/release-notes-v1.11.3.md) | v1.11.3 Dashboard 导航说明 |
| [v1.11.3-release-checklist.md](./archive/reports/v1.11.3-release-checklist.md) | v1.11.3 门禁与发布结果 |
| [release-notes-v1.12.md](./archive/release-notes/release-notes-v1.12.md) | v1.12.0 会话恢复、分支与归档 |
| [release-notes-v1.12.1.md](./archive/release-notes/release-notes-v1.12.1.md) | v1.12.1 Gateway Discovery 补丁 |
| [release-notes-v1.12.2.md](./archive/release-notes/release-notes-v1.12.2.md) | v1.12.2 Gateway Discovery TCP URL 修复 |
| [release-notes-v1.13.md](./archive/release-notes/release-notes-v1.13.md) | v1.13.0 跨入口 ACP 生命周期与凭据韧性 |
| [release-notes-v1.14.md](./archive/release-notes/release-notes-v1.14.md) | v1.14.0 模型、会话、Dashboard 与插件兼容 |
| [release-notes-v1.15.md](./archive/release-notes/release-notes-v1.15.md) | v1.15.0 Model 管理体验统一 |
| [release-notes-v1.16.md](./archive/release-notes/release-notes-v1.16.md) | v1.16.0 内部契约统一（不删旧） |
| [release-notes-v1.17.md](./archive/release-notes/release-notes-v1.17.md) | v1.17.0 删除 legacy gateway 与重复命令路径 |
| [release-notes-v1.18.md](./release-notes-v1.18.md) | v1.18.0 工具快照与技能兼容边界 |
| [release-notes-v1.19.md](./release-notes-v1.19.md) | v1.19.0 配置、运维与文档收口 |
| [release-notes-v1.20.md](./release-notes-v1.20.md) | v1.20.0 配置热更新并发安全与真实 Apply |
| [release-notes-v1.21.md](./release-notes-v1.21.md) | v1.21.0 文档与旧 gate 归档 |
| [release-notes-v1.22.md](./release-notes-v1.22.md) | v1.22.0 诊断、指标与 gate 收口 |
| [release-notes-v1.23.md](./release-notes-v1.23.md) | v1.23.0 snapshot/config 版本进入审计 |
| [release-notes-v1.25.md](./release-notes-v1.25.md) | v1.25.0 兼容逻辑边界收口 |
| [release-notes-v1.26.md](./release-notes-v1.26.md) | v1.26.0 隐藏 session segment/binding |
| [v1.12.0-release-checklist.md](./archive/reports/v1.12.0-release-checklist.md) | v1.12.0 门禁与发布步骤（待发布） |
| [release.md](./release.md) | 跨平台构建、校验和、签名、Docker、CI 发布 |
| [v1-release-checklist.md](./v1-release-checklist.md) | v1.0.0 发布检查清单与发布日步骤 |
| [windows.md](./windows.md) | Windows 原生限制与 WSL2 验收 |

## 4. 开发与贡献

| 文档 | 内容 |
|---|---|
| [development.md](./development.md) | 环境、目录、依赖规则、质量门禁、扩展点 |
| [testing.md](./testing.md) | 自动化 demo、测试覆盖与手工验收 |
| [ARCH.md](../ARCH.md) | 当前实现的架构总结 |
| [CHANGELOG.md](../CHANGELOG.md) | 版本变更记录 |
| [design.md](../design.md) | 架构、数据模型与安全模型的唯一事实来源 |
| [PLAN.md](../PLAN.md) | 任务状态、验收标准与进度日志 |
| [CLAUDE.md](../CLAUDE.md) | Claude Code 在本仓库的工作约定 |
| [Agent.md](../Agent.md) | AI Agent 概念、范式与产品形态参考 |

## 5. 里程碑与专项文档

| 文档 | 内容 |
|---|---|
| [m1-demo.md](./m1-demo.md) | M1 可重复 demo 与安全语料 |
| [m2-mvp-demo.md](./archive/reports/m2-mvp-demo.md) | M2 真实二进制 MVP demo |
| [m2-soak-report.md](./archive/reports/m2-soak-report.md) | Soak 方法、10 分钟结果与 72h 门禁 |
| [m3-gate-report.md](./archive/reports/m3-gate-report.md) | M3 集成门禁、测量与验收映射 |
| [m4-perf-report.md](./archive/reports/m4-perf-report.md) | M4-04 性能基线、故障演练与已知限制 |
| [m6-gate-report.md](./archive/reports/m6-gate-report.md) | M6/v1.2 集成 demo、零迁移、回归与门禁结果 |
| [m2-cron.md](./m2-cron.md) | Cron 详细配置、调度语义与限制 |
| [m2-subagent.md](./m2-subagent.md) | 子 Agent 隔离、结果回传与取消 |
| [m2-telegram-gateway.md](./m2-telegram-gateway.md) | Telegram 详细配置与验收 |
| [m2-webhook-gateway.md](./m2-webhook-gateway.md) | Webhook 签名、协议与状态码 |
| [m3-docker-backend.md](./m3-docker-backend.md) | Docker 执行后端 |
| [m3-ssh-backend.md](./m3-ssh-backend.md) | SSH 执行后端 |
| [m3-anthropic-adapter.md](./m3-anthropic-adapter.md) | Anthropic Messages adapter |
| [m3-responses-fallback.md](./m3-responses-fallback.md) | Responses、fallback、credential pool |
| [m3-skills-hub.md](./m3-skills-hub.md) | Skills Hub 导入、lock 与 bundles |
| [m3-curator.md](./m3-curator.md) | Curator 建议、应用与回滚 |
| [m3-checkpoint.md](./m3-checkpoint.md) | Checkpoint/Rollback 细节 |
| [m3-dashboard.md](./m3-dashboard.md) | Dashboard 页面、API 与安全 |

## 6. 阅读顺序建议

- **只想尽快对话**：README → [getting-started.md](./getting-started.md)；
- **配置真实 provider**：[providers.md](./providers.md) → [configuration.md](./configuration.md)；
- **部署到服务器**：[deploy.md](./deploy.md) → [security.md](./security.md) → [troubleshooting.md](./troubleshooting.md)；
- **开发新工具或 provider**：[development.md](./development.md) → [design.md](../design.md) → [ARCH.md](../ARCH.md)；
- **从其他 Agent 迁移**：[migration.md](./migration.md)。

文档中的命令均使用 `shelton`；从源码运行时等价使用 `./bin/shelton`。示例 home
使用 `~/.shelton`，可通过 `SHELTON_HOME` 或 `--home` 覆盖。

| [deprecations.md](./deprecations.md) | v1.16 契约统一与 deprecated 路径 |

| [ADR 0001: single listener](./adr/0001-single-listener.md) | v1.19 单 listener 决策 |

## 历史归档

已完成版本的发布说明、历史报告、plan 和发布检查清单位于
[docs/archive](./archive/README.md)。历史 milestone gate 脚本位于
`scripts/archive/gates/`；当前只推荐 `make check` / `make gate` / `make gate-full`。
