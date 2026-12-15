# v1.26.0 发布说明：隐藏 session segment/binding

> 状态：2026-12-15。零迁移，schema 仍 v8；包含自 v1.23.0 之后准备的兼容边界收口与稳定会话身份改动。

## Added

- 稳定公开 session id（conversation 的 root session 段）：压缩/resume 不改变；fork 生成新会话与新稳定 id；
- 统一标识符解析：稳定 id、旧 segment id、conversation id、session binding key 均可作为输入；
- 入口隐藏内部字段：
  - Local API status/submit/messages/lifecycle/SSE/command/model 使用稳定 `session_id`，不再输出 `conversation_id`、`active_session_id`；
  - ACP 继续支持 `acp_/sl_/sid_` 兼容 scheme，压缩/resume 后 id 稳定，fork 响应不再暴露 `conversationId`；
  - CLI `session list/show` 按 conversation 聚合为稳定会话视图，隐藏绑定/压缩血缘；
  - Dashboard sessions 每个 conversation 一行稳定 id，以 `live` 标记实时能力，不再输出 `conversation_id`/`session_key`；
  - gateway/control-plane 路由保持 key → 内部 binding，对外命令输出稳定会话 id；
- Store 增加 `PublicSessionID` / `ActiveSegment` 收口 helper；`check-boundaries.sh` 增加 session/binding SQL 边界守卫；
- 兼容测试覆盖旧 segment id/key/conversation id、旧 ACP id、压缩后稳定身份、隐藏字段与 SQL 边界。

## Changed

- `/compact` 不再输出内部新 segment id / previous session；上下文压缩提示不再暴露 segment 切换；
- SSE `/local/events?session=` 接受稳定 id 或旧标识符，服务端解析到内部 key；事件 `session_id` 统一为稳定 ID；
- `make gate` 继续包含 `check-boundaries.sh` 与 ACP/CLI 集成门禁。

## Limits

- 内部 session segment 与 session_bindings 表保持不变；可选的 schema 简化（v1.26-11）未执行；
- 旧 JSON 字段只从新响应隐藏，旧请求标识符继续兼容解析；
- 不新增第三方依赖、cgo、schema/config 键或平台支持。

## Verification

```text
make check
make gate
make release-smoke
```
