# 配置参考

> 配置只由 `internal/config` 读取。业务包不直接打开 `config.yaml`，密钥只从
> `.env` 或进程环境读取。样例见根目录 [`config.example.yaml`](../config.example.yaml)。

## 1. 文件、目录与优先级

### 1.1 Home 与 profile

| 平台 | 默认 home |
|---|---|
| Linux/macOS | `~/.shelton` |
| Windows | `%LOCALAPPDATA%\shelton` |

覆盖顺序（高到低）：

1. `--home DIR`（个别命令也支持 `--config FILE`）；
2. `SHELTON_HOME`；
3. 平台默认目录。

profile 通过 `--profile NAME` 或 `SHELTON_PROFILE` 选择：

- `default`：直接使用 `<home>/`；
- 其他名字：使用 `<home>/profiles/<name>/`。

命名 profile 会先加载 base `<home>/.env`，再加载
`<home>/profiles/<name>/.env`；后者覆盖前者。`config.yaml` 只从当前 profile
目录读取，不会继承 base profile 的 `config.yaml`。

### 1.2 配置值的来源顺序

```text
CLI flags > 进程环境 > profile .env > base .env > config.yaml > 内置默认值
```

说明：

- `.env` 只用于环境变量和 `${VAR}` 插值，不会覆盖 `config.yaml` 里的普通字段；
- `${VAR}` 在 YAML 解析前替换。未定义的变量保持字面量 `${VAR}`，不会变成空串；
- 路径值请使用 YAML 单引号，例如 `'${SHELTON_HOME}/logs/shelton.log'`。Windows
  home 形如 `C:\Users\...`，双引号标量会把 `\U` 当作非法转义；
- 进程环境始终最高；profile `.env` 覆盖 base `.env`；
- 密钥建议只放在 `.env`，用 `api_key_env` 引用；直接写 `api_key`/`keys` 也可以，
  但 `config check` 会警告。

### 1.3 严格解析

- `config_version: 1`；
- 未知字段直接解析失败（`KnownFields(true)`）；
- 不支持多 YAML 文档；
- 配置校验失败时 `shelton config check` 退出码为 1，参数错误为 2；警告不影响退出码。

### 1.4 最小 config

```yaml
config_version: 1
model:
  default: openrouter/anthropic/claude-sonnet-4.6
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
logging:
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
```

未写的字段使用内置默认值。`chat`/`serve` 会按需创建 home 下的目录、数据库和
日志，但不会自动创建 `config.yaml` 或 `.env`。

## 2. `server`

```yaml
server:
  socket: '${SHELTON_HOME}/run/shelton.sock'
  auto_start: false
  session_cache_size: 128
  session_idle_timeout_seconds: 2700
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `socket` | `<home>/run/shelton.sock` | `serve` 的 Unix socket；目录 0700、socket 0600 |
| `auto_start` | `false` | 预留；尚未实现自动启动 |
| `session_cache_size` | `128` | 常驻 session actor 的 LRU 软上限；`0` 取默认，显式值 1–10000 |
| `session_idle_timeout_seconds` | `2700` | 空闲 actor 关闭前的秒数；`0` 取默认（45 分钟），显式值 60–86400 |

超过 `session_cache_size` 时只淘汰空闲、无排队消息、无事件订阅者、无待审批、
且无未完成子 Agent 批次的会话；没有可淘汰对象时保留超额并在 `/healthz` 的
`runtime` 检查中报告 `over_cap=true`，不会阻塞新会话。被淘汰的会话在下次访问时
从 SQLite 恢复同一 conversation/session 与历史。`/healthz` 只暴露计数
（`sessions N/L`、`evictions`、`over_cap`），不暴露 session key。

`serve --listen tcp://127.0.0.1:PORT` 会覆盖监听方式；只接受回环地址，随机生成
32 字节 bearer token，写入 `<profile>/run/api.token`（0600）。token 不打印。

## 3. `model`

