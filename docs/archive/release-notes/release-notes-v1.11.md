# v1.11 发布说明：CLI 与 Paseo 交互增强

> 状态：已发布（2026-12-09；tag `v1.11.0` → `2715bf7`，Release run
> `48196864483`；GitHub Release 7 资产与 GHCR `v1.11.0`/`latest`）。零迁移，
> schema 保持 v6。

## 亮点

- **ACP 就绪检查**：`shelton acp --ensure-serve` 在 serve 不可达时返回可操作
  错误；`shelton paseo doctor` 只读检查 Paseo provider 命令、二进制、serve
  与锁。
- **命令发现**：`shelton acp --print-commands --json` 输出稳定命令元数据；
  `session/new` 增加 `availableCommands`；`/help` 与实际命令面同源。
- **会话/预算可见性**：新增 `/session` 与 `/budget`，显示 ACP/内部会话映射、
  workspace、context、queue、turn/conversation token/cost、上限与 stop reason。
- **附件命令路由**：斜杠命令始终在附件前分流；带图片的命令返回稳定拒绝，
  不进入模型。
- **CLI 运行态**：新增只读 `shelton status`，聚合版本、serve、DB/WAL、queue、
  gateway/cron 与 runtime 状态。
- **P1/P2**：`/doctor`、`/logs [n]`、`/find`、`/sessions`、`/resume` 映射、
  `/compact` 前后 context、bash/zsh/fish completion、`shelton paseo setup`；
  ACP `session/load` 增加工具活动/100 条截断提示；`mcpServers` 保持明确
  不支持并使用 Shelton 自身 MCP 配置。

## 兼容与升级

- 零迁移，schema v6；v1.10 数据可直接升级。
- `acp --ensure-serve` 是显式 flag，旧调用行为不变。
- `/help` 在 ACP/local 命令面不再列出 `/resume`/`/exit`；standalone chat 仍
  支持它们。

## 已知限制

- 未实现 `acp --start-serve` 自动启动；避免并发启动第二个 runtime。
- ACP `mcpServers` 仍明确不支持，Shelton 使用自身 MCP 配置。
- ACP `/resume` 返回映射并指向编辑器 `session/load`/`attach --resume`，不直接
  重绑定当前 ACP session。
- Paseo 未安装/未配置时 `paseo doctor` 只报类别，不修改配置。
- 附件命令拒绝只覆盖 ACP 图片路径；普通消息附件行为不变。
