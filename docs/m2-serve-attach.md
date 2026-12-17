# M2-01/M2-02：常驻运行时、本地 API、attach 与崩溃恢复

本文说明 `shelton serve`、`shelton attach` 与本地 API 的用法、协议、安全边界和验收方式。对应任务见 [PLAN.md](../PLAN.md) 的 M2-01，架构依据见 [design.md](../design.md) §2.2 与 §13。

## 1. 结构

M2-01 后一个 profile 只有一个**常驻 Runtime**：

```text
shelton serve
  └── app.Runtime（profile 锁、SQLite、provider router、审批 Broker）
        └── 每个 session key：Actor + 事件总线 + session binding
              ├── GET /local/events?session=<key>   SSE 事件流
              └── POST /local/sessions/<key>/messages

shelton attach ──HTTP/JSON + SSE──> local API ──> Runtime
```

- Runtime 是唯一打开 SQLite、创建 Runner/Actor、持有 ApprovalService 与 PolicyEngine 的进程；`serve` 是它的前台宿主。
- `attach` 不读取配置以外的本地状态，不打开 SQLite，不获取 profile 锁；所有读写都经过本地 API。
- `shelton chat` 保持 standalone：在自己的进程内装配 Runtime，语义与之前一致，不依赖 `serve`。
- 同一 profile 的 `serve` 与 `chat` 仍受同一把 profile 锁约束，第二个进程会报锁冲突。

## 2. 命令

### 2.1 `shelton serve`

```bash
shelton serve [flags]
```

| Flag | 说明 |
|---|---|
| `--home PATH` | 覆盖 `SHELTON_HOME` |
| `--profile NAME` | 命名 profile（默认 `default`） |
| `--config PATH` | 覆盖 `config.yaml` |
| `--socket PATH` | Unix socket 路径覆盖；默认 `<profile>/run/shelton.sock` |
| `--listen ADDR` | `unix:/path` 或 `tcp://127.0.0.1:PORT`；与 `--socket` 互斥 |
| `--token-file PATH` | TCP token 文件；默认 `<profile>/run/api.token` |
| `--rotate-token` | 显式轮换 TCP token；默认复用已有的合法 token 文件 |

默认行为：

- 创建 `<profile>/run/`（`0700`），Unix socket 权限 `0600`；启动前只清理**已死**的同路径 socket，拒绝覆盖仍在监听的实例。
- 监听建立后原子写入 `<profile>/run/gateway.endpoint`（`0600`），内容只有一行 `unix:/absolute/path` 或 `tcp://127.0.0.1:PORT`；正常退出删除，崩溃残留由下一次启动覆盖。该文件不包含 token、profile、版本或能力信息。
- TCP 仅接受 `127.0.0.1`、`::1` 和 `localhost`；启动时复用已有的合法 token 文件（普通文件、`0600`、长度 ≥16），否则生成 32 字节随机 token 并以 `0600` 写入；`--rotate-token` 强制轮换。token 不打印到 stdout/stderr/日志。
- `SIGINT`/`SIGTERM` 触发优雅退出：停止 HTTP 服务、关闭 SSE、取消活动 turn、关闭 SQLite、释放 profile 锁。
- 同名 profile 的第二个 `serve` 会因运行时锁失败退出。

### 2.2 `shelton attach`

```bash
shelton attach [flags]
```

| Flag | 说明 |
|---|---|
| `--home PATH` | 覆盖 `SHELTON_HOME` |
| `--profile NAME` | 命名 profile |
| `--config PATH` | 覆盖 `config.yaml` |
| `--session KEY` | session key 或本地用户名；默认 `cli:local:default` |
| `--resume ID` | 按稳定 session id 恢复（兼容旧 segment id、key、conversation id）；经 serve 的只读 resolve 端点解析 key，与 `--session` 互斥 |
| `--socket PATH` | Unix socket 路径覆盖 |
| `--server URL` | TCP 本地 API 基址；与 `--socket` 互斥 |

未显式传 `--server`/`--socket` 时，attach 和 ACP 优先读取 `<profile>/run/gateway.endpoint`；文件不存在才回退默认 Unix socket。因此 `serve --listen tcp://127.0.0.1:8787` 启动后，`shelton attach --resume ...` 无需重复指定 endpoint。TCP discovery 仍从 `<profile>/run/api.token` 读取 bearer token；discovery 文件本身不含凭据。
| `--token STRING` | TCP bearer token（不推荐，会进入 shell 历史） |
| `--token-file PATH` | TCP token 文件；默认 `<profile>/run/api.token` |

行为：