```yaml
model:
  default: openrouter/anthropic/claude-sonnet-4.6
  fallbacks:
    - openrouter/deepseek/deepseek-chat
  max_output_tokens: 8192
  temperature: 0.7
  pricing:
    openrouter/anthropic/claude-sonnet-4.6:
      input_per_million: 3
      output_per_million: 15
      cache_read_per_million: 0.30
      cache_write_per_million: 3.75
  metadata:
    local/qwen3-32b:
      context_window: 131072
      max_output_tokens: 16384
      supports_tools: true
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `default` | 空 | `<provider>/<model>`；必须能在 `providers` 中解析 |
| `fallbacks` | 空 | 按顺序尝试的模型；可跨 provider |
| `max_output_tokens` | 8192 | 单次模型调用输出上限 |
| `temperature` | 0.7 | 传给 provider；范围由 provider 决定 |
| `pricing` | 空 | 每百万 token 的 USD 价格，用于 usage 成本估算 |
| `metadata` | 空 | 按 model spec/裸模型/alias 覆盖上下文窗口、输出与能力；优先于内置目录 |

`pricing` 的键必须与 `default`/`fallbacks` 使用同一模型 spec。成本按
micro-dollar 取舍；未配置价格的模型仍记录 token，但成本为 0。缓存 token 的
计费方式是：输入总量减去 cache read/write，再分别按各自费率计费。

fallback、熔断和 credential pool 的行为见 [providers.md](./providers.md)。
模型目录、覆盖优先级、超时/重试与上下文诊断见 [models.md](./models.md)。

## 4. `providers`

```yaml
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
    cache_ttl: 5m
    timeout_seconds: 180
    stream_idle_timeout_seconds: 60
    retry:
      max_attempts: 2
      initial_backoff_ms: 500
      max_backoff_ms: 5000
```

| 字段 | 说明 |
|---|---|
| `type` | `openai_chat`、`openai_responses`、`anthropic_messages` |
| `base_url` | HTTP(S) 端点；各类型支持裸域名、`/v1` 或完整端点 |
| `api_key_env` | 环境变量名，标量或列表 |
| `api_key` | 字面量密钥（不推荐，会触发警告） |
| `keys` | 字面量密钥列表（不推荐） |
| `cache_ttl` | 仅 `anthropic_messages`：`5m` 或 `1h` |
| `timeout_seconds` | 一次完整请求上限；0 = 120s，范围 1–900 |
| `stream_idle_timeout_seconds` | SSE 无事件空闲上限；0 = 120s，范围 1–600 |
| `retry` | `max_attempts`（默认 1，0/1 不重试，最大 5）、`initial_backoff_ms`、`max_backoff_ms`；仅可见输出前重试 |

`base_url` 不允许 userinfo、query、fragment；协议必须是 HTTP(S)。缺少
`api_key_env` 指向的变量时启动报错并只显示变量名；完全不配置 key 时按无认证
端点处理（适合本地 vLLM/LM Studio）。

## 5. `auxiliary`

```yaml
auxiliary:
  compression:
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
    # 可选独立 fallback，不受 model.fallbacks 影响
    fallbacks:
      - local/qwen3-8b
  title:
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
  curator:
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
```

保留的辅助任务名：`compression`、`title`、`curator`。未知任务名会导致配置错误。

- `compression`：上下文压缩摘要（已接入 Runner）；
- `title`：自动会话标题（v1.4）；未配置时用首条用户消息的确定性标题；
- `curator`：Curator 的可选模型审查（`shelton curator review --session` 和
  serve 的空闲审查）。

自动会话标题在每个 conversation 首次成功交互 turn 后异步生成一次（15 秒
超时、不重试，按 conversation 单飞），失败只记日志并回退到确定性标题；
`budget_exceeded` 的 turn 不生成。标题写回
`conversations.metadata["title"]`，已有标题永不覆盖，cron/subagent 会话不生成。
模型输出经清洗后限制为单行 40 rune，调用产生的 usage 记入同一会话并按实际
服务的辅助模型计费；未定价且启用了成本上限时记录 `budget.cost_unknown`。
`shelton session list/show` 与 Dashboard 优先展示该标题，旧
`conversations.title` 列作为回退。零迁移。

每个辅助任务可设置 `provider`/`model`/`fallbacks`，也支持 `base_url` 与
`api_key_env` 覆盖单个任务。辅助路由只影响该任务，不改变主会话模型。

## 6. `agent`

```yaml
agent:
  max_iterations: 200
  max_tokens_per_turn: 120000
  max_cost_per_session_usd: 5
  interrupt_behavior: interrupt
  queue_retention_days: 30
  workspace: "."
  workspace_roots: []
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `max_iterations` | 200 | 单个 turn 内最多模型调用次数；耗尽返回 `budget_exceeded` |
| `max_tokens_per_turn` | 120000 | 单个 turn 内所有模型调用（含压缩摘要）的输入+输出 token 硬上限；`0` 关闭该上限；到达上限后不再发起模型调用或执行工具，落盘确定性预算摘要并以 `budget_exceeded` 结束 |
| `max_cost_per_session_usd` | 5 | 按 conversation 累计的估算成本硬上限，必须 ≥ 0；`0` 关闭。turn 开始时从 `usage_events` 读取基线，压缩不重置；压缩、cron run、每个子 Agent 任务各自是新 conversation。未知定价时成本无法累计但 token 上限仍生效 |
| `interrupt_behavior` | `interrupt` | 运行中收到新消息：`interrupt` 取消当前 turn，`queue` 排队 |
| `queue_retention_days` | 30 | 启动时清理超过窗口的终态 durable queue 行；0 取默认；queued/dispatched 不受影响 |
| `workspace` | `.` | 默认 workspace；文件工具与项目上下文发现的根；相对路径按进程 cwd 解析 |
| `workspace_roots` | 空 | ACP 编辑器 session 额外可绑定的绝对目录列表；空表示仅 `workspace` |

