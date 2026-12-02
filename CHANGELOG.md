# Changelog

本项目的主要变更记录在此文件。格式参考
[Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循
[Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [1.0.0] - 2026-12-02

首个 v1.0 版本：单二进制、本地优先、自托管的 personal agent。

### Added

- CLI：`chat`（流式、`--resume`、管道/one-shot）、`serve`、`attach`、
  `config check`、`doctor`、`usage`、`session search`、`cron`、`pairing`、
  `skills`、`curator`、`checkpoint` 与 `backup`/`restore`。
- Agent：分层 system prompt 与冻结快照、工具循环与同批并行执行、审批与硬
  黑名单、上下文压缩、`MEMORY.md`/`USER.md`、技能、`session_search`、子
  Agent、cron、stdio MCP。
- Provider：OpenAI Chat Completions、OpenAI Responses、Anthropic Messages；
  fallback 链、credential pool、定价/usage 统计与辅助压缩模型。
- 执行环境：local、加固 Docker（只读根、cap-drop、no-new-privileges、默认无
  网络）与 SSH（严格 host key）；文件工具统一 PathGuard 与原子写。
- Gateway：Telegram 长轮询、Webhook HMAC、配对/allowlist/默认拒绝、消息分片
  与有界重试。
- 运维：SQLite WAL/FTS5、每日 JSONL 审计、`/healthz`、systemd/launchd/
  Compose 示例、`install.sh`、五平台 release 归档 + `SHA256SUMS`、
  Dockerfile 与 GHCR 发布 workflow。
- Dashboard：只读会话/记忆/技能/cron/配置/日志/用量/健康页面；cron 操作要求
  同源与显式确认，并写审计。
- 数据保护：`VACUUM INTO` 备份 + manifest、`restore --yes`、shadow git
  checkpoint/rollback。
- 文档：入门、配置、provider、工具、记忆、技能、自动化、gateway、安全、
  排障、FAQ、迁移、部署、发布、测试与已知限制。

### Security

- 密钥只从 `.env`/进程环境读取；日志、审计、错误和 Dashboard 统一脱敏。
- gateway 默认拒绝未授权用户；配对码不写日志。
- Skills Hub 导入做注入/凭据扫描并记录 lock 与 SHA256。
- SSH 使用 `BatchMode`、严格 host key 与 `IdentitiesOnly`；Docker 默认无网络。
- 详见 [docs/security.md](./docs/security.md) 与
  [SECURITY.md](./SECURITY.md)。

### Known limitations

- 运行时 session actor 不淘汰（设计中的 LRU 128/45 分钟未实现）；内存随不同
  session key 数量增长，长期高频创建新 key 需定期重启。
- `agent.max_tokens_per_turn`/`agent.max_cost_per_session_usd` 只校验/展示，
  不会硬停止；没有 Prometheus `/metrics` 与轮次间后台压缩。
- Windows 为 best-effort；Docker/macOS/Windows/干净 VM、真实 systemd
  reboot、真实 Telegram 与 72h soak 仍列为发布前人工门禁。
- 完整列表见 [docs/limitations.md](./docs/limitations.md)。