- 启动时先 `GET /local/health`（3 秒超时）；serve 未启动时直接提示 `start "shelton serve" first`。
- 订阅当前 session key 的事件流，渲染 `model.delta` 文本、工具进度、错误与审批请求。
- 输入普通文本即提交；`/new` 通过 API 新建会话并重新订阅。
- 断线后按 200ms → 5s 指数退避重连；会话由服务端 binding 保持，attach 本身不保存历史。
- 读取 token 文件时遇到 401 会自动重新读取 token 文件并重试一次，适配 serve 重启后的 token 轮换。
- 支持命令：`/help`、`/new`、`/stop`、`/status`、`/queue [msg]`、`/approve [id] [once|session|always|confirm]`、`/deny [id]`、`/exit`，以及 `/<skill> [args]`。
- 控制面开启（`gateway.control_plane.enabled=true`，v1.1 起默认）时，attach 还支持：`/compact`（仅 idle，经 Runtime Actor 压缩并跟随新 session 段）、`/skills`（只读技能索引）、`/skills reload`（仅 idle，重建 prompt 快照）、`/memory`（只读 MEMORY/USER 用量与条目）与 `/model [name]`（无参数显示当前模型；切换仅 idle，下一轮生效）。这些命令与 standalone chat 输出一致，复用 `POST /local/sessions/{key}/commands` 与 `CommandResponse.text`，不新增端点或事件。
- `/resume` 只作为 `attach --resume <session-id>` 启动参数；`--session` 与 `--resume` 互斥。resolve 端点只读，serve 不可达或返回 404/409 时 attach 退出 1，不创建新会话，attach 自身仍不打开 SQLite。控制面关闭时 attach 退回 v1.0 客户端命令路径，`/compact`、`/skills`、`/skills reload`、`/memory`、`/model` 会被客户端拒绝并提示需要控制面；未知非技能斜杠会转交运行时展开技能。

### 2.3 Session key

格式为 `cli:local:<user>`（会话由 `serve` 持久化到 `session_bindings`）：

- 默认用户：`cli:local:default`。
- 不同 `--session` 用户互不共享 Actor、事件流与历史。
- attach 退出或运行时重启后，用同一 key 重连即可继续会话；压缩产生内部子段时 Runtime 会跟随 active segment 并重定向内部 binding，但公开 `session_id` 不变。

## 3. 本地 API

Base URL：Unix socket 下为 `http://unix`；TCP 下为 `http://127.0.0.1:PORT`。

| Method | Path | 说明 |
|---|---|---|
| `GET` | `/local/health` | `{"status":"ok","version":"..."}`；Unix 模式无 token，TCP 模式同样需要 bearer |
| `GET` | `/local/events?session=<key|stable-id>` | SSE 事件流；接受 session key 或稳定 session id（内部解析到 key）；事件 `session_id` 始终是稳定 ID |
| `POST` | `/local/sessions/<key>/messages` | `{"text":"...","queue":false}`；返回 `key`、`session_id`、`queued` |
| `GET` | `/local/sessions/<key>/messages?limit=N` | 最近 N 条消息（默认 20，上限 200），含 `has_tool_calls` |
| `GET` | `/local/sessions/<key>` | 状态：`state`、`queue_mode`、`queued`、`model`、`status`、`messages`、`pending_approvals` |
| `GET` | `/local/sessions/resolve?session_id=<id>` | 只读解析稳定 ID / 旧 segment id / key / conversation id → `{session_id(稳定), session_key, source, status, active}`；内部跟随压缩后的 active 段；400/404/409 |
| `POST` | `/local/sessions/<key>/stop` | 取消当前 turn；返回是否确有运行中 turn |
| `POST` | `/local/sessions/<key>/new` | 关闭并重建 Actor；返回新 `session_id` |
| `POST` | `/local/sessions/<key>/delete` | `{"confirm":true,"dry_run":false}`；在线级联删除，dry-run 免 confirm；有在途工作时 409，删除期间同 key 请求返回 `session_deleting` |
| `POST` | `/local/approvals/<id>` | `{"decision":"once|session|always|deny"}`；`always` 需第二次 `confirm` |

共同约定：

- 请求体上限 1 MiB；JSON 严格解码，未知字段返回 `400`。
- 错误体为 `{"error":{"code":"...","message":"..."}}`，HTTP 状态由 `model.ErrorCode` 映射（如 `INVALID_INPUT`→400、`NOT_FOUND`→404、`UNAVAILABLE`→503）。
- TCP 请求（包括 `/local/health`）必须带 `Authorization: Bearer <token>`；Unix socket 依赖文件权限，不做额外 token。
- 审批响应通过 `approval.resolved` 事件广播；由于该事件不带 session id，Runtime 用 approval id → 事件总线路由。

