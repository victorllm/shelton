# Security Policy / 安全策略

## Supported versions / 支持版本

| Version | Supported |
|---|---|
| 1.4.x | ✅ |
| 1.3.x | ✅ |
| < 1.3 | ❌ |

安全修复只进入当前受支持的主版本；升级前请先按
[docs/deploy.md](./docs/deploy.md) 备份 profile。

## Reporting a vulnerability / 报告漏洞

**请不要在公开 issue 中报告安全问题。**

使用 GitHub 私密漏洞报告：

<https://github.com/victorllm/shelton/security/advisories/new>

报告中请包含：

- 受影响版本与平台（`shelton version` 输出）；
- 最小复现步骤或 PoC；涉及命令时说明审批模式与配置；
- 影响判断（读取文件、命令执行、密钥泄漏、越权 gateway 访问等）；
- 已做的缓解措施。

不要附带真实 API key、Telegram token、SSH 私钥、用户数据或 `~/.shelton`
内容；需要样本时使用脱敏或临时 profile。

维护者为单人项目，目标在 **7 天内确认**并在修复可用后协调披露；修复时间
取决于严重性和可复现性。未经协调，请勿公开细节。

## Scope / 适用范围

以下问题属于安全范围：

- 绕过审批、硬黑名单或无头 `deny` 默认值；
- `PathGuard` 逃逸、符号链接/workspace 约束绕过、受保护路径读写；
- gateway 授权绕过、配对码泄漏或重放、webhook 签名校验缺陷；
- 密钥进入日志、审计、prompt、记忆、Dashboard 或错误信息；
- SQLite/备份/恢复路径穿越、归档成员校验绕过；
- Skills Hub/MCP 导入的路径逃逸、凭据泄漏或未授权执行；
- Web 抓取/搜索的 SSRF、DNS rebinding、重定向绕过、域名策略绕过或审计泄漏；
- MCP Streamable HTTP 的 TLS/重定向/header 泄漏或会话处理缺陷；
- Docker/SSH 后端的隔离或 host key 校验缺陷；
- 发布归档、`install.sh` 校验和或签名验证绕过。

以下通常不属于安全范围（仍欢迎报告，但可能按普通缺陷处理）：

- 模型输出质量、幻觉或 provider 侧故障；
- 第三方 MCP server、技能或用户脚本自身的行为；
- 已经拥有本机账户、profile 目录或 `.env` 读写权限的攻击者；
- 需要用户先批准执行恶意命令才能触发的社会工程；
- 已知设计限制（见 [docs/limitations.md](./docs/limitations.md)）。

## Security defaults / 安全默认值

- `approvals.mode: manual`；无审批前端时危险命令 fail-closed；硬黑名单不可
  关闭。
- gateway 默认拒绝未知用户与未知群组；webhook 只应监听回环地址。
- Web 工具默认关闭；启用后所有模型可控 URL 经过 SSRF/DNS rebinding/
  重定向/大小/超时底线，且不能通过配置关闭基线。
- MCP HTTP 非 loopback 必须 HTTPS、不跟随重定向，header 值不写日志。
- 文件工具限制在 workspace，解析符号链接并拒绝受保护路径。
- Docker 默认 `--network=none`、只读根、`cap-drop=ALL`、
  `no-new-privileges`。
- 备份默认排除 `.env`；恢复要求 `--yes` 并保留 `pre-restore-*`。
- SQLite、记忆和配置是明文；需要更强保护时使用全盘加密或独立机器。

完整威胁模型与加固建议见 [docs/security.md](./docs/security.md)。
