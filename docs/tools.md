# 工具、审批与执行环境

> 工具是 Agent 与外界交互的唯一通道。Shelton 对工具调用做 schema 校验、路径约束、
> 审批、审计和大结果截断。工具输出一律视为不可信数据，不会作为 system prompt
> 指令拼接。

## 1. 内置工具

| 工具 | toolset | 作用 |
|---|---|---|
| `terminal` | `core` | 执行 shell 命令，支持前台/后台、超时、cwd |
| `process` | `core` | 查看、等待、读取日志、终止后台进程 |
| `read_file` | `core` | 按行读取文本文件，支持 offset/limit |
| `write_file` | `core` | 原子写入完整文件 |
| `patch` | `core` | 精确文本替换，默认要求唯一匹配 |
| `search_files` | `core` | Go 正则搜索文本文件，支持 glob |
| `memory` | `memory` | 增删改 `MEMORY.md`/`USER.md` |
| `skills_list` | `skills` | 列出可用技能 |
| `skill_view` | `skills` | 读取技能正文或支持文件 |
| `skill_manage` | `skills` | 创建/修改/删除技能与支持文件 |
| `session_search` | `memory` | 跨会话全文检索 |
| `cronjob` | `agent` | 管理定时任务（父 Agent） |
| `delegate_task` | `agent` | 委派子 Agent |
| `web_extract` | `web` | 抓取公开网页并返回可读文本（默认关闭） |
| `web_search` | `web` | 通过 SearXNG/Brave 搜索网页（默认关闭） |
| `mcp__<server>__<tool>` | `mcp:<server>` | 外部 MCP server 工具 |

### 1.1 `terminal`

参数：

| 参数 | 说明 |
|---|---|
| `command` | 必填，shell 命令 |
| `timeout` | 前台命令超时秒数，默认 120，最大 600 |
| `background` | true 时返回 `process_id` |
| `cwd` | 工作目录；相对路径按 workspace 解析 |

输出是结构化 JSON，包含 stdout/stderr、退出码、耗时、是否超时/截断。超过
`terminal.max_output_chars` 的输出会落 artifact 并返回头尾预览。

### 1.2 `process`

参数：`action`（`list`/`poll`/`wait`/`log`/`kill`）、`process_id`、`timeout`
（默认 30 秒，最大 300）。后台进程只保存在内存，重启后不能恢复；没有 PTY 与
`process write`。

### 1.3 文件工具

| 工具 | 参数 |
|---|---|
| `read_file` | `path`、`offset`（1-based）、`limit`（默认 2000，最大 5000） |
| `write_file` | `path`、`content` |
| `patch` | `path`、`old_string`、`new_string`、`replace_all` |
| `search_files` | `pattern`（Go regexp）、`path`、`glob`、`max_results`（默认 200，最大 1000） |

共同约束：

- 路径相对 workspace，`PathGuard` 解析符号链接并拒绝逃逸；
- 拒绝内置受保护位置（profile/base home、`~/.shelton`、`~/.ssh`、`/etc`）以及
  `security.protected_paths` 追加的路径；
- 拒绝二进制文件和超过 2 MiB 的文件；
- 写入是原子写，保留已有权限位，新文件默认 0644（受 umask 影响）；
- `search_files` 跳过常见构建目录和受保护路径，不使用 ripgrep。

### 1.4 `memory`

参数：`target`（`memory`/`user`）、`action`（`add`/`replace`/`remove`）、
`content`、`old_text`。`replace`/`remove` 用唯一子串定位条目。详见
[memory.md](./memory.md)。

### 1.5 `skills_list` / `skill_view` / `skill_manage`

- `skills_list`：无参数，返回索引；
- `skill_view`：`name`、可选 `path`（支持文件，如 `references/guide.md`）；
- `skill_manage`：`action`（`create`/`patch`/`edit`/`delete`/`write_file`/
  `remove_file`）、`name`、`category`、`content`、`old_string`、`new_string`、`path`。

外部只读技能不能修改；支持文件只能放在 `references`、`templates`、`scripts`、
`examples`、`assets` 下。详见 [skills.md](./skills.md)。

### 1.6 `session_search`

参数：`query`（必填，≤512 字符）、`limit`（默认 10，最大 50）、`context`
（默认 2，最大 10）、`before`/`after`、`source`、`session_id`、`scroll`。
`query` 支持引号短语与尾部 `*` 前缀；FTS 运算符按字面量处理。详见
[m2-session-search.md](./m2-session-search.md)。

### 1.7 `cronjob`

参数：`action`（`create`/`list`/`show`/`pause`/`resume`/`run`/`delete`/`runs`）、
`name`、`job`、`schedule_kind`、`schedule_expr`、`timezone`、`prompt`、`skills`、
`delivery`。工具不能创建脚本模式（需 CLI）；父 Agent 预设保留该工具，cron 和
subagent 预设排除。详见 [automation.md](./automation.md)。

