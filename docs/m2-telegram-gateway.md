# M2-03 Telegram Gateway 使用与验收

M2-03 在常驻运行时（M2-01/M2-02）之上接入 Telegram Bot：长轮询、消息规范化、授权/配对、命令路由、运行中守卫，以及分片/Markdown 降级/媒体/重试投递。Telegram token 只从 profile 的 `.env` 或进程环境读取，不写入配置、日志或数据库。

## 1. 配置

在 `config.yaml` 中启用 gateway 与 Telegram adapter：

```yaml
gateway:
  enabled: true
  default_deny: true
  # 全局 allowlist；可写数字 user id、@username，或 telegram:<id> 形式。
  allowed_users: []
  allow_all_users: false
  pairing:
    enabled: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users: []
    allow_all_users: false
    # 群组默认只响应 @bot 与斜杠命令。
    group_require_mention: true
```

在 profile home 的 `.env`（`$SHELTON_HOME/.env`，命名 profile 为 `<home>/profiles/<name>/.env`）中放置 token：

```dotenv
TELEGRAM_BOT_TOKEN=<bot-token>
```

不要把 token 写进 `config.yaml`、测试、日志或提交记录。`startGateway` 的错误只报告环境变量名；Telegram API/传输错误会先脱敏再记录。

启动常驻运行时：

```bash
./bin/shelton serve
```

同一 profile 仍只允许一个 runtime。Telegram 适配器在 `serve` 启动阶段调用 `getMe`；token 无效或网络不可用时启动失败，不会留下半启动的 gateway。

## 2. 授权与配对

授权顺序与 `design.md` §13.4 一致，未命中任何规则时默认拒绝：

1. `gateway.telegram.allow_all_users`（平台级全放行）。
2. DM 配对已批准列表。
3. `gateway.telegram.allowed_users`（平台 allowlist）。
4. `gateway.allowed_users`（全局 allowlist；支持 `telegram:<id>` 限定平台）。
5. `gateway.allow_all_users`（全局全放行）。
6. 私聊未知用户进入配对流程；群组消息静默拒绝。

`gateway.default_deny: false` 会在最后一步放开未知用户，仅用于完全可信的部署；默认 `true` 不应关闭。群组不会被配对：群内用户必须命中显式 allowlist。

allowlist 优先使用数字 Telegram user id；`@username` 匹配仅作便利，username 可被用户改名或回收，不要把关键授权只建立在 username 上。

未知用户私聊机器人时会收到一次性 8 位配对码（32 字符无歧义字母表，排除 `0/O/1/I`）。管理员在本机执行：

```bash
./bin/shelton pairing list
./bin/shelton pairing approve telegram <code>
./bin/shelton pairing revoke telegram <user-id>
```

- 配对码 1 小时过期；每用户 10 分钟最多请求一次；每平台最多 3 个 pending；5 次错误批准锁定 1 小时。
- `pairing list` 只显示用户 id/名称和过期时间，不显示码。
- 配对状态保存在 `<profile>/gateway/pairings.json`，目录 `0700`、文件 `0600`；批准/撤销与 `serve` 之间通过跨进程文件锁协调。
- 配对码只发送给请求者，不写日志、不进审计参数。

## 3. 支持的消息

- 私聊、群组/超级群组、forum topic；topic 会进入 session key：`gw:telegram:<chat_type>:<chat_id>[:<thread_id>]`，topic 之间不会串话。
- 文本、图片、文档、音频、视频。入站附件会写入 workspace 下的 `.shelton/gateway-inbox/`（目录 `0700`、文件 `0600`），并在 user 消息前加入明确标记为不可信的附件说明和本地路径；附件不会作为模型原生图片/音频输入，agent 只能用文件工具处理（`read_file` 拒绝二进制文件）。
- 群组默认要求 @bot 或斜杠命令；`group_require_mention: false` 会响应群内全部消息，只应在受控群使用。
- 发给其他 bot 的 `/command@otherbot` 会被忽略；本 bot 的 `@username` 后缀会被剥离。
- 入站文本上限 8192 rune，附件上限 4 个；超限消息会收到拒绝提示且不会进入模型。

## 4. 命令与运行中行为

Telegram gateway 支持：

| 命令 | 行为 |
|---|---|
| `/new`（`/reset`） | 结束当前会话段并新建；取消运行中的 turn |
| `/stop` | 中断当前 turn |
| `/status` | 显示 session、状态、模型、排队数、消息数与待审批 |
| `/queue` | 切换 queue 模式 |
| `/queue <msg>` | 不切换模式，直接把这条消息排队 |
| `/approve [id] [once\|session\|always\|confirm]` | 审批待执行命令 |
| `/deny [id]` | 拒绝待执行命令 |
| `/help` | 命令帮助 |
| `/compact` | 压缩当前上下文（仅 idle） |
| `/skills [reload]` | 技能索引；`reload` 重建 prompt 快照（仅 idle，私聊） |
| `/memory` | 记忆用量与条目（私聊） |
| `/model [name]` | 查看/切换模型（切换仅 idle，私聊） |
| `/<skill> [args]` | 将已安装技能正文作为 user 消息发送 |

