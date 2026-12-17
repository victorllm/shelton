# 安全模型

> Shelton 是单用户、自托管的本地 Agent。安全目标是防止误操作、密钥泄漏和不受信
> 输入劫持 Agent；它不是多租户沙箱，也不能替代操作系统权限、容器或虚拟机隔离。

## 1. 威胁模型

需要考虑的输入：

- 模型输出与工具参数；
- 项目上下文文件（`.shelton.md`、`AGENTS.md`、`CLAUDE.md` 等）；
- 技能正文与支持文件；
- 记忆文件；
- gateway 入站消息；
- MCP server 返回结果；
- 工具输出、网页/命令输出。

这些全部视为**不可信数据**。Shelton 不会把它们拼进 system prompt 作为指令；技能
正文通过 `<skill>` 块作为 user 消息注入，MCP 结果包装为 `untrusted` envelope。

不在威胁模型内：

- 多租户隔离；
- 抵御拥有本机账户权限的攻击者；
- 抵御恶意 MCP server（它是任意可执行程序）；
- 内核级容器逃逸；
- 模型自身被提示注入后的所有行为。

## 2. 审批与硬黑名单

### 2.1 模式

| 模式 | 行为 |
|---|---|
| `manual`（默认） | 危险命令询问；安全命令直接执行 |
| `smart` | 预留；当前等同 manual |
| `off` | 跳过审批提示，但硬黑名单仍生效 |

`off` 不是关闭安全检查。硬黑名单命令永远不可执行，也不能通过 `/approve` 绕过。

### 2.2 无头模式

cron/subagent/管道 chat 没有审批前端：

- 安全命令可执行；
- 危险命令默认拒绝；
- `approvals.cron_mode: allow_safe` 允许 `command_allowlist` 命中的命令；
- MCP 在 `allow_safe` 下只放行 `readOnlyHint=true` 的工具；
- 超时/取消默认拒绝。

### 2.3 审批不是安全边界

审批分类基于静态命令匹配，可能被编码、别名、脚本、动态拼接绕过。它用于防止
误操作和提供审计，不是沙箱。真正的边界是：

- 操作系统用户权限；
- workspace 路径约束；
- Docker/SSH 隔离；
- 最小权限和备份。

## 3. 路径与文件

`internal/security.PathGuard` 对所有文件工具执行：

1. 相对 workspace 解析；
2. 解析符号链接；
3. 确认最终路径仍在允许根目录内；
4. 拒绝受保护路径。

内置受保护位置（任何配置下都不会被取消）：

- 解析后的 profile home 与 base home（含 `.env`、`config.yaml`、`memories/`、
  `state.db`、技能与备份）；
- `~/.shelton` 与 `~/.ssh`；
- Unix 上的 `/etc`。

`security.protected_paths` 在以上基线上**追加**条目，不能移除内置保护：

```yaml
security:
  protected_paths:
    - '${SHELTON_HOME}/.env'
    - '${SHELTON_HOME}/config.yaml'
    - '${SHELTON_HOME}/memories'
    - "~/.ssh"
    - "/etc"
```

上面的列表是样例配置中的显式条目；即使删掉它们，profile home、`~/.ssh` 与
`/etc` 仍然受保护。相对路径按 workspace 解析。引用 `${VAR}` 的路径请用 YAML
单引号；Windows home 中的 `C:\Users\...` 在双引号标量里会触发 `\U` 非法转义。
SSH 后端使用远端自己的固定保护列表，本地 `protected_paths` 不会映射到远端。

`read_file`/`patch` 还拒绝超过 2 MiB 的文件；文件工具整体拒绝二进制文件、
符号链接逃逸和受保护目录内的写操作。

写入使用原子写，保留已有权限位。不要依赖文件工具保护整个系统；workspace 之外
的破坏仍可能通过 `terminal` 发生，需审批和最小权限。

## 4. 密钥

- 密钥只放 `.env` 或进程环境；
- provider 使用 `api_key_env`；
- 不写日志、数据库、记忆、prompt、审计参数原文；
- 日志 handler 对 API key、Bearer/Authorization、password/token/secret、私钥块、
  URL 凭据做 `[REDACTED]`；
- 错误信息只显示环境变量名；
- `config check` 会警告直接写在 `config.yaml` 中的 `api_key`/`keys`；
- 备份默认排除 `.env`。

脱敏是纵深防御，不是许可：不要在消息、记忆、技能或项目文件中写入密钥。

## 5. 注入与内容扫描

- 项目上下文文件在进入 system prompt 前扫描；
- 技能正文/支持文件在发现和读取时扫描；
- 记忆写入前扫描；
- 工具输出按不可信数据包装；
- MCP 结果包装为 `untrusted: true`。

扫描覆盖常见凭据格式和明显注入模式，不能保证拦截所有攻击。`security.scan_*`
目前始终开启；关闭配置不会禁用扫描。

## 6. Gateway

### 6.1 默认拒绝

- 未知私聊用户：配对或拒绝；
- 未知群组：静默丢弃；
- 全局默认 `default_deny: true`；
- `allow_all_users`/`default_deny: false` 只用于完全可信部署。