### 1.8 `delegate_task`

参数二选一：

- 单任务：`goal`、可选 `context`；
- 批量：`tasks`（1–10 个 `{goal, context}`）。

立即返回 handle，结果在父会话下一轮开始时投递。详见
[automation.md](./automation.md)。

## 2. 工具预设

`internal/tool` 的预设从完整注册表中排除工具；预设名优先于同名 toolset。

| 预设 | 使用者 | 排除 |
|---|---|---|
| `cli` | standalone chat、serve/attach、Telegram/Webhook 父 Agent | 无 |
| `telegram` | 预留名称；当前 gateway 使用运行时冻结的 `cli` 工具集 | 无（与 cli 相同） |
| `cron` | cron 任务 | `cronjob`、`memory`、`delegate_task` |
| `subagent` | 子 Agent | `clarify`、`code_execution`、`cronjob`、`delegate_task`、`memory`、`send_message`、`skill_manage` |
| `readonly` | 只读场景 | `terminal`、`process`、`write_file`、`patch`、`skill_manage`、`memory` |

子 Agent 还会从父 turn 冻结的工具名中继承 MCP 工具，但仍受 subagent 排除列表
约束；父 Agent 预设中的工具变化不会影响已冻结的子 Agent。

## 3. 审批

### 3.1 交互式来源

有审批前端：交互式 TTY `chat`、`attach`、Telegram。
终端工具会：

1. 先做硬黑名单检查；命中直接 `COMMAND_BLOCKED`，不可审批；
2. 安全命令直接执行；
3. 危险命令发 `approval.requested`，等待 `/approve` 或 `/deny`；
4. 超时或取消默认拒绝。

`attach` 通过 SSE 接收审批事件并调用本地 API 响应；Telegram 用
`/approve [id] [once|session|always|confirm]` 与 `/deny [id]`。

### 3.2 无审批前端

管道/`-q` chat、cron、子 Agent 没有交互前端：

- 安全命令可执行；
- 危险命令返回 `APPROVAL_REQUIRED` 或 `APPROVAL_DENIED`，不执行；
- 硬黑名单始终 `COMMAND_BLOCKED`；
- `approvals.cron_mode: allow_safe` 允许 `command_allowlist` 命中的命令；MCP 只
  放行 `readOnlyHint=true` 的工具。

### 3.3 决策

| 决策 | 含义 |
|---|---|
| `once` | 只允许本次 |
| `session` | 本 session 内同类命令自动允许 |
| `always` | 需要二次确认；shell 授权保存在 AlwaysGrant 存储（受 TTL/`persist_always` 控制），tool 授权仅进程内有效，不改写 config |
| `deny` | 拒绝 |
| `timeout` | 超时拒绝 |

`approvals.mode: off` 跳过审批提示，但硬黑名单仍然执行。`smart` 当前等同
`manual`。审批记录写入 `approvals` 表和 JSONL 审计，命令只保存脱敏摘要。

### 3.4 硬黑名单

硬黑名单覆盖明显的灾难性操作，例如根目录递归删除、fork bomb、格式化文件系统、
写块设备、破坏性 SQL、服务控制、`kill -9 -1`、特权提升、解释器执行、
`curl | sh`、进程替换、就地编辑等。分类是静态匹配，可被编码/别名/脚本绕过，
因此它是纵深防御，不是安全边界。

## 4. 执行环境

### 4.1 `local`

- 使用宿主 shell；
- 子进程独立进程组，超时/取消杀死整个进程组；
- 环境变量白名单 + `terminal.env_passthrough`；
- 有界输出；
- 文件工具直接读写宿主文件系统。

### 4.2 `docker`

- 每个 runtime/cron run/subagent 启动一个长生命周期容器；
- `--read-only`、`--cap-drop=ALL`、`--security-opt=no-new-privileges`、
  `--pids-limit=256`、`--init`；
- 默认 `--network=none`；
- `/tmp` 为受限 tmpfs；
- workspace 以宿主绝对路径 bind mount；
- terminal/process 经 `docker exec`；
- 文件工具仍在 bind mount 的宿主侧读写，因此 `PathGuard` 与原子写保持一致；
- 容器后端跳过宿主审批，但保留硬黑名单；
- 启动失败或退出时 `docker rm -f`。

Docker 宿主只支持 Linux/macOS；Windows 宿主路径不能直接作为 Linux 容器挂载目标。
详见 [m3-docker-backend.md](./m3-docker-backend.md)。

### 4.3 `ssh`

- 使用系统 OpenSSH 的单个 multiplex master；
- 固定 `BatchMode=yes`、`StrictHostKeyChecking=yes`、`ConnectTimeout=15`、
  `ServerAliveInterval=30`、`IdentitiesOnly=yes`；