`workspace` 是文件工具的允许根目录。`PathGuard` 仍会解析符号链接并拒绝受保护
路径。不同后端（local/docker/ssh）的 workspace 语义见 [tools.md](./tools.md)。

`workspace_roots` 是 ACP per-session workspace 的白名单：每个 ACP session 在
`session/new` 时把编辑器的 `cwd` 绑定为工作目录，该目录解析符号链接后必须
等于或位于 `workspace`/`workspace_roots` 的某个根内，且必须是已存在目录；
子目录允许。创建后 workspace 随 conversation 保存，`session/load` 与重启后
恢复；同一 session 不能中途切换。cron、subagent 与 standalone chat 始终使用
`workspace`。详见 [acp.md](./acp.md)。

预算检查发生在模型调用边界（不是流式过程中间）。已完成的最终回答即使越过上限
也会正常返回；越过上限时模型若还返回了工具调用，该批工具不会执行，历史中写入
`CANCELED` 结果和预算摘要。达到 80% 时每次 turn 每个维度只告警一次
（`budget.warning`），越限写 `budget.exceeded`，未知定价写一次
`budget.cost_unknown`；这些事件进入审计日志但不含 prompt/回复/工具参数正文。
成本上限需要模型定价（`model.pricing`）；`shelton doctor` 会在成本上限启用但
存在未定价模型时给出警告。

## 7. `attachments`

```yaml
attachments:
  enabled: true
  max_per_message: 4
  max_image_bytes: 10485760
  max_file_bytes: 1048576
  max_total_bytes: 2147483648
  allowed_image_types: [image/png, image/jpeg, image/gif]
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 拒绝新附件时设为 false；历史消息仍可读 |
| `max_per_message` | 4 | 单条 user message 最多附件数 |
| `max_image_bytes` | 10 MiB | 单张图片字节上限 |
| `max_file_bytes` | 1 MiB | 单个 UTF-8 文本文件上限 |
| `max_total_bytes` | 2 GiB | 附件库容量上限；超出拒绝导入，不自动删除 |
| `allowed_image_types` | png/jpeg/gif | 允许的图片 MIME |
| `retention_days` | 0 | 启动时清理超过该天数的**未引用** blob；0 关闭 |
| `strip_image_metadata` | true | JPEG/PNG 入库前重编码，剥离 EXIF/GPS/文本块 |

附件只存 `<home>/attachments/`，内容寻址、去重、目录 0700/文件 0600；备份
包含该目录。详细入口、安全限制与回滚见 [attachments.md](./attachments.md)。

## 8. `context`

```yaml
context:
  preflight_threshold: 0.50
  gateway_threshold: 0.85
  protect_last_n: 20
  micro_compact_chars: 50000
  artifact_ttl_days: 30
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `preflight_threshold` | 0.50 | 每次模型调用前，估算输入达到上下文窗口的该比例就压缩 |
| `gateway_threshold` | 0.85 | gateway 成功 turn 后后台压缩阈值；`0` 关闭 |
| `protect_last_n` | 20 | 压缩时保留的最近消息数 |
| `micro_compact_chars` | 50000 | 单个工具结果触发 artifact/微压缩的字符阈值 |
| `artifact_ttl_days` | 30 | artifacts 清理窗口；`0` 关闭清理 |

`serve` 与 standalone `chat` 在启动后立即、之后每 6 小时清理
`<home>/artifacts` 下 mtime 超过 `artifact_ttl_days` 的普通文件；符号链接、
目录与非普通文件不会删除。清理失败只记警告和审计，不阻塞 turn；不会触碰
消息、usage、会话、记忆或 gateway 队列。`0` 表示不自动清理。

