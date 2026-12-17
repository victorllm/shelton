# ACP v1 编辑器桥

`shelton acp` 通过 stdin/stdout 提供 Agent Client Protocol（ACP）v1 桥，让
支持 ACP 的编辑器把 Shelton 当作本地 coding agent。它是**瘦客户端**：
所有会话、模型调用、工具执行、审批与持久化都在已经运行的 `shelton serve`
中完成。ACP 进程不打开 SQLite、不获取 profile 锁、也不会自动启动第二个
runtime。

> 状态：当前协议文档（自 v1.2.2 引入 ACP v1；`session/load` 与 per-session
> workspace 同版本加入；当前版本 v1.33.0）。协议版本 1（稳定）；ACP v2 preview
> 不支持。

## 1. 快速开始

1. 在 profile 中配置 provider、默认 `agent.workspace`，以及需要开放给编辑器
   的额外目录 `agent.workspace_roots`，启动常驻运行时：

   ```bash
   shelton serve
   ```

2. 在编辑器的 ACP/external agent 配置中把命令设为：

   ```bash
   shelton acp
   ```

   编辑器通过 stdin/stdout 说 JSON-RPC；诊断只写 stderr。

3. 在编辑器中打开项目目录，创建会话并发送 prompt。一个 `serve` 可以同时
   服务多个 ACP session，每个 session 绑定自己的 `cwd`；该目录必须等于
   `agent.workspace` 或位于 `agent.workspace_roots` 白名单内（见
   §4）。会话以 `acp_<32 位十六进制>` 命名，对应的 Shelton session key 为
   `acp:local:<32 位十六进制>`。

`initialize` 只读取进程内版本信息，可离线完成；`session/new`、
`session/load` 与 `session/prompt` 需要可达的 `serve`，否则返回 `-32002`。
使用 `shelton acp --ensure-serve` 可在启动 ACP 前检查 serve，并得到可操作的
systemd 提示；`shelton paseo doctor` 检查 Paseo provider 配置和运行态。

## 2. 连接参数

```text
shelton acp [flags]

--home DIR                  Shelton home（默认 $SHELTON_HOME 或 ~/.shelton）
--profile NAME             命名 profile（默认 default）
--config FILE              显式 config.yaml
--socket PATH              Unix socket 路径覆盖
--server URL               回环 TCP Local API，例如 http://127.0.0.1:7788
--token TOKEN              TCP bearer token
--token-file PATH          TCP bearer token 文件（默认 <profile>/run/api.token）
--ensure-serve             启动前检查 /local/health
--print-commands           输出可用斜杠命令并退出
--json                     --print-commands 的 JSON 输出
```

`--socket` 与 `--server` 互斥。默认值来自 profile 配置，与 `attach` 一致。
Windows 原生运行时使用回环 TCP：`--server` 加 `--token-file`（或
`--token`）。ACP 只连接本机 Local API，不提供远端模式。

## 3. 协议能力

`initialize` 返回：

```json
{
  "protocolVersion": 1,
  "agentInfo": {"name": "Shelton", "version": "<build>"},
  "agentCapabilities": {
    "loadSession": true,
    "promptCapabilities": {"image": false, "audio": false, "embeddedContext": false},
    "mcpCapabilities": {"http": false, "sse": false}
  },
  "authMethods": [],
  "_meta": {
    "shelton": {
      "sessionLifecycle": ["load", "resume", "fork", "archive", "unarchive"],
      "sessionModel": true,
      "sessionIdSchemes": ["acp", "sl", "sid"]
    }
  }
}
```

- 只接受 `protocolVersion: 1`；其他版本返回 `-32602`。
- 支持标准 `session/load`（见 §4.1）。
- Shelton 扩展方法：`shelton/session/resume`、`shelton/session/fork`、
  `shelton/session/archive`、`shelton/session/unarchive`、
  `shelton/session/model`（见 §4.2）。
- 不支持 `session/set_mode`、`session/set_model` 等其他可选方法，返回 `-32601`。
- 不使用 ACP client 的 `fs/read_text_file`、`fs/write_text_file` 或
  `terminal/*`；文件与终端工具仍由 Shelton 自己的工具层执行。
- 不发送 JSON-RPC batch；单帧上限 1 MiB。

## 4. `session/new`