### 3.1 SSE 格式

```text
: connected

event: model.delta
data: {"type":"model.delta","at":"...","session_id":"...","turn_id":"...","text":"Hello"}

: ping

event: turn.finished
data: {"type":"turn.finished","status":"completed",...}
```

- 每条事件为 `event: <type>` + `data: <model.Event JSON>`，事件之间空行。
- 连接后先发 `: connected`；空闲期间每 15 秒发送 `: ping` 心跳，便于客户端探测断线。
- 事件类型包括 `turn.started`、`model.delta`、`tool.started`/`tool.finished`、`approval.requested`/`approval.resolved`、`context.compressed`、`turn.finished`、`session.error`。
- 公共响应（status/submit/messages/lifecycle/SSE/model/command）中的 `session_id` 是稳定公开 ID；公共 DTO 不再包含 `conversation_id`、`active_session_id`、`parent_session_id`。完整字段白名单与 public/admin/internal 分级见 [architecture-contracts.md](./architecture-contracts.md)；内部 `app` 状态结构与 SQLite segment/binding 仍保留这些字段用于运行时路由与审计。
- 客户端断开不会取消 turn；重连后从当前时刻继续接收，历史由 `GET .../messages` 补齐。

### 3.2 curl 示例

Unix socket：

```bash
curl --unix-socket "$SHELTON_HOME/run/shelton.sock" http://unix/local/health
curl --unix-socket "$SHELTON_HOME/run/shelton.sock" \
  -H 'Content-Type: application/json' \
  -d '{"text":"hello"}' \
  http://unix/local/sessions/cli:local:default/messages
curl -N --unix-socket "$SHELTON_HOME/run/shelton.sock" \
  'http://unix/local/events?session=cli:local:default'
```

TCP：

```bash
TOKEN=$(cat "$SHELTON_HOME/run/api.token")
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7788/local/health
curl -N -H "Authorization: Bearer $TOKEN" \
  'http://127.0.0.1:7788/local/events?session=cli:local:default'
```

## 4. 安全边界

- Unix socket：运行目录 `0700`、socket `0600`，只有同用户可连接；启动时只删除死 socket，避免抢占活跃实例。
- TCP：强制回环地址；bearer token 32 字节随机、常量时间比较；token 文件 `0600`、不写日志。token 不是远程认证方案，不要把 `--listen` 指向非回环地址。
- 请求解析：有界请求体、严格 JSON、路径参数校验 session key；错误响应不回显内部路径或密钥。
- 审批：`attach` 的 `/approve`/`/deny` 与 standalone chat 一样直接调用本地 API/ApprovalService；硬黑名单与超时拒绝逻辑不变，gateway 未接入前不存在远程触发路径。
- CLI 不直接写 DB：`attach` 只调用 API；SQLite 写入仍由 Runtime 的 Store 串行路径完成。

## 5. 恢复与重连

- Runtime 启动时从 `session_bindings` 解析每个 key 的 active session；若该段已因压缩结束，则沿内部 segment 关系跟随到 active 子段并重定 binding；对外仍返回该 conversation 的稳定 root session id。
- 每个 turn 结束后刷新 binding，因此正常运行中退出/重启不会丢失已落盘消息。
- attach 检测到 SSE 结束或请求失败时重连；重连成功后刷新 `session_id`、`queue_mode`、running/queued 状态，并同步消息列表。
- 测试 `TestAttachReconnectsAfterRuntimeRestart` 覆盖：首轮对话 → 停 serve → attach 显示 `reconnecting` → 重启 serve → `reconnected` → session id 不变、历史保留 → 第二轮对话成功。

### 5.1 M2-02 崩溃恢复与优雅退出