压缩会创建新的 session segment，不删除历史；原消息仍可用 `session_search`
检索。`auxiliary.compression` 可把摘要调用路由到独立模型。

## 9. `memory`

```yaml
memory:
  memory_limit_chars: 2200
  user_limit_chars: 1375
  auto_curate: false
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `memory_limit_chars` | 2200 | `MEMORY.md` 的 rune 上限 |
| `user_limit_chars` | 1375 | `USER.md` 的 rune 上限 |
| `auto_curate` | false | 自动应用 ≤500 rune 的 `memory_add` 建议 |

上限按 rune 而不是字节计算。`auto_curate` 只处理低风险记忆新增；其他建议仍需
人工 `shelton curator apply`。详见 [memory.md](./memory.md) 与
[m3-curator.md](./m3-curator.md)。

## 10. `skills`

```yaml
skills:
  external_dirs: []
  index_token_budget: 3000
  allow_agent_create: true
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `external_dirs` | 空 | 只读技能目录；必须是绝对路径，不展开 `~`/`${VAR}` |
| `index_token_budget` | 3000 | L0 技能索引的 token 预算 |
| `allow_agent_create` | true | 是否允许 `skill_manage create` |

本地 `skills/` 优先于外部目录；同名技能先到先得。索引在会话开始时冻结，
`/skills reload` 或新会话才更新。详见 [skills.md](./skills.md)。

## 11. `terminal`

```yaml
terminal:
  backend: local
  timeout_seconds: 180
  max_output_chars: 50000
  env_passthrough: []
  docker:
    image: debian:bookworm-slim
    read_only_root: true
    network: none
  ssh:
    host: ""
    port: 22
    user: ""
    key: ""
    known_hosts: ""
    workspace: ""
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `backend` | `local` | `local`、`docker`、`ssh` |
| `timeout_seconds` | 180 | `terminal` 默认超时；模型可请求更短/更长，最多 600 秒 |
| `max_output_chars` | 50000 | 输出上限；超出部分落 artifact |
| `env_passthrough` | 空 | 传给子进程的额外宿主环境变量；SSH 后端忽略并警告 |

Docker：

| 字段 | 默认 | 说明 |
|---|---|---|
| `docker.image` | `debian:bookworm-slim` | 必须包含 `/bin/sh` |
| `docker.read_only_root` | true | 根文件系统只读，`/tmp` 是受限 tmpfs |
| `docker.network` | `none` | 默认无网络；改成其他值会恢复容器 egress |

SSH：

| 字段 | 说明 |
|---|---|
| `ssh.host` / `ssh.port` / `ssh.user` | 远端连接目标 |
| `ssh.key` | 本地私钥路径；Shelton 只把路径交给 ssh，不读取内容 |
| `ssh.known_hosts` | 本地 known_hosts；空使用 OpenSSH 默认 |
| `ssh.workspace` | 远端已存在的绝对目录，不能是 `/` 或系统目录 |

Docker/SSH 的完整行为与限制见 [m3-docker-backend.md](./m3-docker-backend.md)、
[m3-ssh-backend.md](./m3-ssh-backend.md) 和 [tools.md](./tools.md)。

## 12. `checkpoint`

```yaml
checkpoint:
  enabled: false
  max_file_bytes: 8388608
  max_repo_bytes: 536870912
  max_checkpoints: 200
  exclude: []
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 开启后自动快照 `write_file`/`patch`/前台 `terminal` |
| `max_file_bytes` | 8 MiB | 超过此大小的文件跳过，且不能回滚 |
| `max_repo_bytes` | 512 MiB | shadow git 仓库软配额 |
| `max_checkpoints` | 200 | 每个 workspace 保留的快照数（1–500） |
| `exclude` | 空 | workspace 相对 glob；内置排除始终生效 |

Checkpoint 使用独立的 bare shadow git，不触碰项目自己的 `.git`。SSH 后端不能
启用。详见 [m3-checkpoint.md](./m3-checkpoint.md)。

## 13. `approvals`