参数：

```json
{"cwd": "/absolute/workspace", "mcpServers": []}
```

- `cwd` 必须是非空绝对路径，做绝对化与符号链接解析后必须是已存在目录。
  runtime 再校验它等于或位于 `agent.workspace`/`agent.workspace_roots` 的
  允许根内（子目录允许）；越界或不可解析返回 `-32602`。
- 每个 ACP session 的 workspace 在创建时固定，随后写入 conversation 并在
  `session/load` 与 `serve` 重启后恢复；同一 session 不支持中途改 `cwd`。
  多个 ACP session 可以指向不同项目目录。
- `mcpServers` 必须为空或省略；非空返回 `-32602`。Shelton 的 MCP 配置仍在
  `config.yaml` 中管理，且是进程级共享，不随 session workspace 变化。
- `terminal.backend=ssh` 或旧服务不暴露 workspace 时返回 `-32001`。
  `local` 与 `docker` 后端可用；Docker 后端的 workspace 是宿主路径。
- 连接的是不支持 per-session workspace 的旧 `serve` 时，只有 `cwd` 等于
  `/local/health.workspace` 才会降级成功；其他目录返回 `-32001`。
- 成功返回：

  ```json
  {
    "sessionId": "acp_0123456789abcdef0123456789abcdef",
    "_meta": {
      "shelton.sessionKey": "acp:local:0123456789abcdef0123456789abcdef",
      "shelton.workspace": "/absolute/workspace"
    }
  }
  ```

历史写入现有 `conversations`/`sessions`/`messages`/`session_bindings`，没有
新表。

### 4.1 `session/load` 与历史重放

ACP 进程重启后，客户端用同一 `sessionId` 调用 `session/load` 即可恢复：

```json
{"sessionId": "acp_0123...", "cwd": "/absolute/workspace", "mcpServers": []}
```

- `sessionId` 必须匹配 `acp_<32 位小写十六进制>`；据此映射到
  `acp:local:<hex>`，其他 key 或大小写变体返回 `-32602`。
- `cwd` 必须是绝对、可解析的目录，`mcpServers` 必须为空；并且 `cwd` 必须
  等于该 session 保存的 workspace（符号链接解析后比较）。用默认目录或其他
  项目目录加载一个属于某项目的 session 返回 `-32602`，不会把历史静默运行
  在别处。
- 未知 `sessionId` 返回 `-32602`，且**不会**创建空会话；连接的 `serve`
  不支持只读存在性探测（旧版本返回 404）时返回 `-32001`，需先升级并重启
  `serve`。
- 成功时，Shelton 在响应前按时间顺序发送至多最近 100 条展示消息：
  `user` → `user_message_chunk`，`assistant` → `agent_message_chunk`；
  每条文本最多 4 KiB（仅展示截断，不改存储）。工具调用、审批与更早/已压缩
  历史不重放。响应为 `{}`。
- 同一 ACP 进程内重复 `session/load` 同一 id（包括刚由 `session/new`
  创建的 session）不会二次重放。
- 恢复后可直接 `session/prompt` 继续同一会话；实时输出仍来自 SSE，历史
  重放不是断线消息补偿。
- 也可用 `shelton attach --session acp:local:<id>` 继续同一会话。

## 5. `session/prompt`

- `prompt` 必须是非空 content block 数组，且每块 `type` 为 `text`。块间用
  `\n` 拼接；image/audio/resource link/embedded resource 一律 `-32602`。
  总文本不超过 64 KiB。
- 发送前检查 runtime session：只有 `idle` 且无排队输入才接受；
  `running`/`compressing`/`queued>0` 返回 `-32000`，先 `session/cancel` 或等待。
  `turn.finished` 可能先于 actor 回到 idle 到达编辑器；紧接着 end_turn 发送
  下一条 prompt 收到 `-32000` 属正常，客户端应轮询
  `GET /local/sessions/{key}` 直到 `state=idle` 再发送。
- 每个 ACP session 同时只允许一个 in-flight prompt；并发请求返回 `-32000`。
  多个 ACP session 可以并行。
