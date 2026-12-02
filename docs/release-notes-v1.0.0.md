# Shelton v1.0.0 发布说明

> 计划发布日期：2026-12-02 · 版本：`v1.0.0` · 状态：发布材料已准备，tag 与
> GitHub Release 由维护者执行。发布检查清单见
> [v1-release-checklist.md](./v1-release-checklist.md)。

Shelton 是一个**本地优先、自托管、单二进制 personal agent**：对话、工具、
记忆、技能、cron、子 Agent、Telegram/Webhook 和本地 API 都在一个进程里，
数据保存在本地 SQLite 与 Markdown 文件。

## 亮点

- **一个二进制**：`shelton chat`、`serve`/`attach`、cron、本地 HTTP API 与
  Dashboard，无 cgo、无外部数据库、无消息队列。
- **可接多种模型**：OpenAI Chat Completions、OpenAI Responses、Anthropic
  Messages，以及任意 OpenAI-compatible 端点；支持 fallback 链与多 key 池。
- **安全默认值**：审批 + 硬黑名单、workspace 路径守卫、gateway 默认拒绝、
  密钥只进 `.env`、Docker 只读根/无网络、SSH 严格 host key。
- **长期运行**：SQLite WAL/FTS5、崩溃恢复、usage/成本、每日 JSONL 审计、
  `/healthz`、systemd/launchd/Compose 示例与备份/恢复。
- **可扩展**：技能、MCP（stdio）、skills Hub 导入、bundles、checkpoint/
  rollback、Web Dashboard。

## 安装

从 GitHub Release 下载并校验安装：

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version v1.0.0
```

从本地归档安装：

```bash
bash install.sh --version v1.0.0 --base-url file:///path/to/dist
```

`install.sh` 只接受 HTTPS/`file://`，默认校验 `SHA256SUMS`，创建 0700 目录
与 0600 文件，不覆盖已有 `config.yaml`/`.env`。首次使用见
[getting-started.md](./getting-started.md)。

## 升级

先备份，再覆盖安装：

```bash
shelton backup --out ~/shelton-pre-v1.0.0.tar.gz
bash install.sh --version v1.0.0
shelton doctor
```

`install.sh` 会替换二进制并保留现有配置、`.env`、记忆与数据库。v1.0.0 是首个
正式版本，没有需要迁移的旧 schema；从开发快照升级前仍建议备份。

## 兼容性

- Linux/macOS 为一级平台；Windows 为 best-effort，建议在 WSL2 中运行。
- Go 1.25+ 从源码构建；发布二进制为 `CGO_ENABLED=0`。
- 需要 Unix socket 的功能在 Windows 上使用回环 TCP；详见
  [windows.md](./windows.md)。

## 验证记录

| 门禁 | 结果 |
|---|---|
| `make check`（fmt/vet/test/test-race/build） | 通过 |
| `make m4-gate`（性能/故障演练） | PASS |
| `make release VERSION=v1.0.0` + `sha256sum -c` | PASS，五平台归档 |
| 干净 profile 安装（`make deploy-smoke`） | PASS |
| 升级 + 配置/记忆保留（`make upgrade-smoke`） | PASS |
| 备份/恢复 | PASS（`deploy-smoke`、`upgrade-smoke`、M4 演练） |

macOS/Windows/WSL、真实 Docker、干净 VM、真实 systemd reboot、真实 Telegram
与 72h soak 仍需在发布日按 [testing.md](./testing.md) 的人工门禁执行。

## 已知限制

- 运行时 session actor 不淘汰（设计中的 LRU 128/45 分钟未实现），内存随不同
  session key 数量增长；长期高频创建新 key 需定期重启。
- `agent.max_tokens_per_turn`/`max_cost_per_session_usd` 不会硬停止；没有
  Prometheus `/metrics` 与轮次间后台压缩。
- Windows 原生进程树、PTY、Unix socket 与权限语义受限。
- 没有 Slack/Discord/Matrix 等更多 gateway、语音发送、消息编辑、ACP 入口。
- 完整列表见 [limitations.md](./limitations.md)。

## 许可证

v1.0.0 经维护者确认**不添加 LICENSE 文件**；默认保留所有权利。详见
[README.md](../README.md) 的“许可证”一节。