- 支持 `known_hosts` 与私钥路径，但不读取私钥内容；
- 远端 workspace 必须是绝对已存在目录，拒绝 `/`、系统目录、`$HOME/.ssh`、
  `$HOME/.shelton`、`/etc`；
- 文件工具通过远端 POSIX 辅助脚本执行；
- 保留宿主审批与硬黑名单（不是一次性沙箱）；
- 忽略并警告 `terminal.env_passthrough`；
- 不支持 checkpoint。

详见 [m3-ssh-backend.md](./m3-ssh-backend.md)。

## 5. 输出、artifact 与截断

- 工具结果超过上限（默认 50k rune）时写入 `<home>/artifacts/`；
- 文件权限 0600，目录 0700；
- 返回头尾预览，中间以截断标记代替；
- 模型看到的是预览，不是完整内容；
- artifact 在 `serve`/`chat` 启动后与每 6 小时按 `context.artifact_ttl_days`
  （默认 30 天，0 关闭）清理过期普通文件；符号链接与目录不删除；
- 审计只记录脱敏截断摘要，不记录完整参数/结果。

## 6. MCP 工具

配置见 [configuration.md](./configuration.md) 的 `mcp` 节。行为：

- `transport: stdio`（默认）懒启动 JSON-RPC 2.0 子进程；
- `transport: http` 使用 Streamable HTTP（单端点、JSON 或 SSE 响应、
  `Mcp-Session-Id`、无重定向、非 loopback 必须 HTTPS）；
- 工具名 `mcp__<server>__<tool>`；
- 结果包装为 `untrusted: true` JSON envelope；
- 文本 100k / 结构化 32k rune 上限；
- image/audio/resource blob 只返回 MIME 与长度；
- 所有调用经过唯一 `PolicyEngine`；需要审批时由 `ApprovalService` 展示与等待；
- headless 默认拒绝；MCP 服务端 `readOnly` 注解视为不可信事实，默认不能自动放行；
- stdio server 崩溃/启动失败以 250ms→30s 指数退避按需重启；HTTP 的
  `tools/call` 不自动重试会话失效。

MCP server 是任意可执行程序，环境隔离不是沙箱。详见 [m2-mcp.md](./m2-mcp.md)。

### 6.1 Web 工具

Web 工具默认关闭；`web.enabled=true` 且 `security.ssrf_protection=true` 时
才注册：

| 工具 | 行为 |
|---|---|
| `web_extract` | 抓取公开 http(s) URL，返回正文、标题、charset 与截断标记；不执行 JS、不带 Cookie、不下载文件 |
| `web_search` | 调用 SearXNG 或 Brave，返回 title/url/snippet；未配置 provider 时不注册 |

所有模型可控 URL 都经过 NetGuard（私网/metadata/DNS rebinding/重定向/
大小/超时）。Web 内容标记 `untrusted`；审计只记录 host+path、状态与字符数，
不记录 query/正文。详见 [web.md](./web.md)。

## 7. 与工具相关的配置

| 配置 | 影响 |
|---|---|
| `agent.workspace` | 默认文件工具根目录、项目上下文发现；ACP 未指定时的 workspace |
| `agent.workspace_roots` | ACP session 额外可绑定的绝对目录白名单（默认仅 `agent.workspace`） |
| `terminal.timeout_seconds` | 默认命令超时 |
| `terminal.max_output_chars` | 输出上限 |
| `terminal.backend` | local/docker/ssh |
| `approvals.*` | 审批模式、超时、headless 策略 |
| `checkpoint.*` | 写前快照与回滚 |
| `context.micro_compact_chars` | 工具结果微压缩阈值 |
| `mcp.servers` | 外部工具（stdio 或 Streamable HTTP） |
| `web.*` | Web 工具开关、抓取限制、搜索 provider 与域名策略 |
| `security.ssrf_protection` | Web 工具启用时必须为 true |
| `security.protected_paths` | 文件工具拒绝路径 |

## 8. 排查

| 现象 | 处理 |
|---|---|
| `APPROVAL_REQUIRED` | 当前没有审批前端；改用交互式 `chat`/`attach`，或调整 `approvals.cron_mode`/allowlist |
| `COMMAND_BLOCKED` | 命令命中硬黑名单；换安全命令，不能通过配置绕过 |
| `FILE_NOT_FOUND` / `FILE_TOO_LARGE` | 路径错误或超过 2 MiB；使用 `read_file` 分段或拆分文件 |
| `SECURITY` | 路径逃逸/受保护路径；使用 workspace 内路径 |
| Docker 启动失败 | 检查 daemon、镜像、workspace 路径和宿主 UID |
| SSH `UNAVAILABLE` | 检查 host/key/known_hosts 与远端 workspace |
| 工具输出被截断 | 查看返回中的 artifact 路径；当前没有自动清理 |

更多错误见 [troubleshooting.md](./troubleshooting.md)。