- 控制面开启时（v1.1+ 默认），输入先走统一命令面：
  - `handled`/`rejected`：服务端文本作为一条 `agent_message_chunk` 发出，
    `stopReason=end_turn`。拒绝是正常回复，不是 JSON-RPC error。
  - `message`/`skill`：命令端点已经把输入提交给 runtime，ACP 不再调用
    `/messages`，直接转发该 turn 的流式事件。
  - 控制面关闭的旧 runtime：仅接受普通文本；斜杠输入返回 `-32001`。
- 命令面共享的 `/help`、`/new`、`/stop`、`/status`、`/session`、`/budget`、
  `/queue`、`/compact`、`/model`、`/skills`、`/memory`、`/approve`、`/deny`
  自动可用；`/skills reload` 与 `/model` 切换要求 runtime session idle。
  `/resume` 与 `/exit` 不进入 ACP 命令面，分别由编辑器 `session/load` 和
  关闭 agent 处理。
- `session/new` 结果包含加法字段 `availableCommands`（名称、usage、summary、
  running_policy）；客户端不支持时可用 `acp --print-commands --json`。
- `/session`、`/budget`、`/doctor`、`/logs`、`/find`、`/sessions`、`/resume`
  均走共享命令面；`/resume` 返回目标映射并提示编辑器 `session/load` 或
  `attach --resume`，不直接重绑当前 ACP session。
- 斜杠命令带图片附件时返回 `-32601`，不会上传图片或进入模型。
- 提交前先订阅 `GET /local/events?session=<key>`，因此 `turn.started` 不会
  丢失。只转发当前 turn 与当前 ACP session 已知 runtime session id 的事件；
  Local API SSE 已把 `session_id` 归一为稳定公开 ID，上下文压缩不会改变它。

### 5.1 流式映射

| runtime 事件 | ACP `session/update` |
|---|---|
| `model.delta` | `agent_message_chunk` |
| `model.reasoning` | `agent_thought_chunk`（无 reasoning 不发） |
| `tool.started` | `tool_call`（`toolCallId`、`title=<tool>`、`status=in_progress`；不发 rawInput） |
| `tool.progress` | `tool_call_update`（`in_progress`，脱敏截断文本 ≤8 KiB） |
| `tool.finished` | `tool_call_update`（`completed`/`failed`，同上） |
| `approval.requested` | `session/request_permission` |
| `context.compressed` | 固定文案的 `agent_thought_chunk`，不带摘要正文 |
| `turn.finished` | 结束 prompt（见下表） |
| `session.error` | prompt 以 `-32603` 结束，已发送的 update 不撤回 |

`turn.finished` 状态：

| status | 结果 |
|---|---|
| `completed` | `stopReason: "end_turn"` |
| `canceled` | `stopReason: "cancelled"` |
| `budget_exceeded` | `stopReason: "max_turn_requests"` |
| `failed` | JSON-RPC `-32603`，错误摘要脱敏 |
| 其他 | `-32603`，不伪造成功 |

## 6. 审批

收到属于本会话的 `approval.requested` 时，Shelton 发出
`session/request_permission`，提供三个选项：

| ACP option | Local API decision |
|---|---|
| `allow_once` | `once` |
| `allow_always` | `session`（仅本会话，不是跨会话 `always`） |
| `reject_once` | `deny` |

- 不暴露两步 `always`/`confirm`。
- 客户端取消、返回错误、关闭连接或等待超时：一律 `deny`。
- 若 ApprovalService 已先行超时或由其他前端解决（`approval.resolved`、Local API
  404/409），ACP 只清除本地等待，不重复决定。
- 服务端仍按 `(sessionKey, principalID, approvalID)` 校验；ACP 不能批准其他
  session 的审批。硬黑名单与 `approvals.mode` 语义不变。

## 7. 取消

`session/cancel`（notification）对活跃 prompt 调用 `POST .../stop`，prompt
响应 `stopReason="cancelled"`；无活跃 prompt 时是 no-op。stdin EOF 或
SIGINT/SIGTERM 会取消本进程的活跃 prompt、deny 未决审批并关闭 Local API
客户端。已持久化的 user/tool 消息不会删除，与 CLI `/stop` 一致。

## 8. 错误码