运行中收到普通消息默认中断当前 turn（旧 turn 已完成的工具结果保留）；queue 模式下列队等待。`/stop`、`/status`、`/approve`、`/deny` 旁路处理；`/model`、`/compact`、`/skills reload` 等改变 prompt 的操作在运行中会被拒绝并提示先 `/stop`。`/approve`/`/deny` 直接调用运行时 ApprovalService，不触发中断；`always` 仍需 `/approve <id> confirm` 二次确认。

`/skills`、`/skills reload`、`/memory` 与 `/model` 是 private-only：Telegram 私聊允许，群组/频道返回稳定拒绝。`/resume` 不进入 gateway，仍用 standalone `shelton chat --resume` 或 `shelton attach --resume`。控制面关闭时回到旧命令集并明确提示。

## 5. 投递

- 文本按 Telegram 上限分片，优先段落/换行/空格，避免切断围栏代码块；实际分片上限为 2000 rune，保证 UTF-16 编码后不超过 4096 单元。
- Markdown 发送失败时自动降级纯文本，再失败才记录错误；最多 3 次指数退避，HTTP 429 遵循 `Retry-After`。
- assistant 文本中以独立行出现的 workspace/artifacts 绝对路径会转为附件（最多 4 个）；`[[as_document]]` 强制文档发送，`[[audio_as_voice]]` 标记被剥离（P2 语音尚未实现）。凭据型文件名（`.env`、`*.pem`、`*.key`、`credentials`、`id_rsa` 等）不会被发送。
- 回复保留 Telegram `reply_parameters` 与 `message_thread_id`；分片只有第一段带回复锚点。
- 同一平台 message id 在 TTL 内去重；turn 完成后按 session 读取最终 assistant 消息，工具调用消息和取消的 turn 不投递。

## 6. 安全边界

- Telegram token 只读取 `gateway.telegram.token_env` 指向的环境变量；`telegram.New` 校验字符集，API 错误、传输错误和下载 URL 错误都替换 token 为 `<redacted>`。
- 配对文件 `0600`，配对码不写日志；`pairing list` 不显示码。
- 群组未授权消息静默丢弃；私聊未授权只返回授权/配对提示。
- 出站媒体只允许 workspace 与 artifacts 目录内经符号链接解析后的普通文件；附件注解为不可信数据，不作为 system prompt 指令。
- 审批硬黑名单与默认拒绝不变；无审批前端时危险命令继续 fail-closed。
- 测试只使用 `httptest` 与 `t.TempDir()`，不访问真实 Telegram、真实模型或真实 `~/.shelton`。

## 7. 验证

```bash
go test ./internal/gateway/... ./internal/app ./cmd/shelton
go test -race ./internal/gateway/...
make check
```

测试覆盖：

- 长轮询/offset/timeout、`getMe` 失败与 token 脱敏、Stop 幂等、私聊/群组/topic/mention/命令后缀规范化、caption 与附件。
- 授权顺序、默认拒绝、群聊静默、配对码回复、限流/锁定/pending 上限、配对文件权限与跨实例可见性、错误码不包含配对码。
- 命令路由、`/stop`/`/status`/`/queue`/`/new`、审批单/多 pending 与二次确认、运行中 idle-only 拒绝、未知命令与技能展开。
- 分片/代码围栏、Markdown 降级、Retry-After/指数退避、附件单独投递、入站下载失败清理、敏感文件名阻断。
- Telegram multipart 文本/图片/文档、图片降级文档、下载大小限制、`sendChatAction`、token 不出现在错误或日志。
- `shelton pairing list/approve/revoke` 的退出码、flags 位置、码不回显与临时 home 隔离。

## 8. 已知限制

- 尚未实现 Webhook、Slack/Discord/飞书；M2-04 是通用 Webhook adapter。
- Telegram 不支持消息编辑；adapter `Edit` 为 false。
- `[[audio_as_voice]]` 当前仅剥离标记；语音发送留 P2。
- 未接入 gateway 轮次间的后台压缩；只能显式发送 `/compact`（仅 idle）。
- Telegram 只支持一个 bot token/profile；多 bot、多 profile 需分别运行不同 profile 的 `serve`。
- 配对管理只在 CLI；`attach` 不提供 `/pairing`。