```yaml
approvals:
  mode: manual
  timeout_seconds: 300
  cron_mode: deny
  command_allowlist: []
  persist_always: false
  always_grant_ttl_hours: 24
  policy:
    - name: allow-git-status
      tool: terminal
      command_prefix: "git status"
      action: allow
    - name: deny-shelton-cwd
      tool: terminal
      cwd_prefix: "/home/me/.shelton"
      action: deny
    - name: require-mcp-write
      tool: "mcp__*"
      action: require
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `mode` | `manual` | `manual` 危险命令询问；`smart` 当前等同 manual；`off` 跳过询问但硬黑名单仍生效 |
| `timeout_seconds` | 300 | 审批等待上限；超时拒绝 |
| `cron_mode` | `deny` | 无头 cron/subagent：`deny` 拒绝所有需审批命令；`allow_safe` 额外放行 allowlist |
| `command_allowlist` | 空 | 允许在 headless `allow_safe` 下执行的命令模式 |
| `policy` | 空 | 确定性规则：`tool`（精确/glob）、`command_prefix`/`command_glob`、`cwd_prefix`、`action`（allow/deny/require） |
| `persist_always` | `false` | 显式开启后，shell `always` 授权跨重启保存；tool `always` 仍只在进程内 |
| `always_grant_ttl_hours` | 24 | 持久 always 授权 TTL（0 取 24，最大 720） |

硬黑名单永远不能绕过；`off` 只是不弹审批，不是关闭安全检查。审批是纵深防御，
不是强沙箱。详见 [security.md](./security.md)。

## 14. `gateway`

```yaml
gateway:
  enabled: false
  default_deny: true
  allowed_users: []
  allow_all_users: false
  pairing:
    enabled: true
  # v1.1 control plane; default true since v1.1.0. Set false to fall back to
  # the v1.0 delivery paths without dropping persisted inbox/outbox rows.
  control_plane:
    enabled: true
    # v1.3 operation limits. Every value is the default; 0 also selects the
    # default and out-of-range values are rejected by `shelton config check`.
    limits:
      principal_per_minute: 60
      channel_per_minute: 120
      limiter_max_keys: 10000
      inbox_capacity: 10000
      outbox_capacity: 10000
      backlog_warn: 8000
      oldest_pending_warn_seconds: 300
      inbox_terminal_retention_days: 7
      inbox_unknown_retention_days: 30
      outbox_sent_retention_days: 7
      outbox_terminal_retention_days: 30
      event_retention_days: 7
      event_max_rows: 100000
  telegram:
    enabled: false
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users: []
    allow_all_users: false
    group_require_mention: true
  webhook:
    enabled: false
    listen: 127.0.0.1:8787
    shared_secret_env: WEBHOOK_SECRET
    routes: []