### 6.2 Telegram

- token 只从 `.env` 读取；
- 群组默认只响应 @mention/斜杠命令；
- 配对码 1 小时过期、限流、锁定；
- 配对文件 0600；
- 入站附件限制在工作区 `.shelton/gateway-inbox`，拒绝符号链接逃逸；
- 凭据型文件名阻断。

### 6.3 Webhook

- HMAC 共享密钥是唯一凭证；
- 时间窗 ±5 分钟；
- 请求体 64 KiB；
- 幂等 10 分钟；
- 不跟随重定向；
- 回调有界重试；
- 设计上只监听回环地址，公网必须经反向代理 TLS；
- 密钥至少 16 字节，泄露后立即轮换。

### 6.4 命令隐私边界

- 外部 Telegram/Webhook 会话中，`/memory`、`/skills`、`/skills reload` 与
  `/model` 只在私聊可用；群聊、频道、缺失或损坏的 chat metadata 一律
  fail-closed 拒绝，并返回稳定提示。
- 判定只依据 gateway 规范化后的 `ChannelKind` 与 `chat_type`，不信任消息
  内容自报的类型；本地、ACP、Web chat 与外部私聊允许这些命令。
- legacy Router 路径不受 v1.4 策略影响；控制面关闭时回到旧行为。

### 6.5 Web 与 MCP HTTP

**Web 工具（v1.5）**

- `web.enabled` 默认 `false`；关闭时不注册工具、不读取搜索密钥、不发起
  网络请求。
- 所有模型可控 URL 经过 NetGuard：仅 http/https，拒绝 userinfo、非 ASCII
  host、loopback/private/link-local/multicast/unspecified/metadata/
  IPv4-mapped/CGNAT/6to4/NAT64/文档网段；DNS 解析后固定公网 IP 拨号，
  防止 rebinding；重定向逐跳重校验（≤5）；响应大小与总/连接/头超时有界；
  禁用环境代理。
- `allowed_domains`/`denied_domains` 可追加域名策略；deny 优先。Web 工具
  不发送 Cookie/Authorization，不执行 JS，不下载文件。
- `web.enabled=true` 与 `security.ssrf_protection=false` 不能共存，配置
  校验直接拒绝；NetGuard 基线没有关闭开关。
- 搜索密钥只从 `.env`/进程环境读取，错误只报环境变量名；Web 审计只记录
  host+path、状态与字符数，不写 query、正文或 snippet。
- 残余风险：模型仍可能把数据放入公开 URL 的 query/path 造成外带；敏感
  环境应使用 `allowed_domains`。Web 内容按不可信数据处理并做注入扫描。

**MCP Streamable HTTP（v1.5）**

- HTTP 端点必须 `https`；仅 loopback 允许 `http`。拒绝 userinfo、fragment，
  不跟随重定向。
- 配置 header 最多 16 个、值 ≤4 KiB；`Host`/`Content-Length`/`Content-Type`/
  `Accept`/`Connection`/`Mcp-Session-Id` 等由客户端管理。header 值不写日志
  或错误。
- `Mcp-Session-Id` 由客户端管理；会话失效只对 initialize/list 重试一次，
  `tools/call` 不自动重放，避免副作用。
- 所有 MCP 调用仍经过唯一 `PolicyEngine`（默认要求审批，`ApprovalService` 仅处理交互），结果按不可信数据包装。

## 7. 本地 API

- Unix socket：目录 0700、socket 0600；
- 回环 TCP：随机 32 字节 bearer token，写入 0600 文件，不打印；
- 只接受 `127.0.0.1`/`::1`/`localhost`；
- 不做远程认证，不应暴露到非回环地址；
- Dashboard 静态外壳公开，数据 API 需要 bearer token；
- Dashboard 写操作只有 cron pause/resume/run，且要求同源、确认头和 `confirm`；
- `GET /local/metrics` 使用同一 bearer 认证，只读、5 秒超时；标签只含固定
  枚举/渠道名/build 信息，不含 session key、principal、chat id 或正文；
- `POST /local/sessions/{key}/commands` 与其余 `/local/*` 同样要求 bearer，
  并经已验证的 local principal 与 command service；它不绕过审批或 hard
  blacklist；
- `GET /local/gateway/events/stream` 继承同一 bearer 认证，只回放既有
  `gateway_events` 观测投影，不含 principal、队列 id 或 payload；并发上限 16，
  超出返回 429，不扩大网络暴露面。
- `POST /local/sessions/{key}/delete` 同样要求 bearer；`dry_run` 零写入，
  真实删除要求请求体 `confirm`，并在同一事务前检查 idle、无订阅者、无排队、
  无 pending 审批与无未完成子 Agent；删除期间同 key 请求返回 409
  `SESSION_DELETING`，不提供强制删除或绕过检查的入口。

## 8. 执行环境

### 8.1 local

- 进程组、超时、环境变量白名单、有界输出；
- 取消/超时杀死整个进程组；
- 仍是宿主权限，不是沙箱。

### 8.2 docker

- 只读根文件系统；
- `cap-drop=ALL`；
- `no-new-privileges`；
- `pids-limit=256`；
- 默认无网络；
- 受限 tmpfs；
- workspace 是唯一可写持久目录；
- 宿主 UID/GID。