| code | 含义 |
|---|---|
| `-32600` | 非法 JSON-RPC 请求/批处理 |
| `-32601` | 方法不支持 |
| `-32602` | 参数非法（workspace、mcpServers、content、sessionId、超限、未知 session） |
| `-32603` | runtime/turn 内部错误 |
| `-32000` | busy（运行中、排队、已有 prompt） |
| `-32001` | unsupported（控制面关闭、ssh 后端、非文本、旧 serve 不支持 `session/load` 或 per-session workspace） |
| `-32002` | server unavailable（serve 未启动/不可达/鉴权失败） |

错误 `data` 只含稳定 `code` 与 session key；错误消息是脱敏截断摘要，不含
token、prompt 正文或工具参数。

## 9. 安全与隐私

- stdout 只写协议帧；日志/诊断写 stderr，不含 prompt 正文或工具参数。
- ACP 进程不读取数据库、不获取 profile 锁、不创建第二个 runtime。
- `cwd` 的 workspace 白名单由 `serve` 侧强制执行；ACP 只做绝对路径/存在性
  预检，不能指定白名单外的目录。
- 工具参数不会作为 `tool_call` 的 rawInput 转发；工具进度文本经脱敏并截断。
- prompt 正文不写日志或审计；既有审计仍只记录脱敏摘要。
- 审批决定仍由运行中的 ApprovalService 校验 session/principal 边界；策略判定由 PolicyEngine 完成。

## 10. 已知限制

- ACP v1 文本-only；无图片/音频/嵌入上下文。
- `session/load` 重放有界：最近 100 条展示消息、每条 ≤4 KiB；工具调用与
  审批不重放，更早历史用 `shelton attach` 或 `session_search` 查看。
- 不接管 ACP 的 MCP server 配置、client 文件系统或终端能力；MCP server 是
  `serve` 进程级共享，不随 session workspace 变化。
- 每个 session 固定一个 workspace；不支持 session 内 `cd`。切换项目需新建或
  加载不同 ACP session，且目录必须在 `agent.workspace`/`workspace_roots`
  白名单内。
- cron、subagent 与 standalone chat 仍使用默认 `agent.workspace`，不继承
  ACP session 的目录。
- 无多用户/RBAC；ACP 使用本机 Local API 的本地 owner 身份。
- `terminal.backend=ssh` 时 ACP 不可用（health 不暴露本地 workspace）。
- 审批安全网超时为 5 分 30 秒（ApprovalService 通常更早超时）。


## 跨入口 Session

ACP session id 支持三种形式：

```text
acp_<32 hex>          → acp:local:<32 hex>
sl_<base64url(key)>   → 任意合法 Shelton session key
sid_<session-id>      → 稳定 session id / 旧 segment id / conversation id（只读 resolve 到 key）
```

ACP 对外 session id 由 key 派生，因此压缩或 resume 不改变；`session/load`、
`resume`、`fork` 返回的 id 稳定。v1.26 起 `shelton/session/fork` 响应不再包含
`conversationId`，内部 conversation 字段不暴露给编辑器；公共字段白名单见
[architecture-contracts.md](./architecture-contracts.md)。

因此 `session/load` 可以加载 CLI/Dashboard/Telegram 创建的会话，但必须：

- `cwd` 等于会话保存的 workspace；
- 会话存在且未归档；
- replay 仍有界（最近 100 条、每条 ≤4 KiB）。

### 4.2 生命周期扩展

```text
shelton/session/resume
shelton/session/fork
shelton/session/archive
shelton/session/unarchive
```

- `resume`：调用 Local API resume，绑定/切换 key；返回按 key 派生的稳定 ACP session id（旧 `acp_/sl_/sid_` 输入兼容）。
- `fork`：从 source session fork 新 conversation，校验 cwd == source workspace。
- `archive`：必须 `confirm: true`，归档后移除 ACP session 映射；后续 prompt 拒绝。
- `unarchive`：恢复归档 conversation（重新 load/resume 后使用）。

这些扩展不是 ACP 标准；只支持标准 ACP 的客户端只能使用 `session/load`。

### 4.3 模型查询与切换

`shelton/session/model` 支持：

```json
{"action":"get","sessionId":"sid_..."}
{"action":"set","sessionId":"sid_...","model":"provider/model"}
```

- `set` 仅在 session idle 且无排队时成功；
- 校验模型/provider；
- 失败不修改 session；
- 只影响后续 turn；
- 对应 Local API：`GET/POST /local/sessions/{key}/model`。