```

`gateway.enabled` 是总开关；代码默认为 `true`，但两个 adapter 默认都关闭，因此
不会监听任何东西。样例文件显式写成 `false` 以示默认不启用。

`gateway.control_plane.enabled` 是 v1.1 Gateway 控制面开关，**v1.1.0 起默认
`true`**。启用后 Telegram/Webhook 入站先写持久 inbox，最终回复先写持久
outbox；Local API 在 `/local/health` 广告 `control_plane` feature 并提供
`POST /local/sessions/{key}/commands`，`attach` 与交互式 `chat` 的普通消息和
斜杠命令都经统一 Command Service（`/exit` 仍在客户端处理）。cron 结果经
`cron` internal origin 写入持久 outbox（稳定 job/run 幂等键），启动时恢复最近
24 小时内已结束但未入队的 run；子 Agent 完成通知经 `subagent` internal origin
先进入持久 inbox，再原子追加到父会话（稳定 `subagent:<batch_id>:notice` 幂等
键，父会话无 gateway binding 时回退为直接写入）。

如遇问题，设为 `false` 并重启即可回到 v1.0 路径：attach/chat 恢复客户端命令
解析，cron 直接调用 gateway 投递，子 Agent 通知直接写父会话；0005 表和已持久化
的 inbox/outbox 行保留，不回滚 schema。CLI/attach/Local API 的回复是同步请求
响应，不写入异步 outbox；该边界已于 2026-12-03 确认（design.md §26.18.9），
队列语义见 [gateways.md §1.1](./gateways.md#11-v11-控制面默认开启)。

启用控制面后，`serve` 会在 Channel/worker 启动前执行一次有界启动恢复（崩溃行
重分类、过期租约回收、`unknown` 和解、保留期裁剪），运行期每分钟回收租约、
每 6 小时裁剪一次；恢复失败会阻止启动。普通消息的 `unknown` outbox 行只自动
重放一次（`replay_<id>` 幂等键，at-least-once），非消息行保持人工处理。详见
[gateways.md §6.1](./gateways.md#61-控制面恢复与幂等)。

控制面开启后，`/healthz` 增加 `gateway_inbox`/`gateway_outbox` 积压与 worker
检查，以及 Channel 健康与入站限流计数。超限返回结构化
`GATEWAY_RATE_LIMITED`/`GATEWAY_QUEUE_FULL`。`GET /local/metrics` 提供
Prometheus 文本格式的只读指标（Bearer 认证，见
[m2-observability.md §6](./m2-observability.md#6-localmetrics)）；部分
数据源失败时跳过该分组并累加 `shelton_metrics_collect_errors_total`，不影响
HTTP 200。

`gateway.control_plane.limits` 调整入站限流、持久队列容量、`/healthz` 积压
阈值与恢复期保留策略。所有值为 `0` 时使用下表默认值，与 v1.2 行为一致；
越界值被 `shelton config check` 拒绝。控制面关闭时这些值不影响旧路径。

| 字段 | 默认 | 范围 | 作用 |
|---|---|---|---|
| `principal_per_minute` | 60 | 1–10,000 | 每 principal 入站消息/分钟（突发为 1/4） |
| `channel_per_minute` | 120 | 1–10,000 | 每 channel 入站消息/分钟（突发为 1/4） |
| `limiter_max_keys` | 10,000 | 1–1,000,000 | 限流器跟踪的 bucket 上限 |
| `inbox_capacity` | 10,000 | 1–200,000 | 非终态 inbox 行上限 |
| `outbox_capacity` | 10,000 | 1–200,000 | 非终态 outbox 行上限 |
| `backlog_warn` | 8,000 | 1–200,000 | `/healthz` 深度降级阈值（两个队列共享） |
| `oldest_pending_warn_seconds` | 300 | 1–86,400 | `/healthz` 最老待处理降级阈值 |
| `inbox_terminal_retention_days` | 7 | 1–3,650 | inbox 终态行保留期 |
| `inbox_unknown_retention_days` | 30 | 1–3,650 | inbox `unknown` 行保留期 |
| `outbox_sent_retention_days` | 7 | 1–3,650 | outbox `sent` 行保留期 |
| `outbox_terminal_retention_days` | 30 | 1–3,650 | outbox 失败/`unknown` 行保留期 |
| `event_retention_days` | 7 | 1–3,650 | `gateway_events` 时间保留期 |
| `event_max_rows` | 100,000 | 1–1,000,000 | `gateway_events` 行数上限 |

回滚到 v1.2 二进制前必须删除整个 `limits` 块：v1.2 的严格 YAML 解码会拒绝
未知的 `limits` 键，导致启动失败。限流与健康阈值的接入范围和限制见
[gateways.md §6.2](./gateways.md#62-可观测性限流与附件边界)。

Telegram：

| 字段 | 说明 |
|---|---|
| `telegram.token_env` | 保存 bot token 的环境变量名 |
| `telegram.allowed_users` | 平台级 allowlist |
| `telegram.allow_all_users` | 放开所有 Telegram 用户（仅可信部署） |
| `telegram.group_require_mention` | 群组只响应 @mention 和斜杠命令 |

Webhook：

| 字段 | 说明 |
|---|---|
| `webhook.listen` | 设计上应绑定回环地址（代码不强制）；TLS 由反向代理终止 |
| `webhook.shared_secret_env` | 至少 16 字节的 HMAC 共享密钥变量名 |
| `webhook.routes[].path` | 精确匹配的路径 |
| `webhook.routes[].chat_id` | 映射到 `gw:webhook:<chat_type>:<chat_id>[:<thread_id>]` |
| `webhook.routes[].chat_type` | `private`（默认）、`group`、`channel` |
| `webhook.routes[].callback_url` | 可选的助手回复回调 |

授权顺序、配对和投递细节见 [gateways.md](./gateways.md)。

## 15. `cron`

```yaml
cron:
  enabled: true
  max_parallel_jobs: 2
  default_timeout_seconds: 1800
  catch_up_grace_seconds: 3600
  run_retention_days: 90
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否启动 cron 引擎 |
| `max_parallel_jobs` | 2 | 全局并行任务上限 |
| `default_timeout_seconds` | 1800 | 单次 run 超时 |
| `catch_up_grace_seconds` | 3600 | 错过的循环任务在该窗口内补跑一次 |
| `run_retention_days` | 90 | 终态 run 清理窗口；`0` 取默认值（90），范围 0–3650 |