- 运行标记：schema 没有 `running` 状态，因此每个 turn 在 `state_meta` 写入 `runtime.running_turn.<turnID>`（值=起始 session id）。`turn.started` 同步写入，`turn.finished`（含取消、失败）清除；干净退出不会留下标记。
- 启动恢复：`Store.Recover` 先执行 `PRAGMA wal_checkpoint(TRUNCATE)` 和 `PRAGMA quick_check(1)`，再把每个标记所属 conversation 的当前 active 段标记为 `status=interrupted`、`end_reason=interrupted`，最后清除全部标记。turn 中发生压缩时，标记指向的旧段已 `ended`，恢复会命中当前 active 子段。
- 重开：`Runtime` 在解析 binding、`chat --resume` 在读取 session 时遇到 interrupted 段，会通过 `ReactivateSession` 原子恢复为 active，保留原 session id、消息、用量与 prompt 快照；trace 中不会自动重放崩溃前的模型/工具调用。
- 优雅退出：本地 API 停止监听并关闭 SSE → SessionActor 取消当前 turn 并等待落盘 → 关闭 tools → `Store.Close`（WAL TRUNCATE checkpoint）→ 释放 profile 锁。第二个运行时在锁冲突时报告 PID 并提示 `shelton attach`。
- kill -9：崩溃后 WAL 可能非空、Unix socket 文件残留；内核自动释放 flock，下次 `serve` 清理死 socket 后启动，历史仍可读。`TestServeCrashRecoveryAfterKill9` 用真实 CLI 验证该路径以及优雅退出后的 WAL=0、socket 移除。

## 6. 验收与测试

```bash
# 质量门禁
GOCACHE=/tmp/shelton-go-cache make check

# 本地 API：health、认证、严格 JSON、错误映射、SSE、Unix/TCP 客户端
go test ./internal/localapi -count=1 -v

# Runtime：对话、重启恢复、session 隔离、审批、双进程锁、TCP token
go test ./internal/app -run 'TestRuntime|TestTCPEndpoint|TestWriteTokenFile|TestResolveEndpoint' -count=1 -v

# serve + attach：Unix socket 对话、/status、/new、断线重连
go test ./internal/app -run 'TestServeAttach|TestAttachReconnects|TestSocketPath' -count=1 -v

# CLI flag 校验与帮助
go test ./cmd/shelton -run 'TestRunServe|TestRunAttach' -count=1 -v

# M2-02：真实二进制 kill -9、并发启动拒绝、重启历史与 WAL/socket 清理
go test ./cmd/shelton -run TestServeCrashRecoveryAfterKill9 -count=1 -v

# M2-02：store 恢复/WAL、Chat/Runtime interrupted 重开、turn 标记
go test ./internal/store/sqlite ./internal/app -run 'TestMarkAndClearTurnRunning|TestRecover|TestReactivate|TestCheckpoint|TestChatRecoversInterruptedResume|TestRuntimeStartupRecovery|TestTurnStateSink' -count=1 -v
```

M2-01/M2-02 验收对照：

| 验收项 | 证据 |
|---|---|
| serve + attach 可对话 | `TestServeAttachConversationOverUnixSocket`（真实 `Serve`/`Attach`，两轮回复、`/status`、`/new`） |
| CLI 不直接写 DB | attach 只依赖 `localapi.Client`；Runtime 独占 Store；测试在临时 home 中验证消息由 serve 落盘 |
| 断开重连不丢会话 | `TestAttachReconnectsAfterRuntimeRestart`（同 session id、历史保留、继续对话） |
| 本地 API 认证 | Unix socket `0600` 断言；TCP 错误 token `401`、token 文件 `0600` |
| 单运行时 | `TestRuntimeRejectsSecondProfileLock`；`TestServeCrashRecoveryAfterKill9` 中第二个真实进程返回锁冲突 |
| 优雅退出 | serve 停止后 SSE handler 退出、`Shutdown` 返回；测试清理无超时；SIGTERM 后 WAL=0、socket 移除 |
| 崩溃重启后历史可读 | `TestServeCrashRecoveryAfterKill9`：阻塞 fake provider 中 kill -9，重启后同 session id 与崩溃前 user 消息可读 |
| 无 WAL/锁残留 | 崩溃后 WAL 非空是预期恢复数据；重启替换死 socket、成功获取锁；优雅退出后 WAL 与 socket 均清理 |

## 7. 限制

- Windows 未实现命名管道；Unix socket 构建返回明确错误，请使用 `--listen tcp://127.0.0.1:PORT`。TCP 实现跨平台可用。
- `server.auto_start` 尚未实现，`serve` 需手动启动。
- attach 是纯文本 REPL，不是 Bubble Tea TUI；命令仅覆盖上表子集。
- 本地 API 已提供 session 状态/消息/新建/停止/删除、只读 resolve、命令面、
  gateway 事件游标与 SSE 跟随；cron 没有本地 API 端点（使用 `shelton cron`）。
- 在线删除要求会话 idle 且无在线订阅者；`shelton session delete --online`
  的完整拒绝矩阵见 [session-lifecycle.md](./session-lifecycle.md)。
- 审批 `always` 仍只保留在进程内，`approvals` 表/JSONL 审计属于 M2-09。