容器后端跳过宿主审批但保留硬黑名单。镜像必须可信。

### 8.3 ssh

- 严格 host key；
- 不读取私钥内容；
- 远端 workspace 限制；
- 保留宿主审批；
- 不转发环境变量；
- 远端是独立安全域，本地记忆/prompt 不会同步过去。

## 9. 数据库、日志与审计

- `state.db` 明文保存消息、会话、usage、approval 摘要和 prompt 快照；
- 日志 0600、目录 0700；
- 审计 JSONL 每日文件，0600；
- 审计参数只存脱敏截断摘要；
- 审计写入 best-effort，磁盘满时可能丢失；
- 审计 JSONL 按天分文件，并按 `logging.audit_retention_days`（默认 30）清理
  历史文件；窗口内不按大小轮转，需要时仍可配合外部轮转；当天文件永不自动
  删除，`retention.prune`/`budget.*`/`session.deleted` 审计只含计数或元数据；
- `shelton session delete` 在单个事务内级联删除消息/FTS、usage、审批与工具
  审计、绑定、gateway 终态队列与子 Agent 记录；删除不可恢复，审计行不含
  正文或 prompt，`cron_runs.session_id` 置 NULL 保留运行历史；离线模式要求
  独占 profile 锁，`--online` 只经本地 API（Unix socket 或 Bearer TCP）执行
  同一事务，并要求会话 idle、无在线订阅者与在途子 Agent/gateway 工作；
- 自动会话标题只写本地 `conversations.metadata`，不进入记忆或系统 prompt；
  配置 `auxiliary.title` 时首条 user/assistant 各最多 2 KiB 会发送给该辅助
  provider，输出经注入/凭据扫描并截断为单行 ≤40 rune，默认不发起额外网络
  请求；
- 不要向消息中写入密钥；数据库不是加密存储。需要保留历史时，删除前先运行
  `shelton backup`。

## 10. 备份与恢复

`shelton backup`：

- 使用 SQLite `VACUUM INTO` 生成一致性快照；
- 归档包含 `state.db`、`config.yaml`、`SOUL.md`、`memories/`、`skills/`、
  `skill-bundles/`；
- 排除 `.env`、checkpoints、artifacts、logs、gateway、run、curator、SQLite
  sidecar。

归档仍包含对话、记忆和配置等敏感数据。离机保存前应使用 `age`/`gpg` 加密，并
限制权限。

`shelton restore`：

- 只允许白名单成员；
- 校验 manifest/schema 与 SQLite 完整性；
- 在写入 profile 前完成校验；
- 把现有数据移到 `<home>/backups/pre-restore-<UTC>/`；
- 要求 `--yes`；
- 持有 profile 锁。

## 11. 权限清单

| 路径 | 建议权限 |
|---|---|
| `<home>/` | 0700 |
| `<home>/.env` | 0600 |
| `<home>/config.yaml` | 0600 |
| `<home>/state.db` | 0600（由程序创建） |
| `<home>/logs/` | 0700 |
| `<home>/logs/*` | 0600 |
| `<home>/run/` | 0700 |
| `<home>/run/shelton.sock` | 0600 |
| `<home>/memories/*.md` | 0600 |
| `<home>/skills/**/SKILL.md` | 0600 |
| `<home>/backups/*.tar.gz` | 0600 |

`install.sh` 创建目录 0700、文件 0600；`doctor` 会检查 `.env` 权限和磁盘。

## 12. 安全默认值

- `approvals.mode: manual`；
- `approvals.cron_mode: deny`；
- `gateway.default_deny: true`；
- `gateway.telegram.enabled: false`、`gateway.webhook.enabled: false`；
- `terminal.backend: local`；
- Docker：只读根、无网络、cap-drop；
- `checkpoint.enabled: false`；
- `memory.auto_curate: false`；
- `mcp.servers: {}`。

不要为了测试方便放宽这些默认值；测试必须使用临时 home 和 fake 服务。

## 13. 报告安全问题

如果发现路径逃逸、审批绕过、密钥泄漏或 gateway 未授权访问，请先停止服务并保留
日志/数据库副本，不要在公开 issue 中粘贴密钥或完整利用代码。仓库当前没有
LICENSE 文件；安全联系渠道以仓库维护者配置为准。

审批策略、审计查询与 age 加密备份见 [security-governance.md](./security-governance.md)。

## 持久 always 授权

默认 `approvals.persist_always: false`，`always` 决策只在当前进程内有效。
显式开启后，仅 shell 命令的 always 授权会以 SHA-256 哈希和过期时间保存到
`<home>/run/approval-always-grants.json`（0600）；tool 授权仍不持久化。
授权默认 24 小时过期，可用 `shelton approvals revoke <command>` 撤销。损坏、
过期或权限异常的 grant 文件按 fail-closed 忽略，不会自动恢复 pending 审批。
`profile erase` 默认 dry-run；真实擦除要求先备份、`--yes` 与
`--confirm erase`，保留 `config.yaml`、`.env`、`backups` 和 `run`。