清理只删除超过窗口的终态 run，并始终保留每个 job 及其最近一次终态结果；
`running` run、job 本身和消息/usage 不受影响。清理在启动后与每天各执行一次，
使用 1000 行有界批次和短事务，失败仅记警告与审计。

调度表达式、脚本模式、投递和恢复语义见 [automation.md](./automation.md) 与
[m2-cron.md](./m2-cron.md)。

## 16. `delegation`

```yaml
delegation:
  enabled: true
  max_concurrent_children: 3
  max_iterations: 50
  max_spawn_depth: 1
  model: ""
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否注册 `delegate_task` 与启动 worker pool |
| `max_concurrent_children` | 3 | 进程级子 Agent 并发上限 |
| `max_iterations` | 50 | 每个子 Agent 的 turn 预算 |
| `max_spawn_depth` | 1 | 预留给 P2；当前只支持深度 1 |
| `model` | 空 | 子 Agent 模型；空继承父会话 |

子 Agent 不共享父对话历史，不写共享记忆，不创建技能；完成通知在父会话下一轮
开始时投递。详见 [automation.md](./automation.md) 与 [m2-subagent.md](./m2-subagent.md)。

## 17. `mcp`

```yaml
mcp:
  servers:
    filesystem:
      enabled: false
      transport: stdio          # stdio（默认）或 http
      command: npx
      args: ["-y", "@modelcontextprotocol/server-filesystem", "${HOME}/notes"]
      env:
        MCP_LOG_LEVEL: info
      timeout_seconds: 60
      tools:
        include: []
        exclude: []
    remote:
      enabled: false
      transport: http
      url: https://mcp.example.com/mcp
      headers:
        Authorization: 'Bearer ${MCP_TOKEN}'
      timeout_seconds: 60
      tools:
        include: []
        exclude: []
```

| 字段 | 说明 |
|---|---|
| `servers.<name>.transport` | `stdio`（默认）或 `http`（Streamable HTTP） |
| `servers.<name>.command` | stdio 可执行文件；必须是可信来源 |
| `args` | stdio 参数列表 |
| `env` | stdio 额外环境变量；只传基线环境 + 此 map |
| `servers.<name>.url` | HTTP 端点；非 loopback 必须 HTTPS |
| `servers.<name>.headers` | HTTP 请求头；值可引用 `.env`，不会写日志 |
| `timeout_seconds` | 单请求超时，0 使用 60s，最大 3600 |
| `tools.include` / `tools.exclude` | 工具名精确过滤；exclude 优先 |

工具注册为 `mcp__<server>__<tool>`，toolset 为 `mcp:<server>`。所有调用都需要
审批；headless 默认拒绝。MCP server 不是沙箱。HTTP 端点不会跟随重定向；
`Mcp-Session-Id` 由客户端管理，不能配置。详见 [m2-mcp.md](./m2-mcp.md)。

## 18. `web`

```yaml
web:
  enabled: false
  timeout_seconds: 20
  max_bytes: 2097152
  max_chars: 20000
  allowed_domains: []
  denied_domains: []
  search:
    provider: ""             # "" | searxng | brave
    base_url: ""
    api_key_env: ""
    timeout_seconds: 10
    max_results: 5
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 显式启用 `web_extract`/`web_search`；关闭时不注册工具、不读密钥、不发起网络请求 |
| `timeout_seconds` | 20 | 单次抓取总超时（含重定向与 body），1–120 |
| `max_bytes` | 2 MiB | 响应 body 上限，64 KiB–8 MiB |
| `max_chars` | 20000 | `web_extract` 默认截断，1000–100000 |
| `allowed_domains` | `[]` | 空表示任意公网 host；条目匹配 host 及其子域 |
| `denied_domains` | `[]` | 优先于 allow |
| `search.provider` | `""` | `searxng` 或 `brave`；空表示不注册 `web_search` |
| `search.base_url` | `""` | SearXNG 实例根地址；Brave 为空时使用官方端点 |
| `search.api_key_env` | `""` | Brave 必填；密钥只从 `.env`/进程环境读取 |
| `search.timeout_seconds` | 10 | 单次搜索超时，1–60 |
| `search.max_results` | 5 | 默认结果数，1–10 |

`web.enabled=true` 要求 `security.ssrf_protection=true`。SearXNG 允许 loopback
`http`，其他 host 与 Brave 必须 `https`。完整说明见 [web.md](./web.md)。

## 19. `security`

```yaml
security:
  scan_context_files: true
  scan_skills: true
  scan_memory: true
  redact_secrets: true
  ssrf_protection: true
  protected_paths:
    - '${SHELTON_HOME}/.env'
    - '${SHELTON_HOME}/config.yaml'
    - '${SHELTON_HOME}/memories'
    - "~/.ssh"
    - "/etc"
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `scan_context_files` | true | 扫描项目上下文文件 |
| `scan_skills` | true | 扫描技能正文/支持文件 |
| `scan_memory` | true | 扫描记忆 |
| `redact_secrets` | true | 日志/审计脱敏 |
| `ssrf_protection` | true | Web 工具要求为 true；`web.enabled=true` 时设为 false 会被配置校验拒绝 |
| `protected_paths` | 上述列表 | 追加到内置基线（profile/base home、`~/.shelton`、`~/.ssh`、`/etc`）的受保护路径；内置保护不能被移除以关闭文件工具检查 |

扫描目前始终开启；这些开关保留为配置/告警项，关闭不会禁用安全检查。详见
[security.md](./security.md)。

## 20. `logging`

```yaml
logging:
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
  audit_file: '${SHELTON_HOME}/logs/audit.jsonl'
  audit_retention_days: 30
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `level` | info | `debug`、`info`、`warn`、`error` |
| `format` | text | `text` 或 `json` |
| `file` | `<home>/logs/shelton.log` | 文件日志；目录 0700、文件 0600 |
| `audit_file` | `<home>/logs/audit.jsonl` | 审计基名；实际写入 `audit-YYYY-MM-DD.jsonl` |
| `audit_retention_days` | 30 | 每日审计文件清理窗口；`0` 取默认值（30），范围 0–3650 |

日志 message 和字段都经过脱敏 handler；但脱敏只是纵深防御，不能替代“不记录
密钥”的约定。审计写入是 best-effort，失败只记警告。审计清理在启动后与每天
各执行一次，只删除匹配 `<prefix>-YYYY-MM-DD.jsonl` 且早于窗口的历史文件；
当天的文件与目录中的其他文件永远不会被删除。

## 20. 环境变量

| 变量 | 作用 |
|---|---|
| `SHELTON_HOME` | 覆盖 home |
| `SHELTON_PROFILE` | 覆盖 profile 名 |
| `SHELTON_BASE_HOME` | 加载时由程序设置，指向 base home |
| provider 的 `api_key_env` | 模型密钥 |
| `TELEGRAM_BOT_TOKEN` | Telegram bot token（默认变量名） |
| `WEBHOOK_SECRET` | Webhook HMAC 共享密钥（默认变量名） |

应用不会把密钥写进日志、数据库、记忆或 prompt。`.env` 权限过宽会在
`config check` 中警告。

## 21. 常见配置错误

| 现象 | 原因 |
|---|---|
| `field ... not found` | `config.yaml` 有未知字段或拼写错误 |
| `providers.<name> not found` | `model.default` 的前缀与 `providers` 键不匹配 |
| `environment variable ... is not set` | `api_key_env` 指向的变量在 `.env`/进程环境中不存在 |
| `terminal.ssh.workspace must be ...` | SSH 后端要求存在的绝对远端目录 |
| `checkpoint.enabled is not supported with the ssh terminal backend` | SSH 后端不能启用 checkpoint |
| `gateway.webhook.listen must not be empty` | webhook 启用但监听地址为空 |
| `web.enabled=true requires security.ssrf_protection=true` | Web 工具不能关闭 SSRF 基线 |
| `web.search.base_url is required when provider is searxng` | 选择 SearXNG 但未配置实例地址 |
| `web.search.api_key_env is required when provider is brave` | 选择 Brave 但未配置密钥环境变量 |
| `mcp.servers.<name>.url must use https unless the host is loopback` | HTTP MCP 端点不是 HTTPS 且非 loopback |
| `mcp.servers.<name>.headers.<header> is managed by the client` | 配置了 `Mcp-Session-Id` 等保留 header |
| v1.4 启动报 `field web not found` | 回滚前未删除 v1.5 新增的 `web`/MCP transport 键 |

更多运行期错误见 [troubleshooting.md](./troubleshooting.md)。

## 热更新分类（v1.19）

- **Hot reloadable**：`logging.level`、保留期/TTL、健康阈值等纯运维参数。
- **Restart required**：`server.*`、`providers.*`、`model.*`、`agent.*`、
  `gateway.telegram/webhook.*`、`mcp.servers.*`、`terminal.*`、`approvals.*`。
- **Forbidden online**：`.env` 密钥、profile、监听地址、安全策略放宽。
