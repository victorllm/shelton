# v1.27.0 发布说明：公开契约与 SSE 会话身份收口

> 状态：2026-12-15。零迁移，schema 仍 v8；不改变公共 wire 语义（仅收紧公开字段并修正事件稳定 ID）。

## Added

- Local API handler 强制使用 `contract.SessionService` / `ModelService` / `CommandService`，移除 15 处旧 runtime fallback 分支；
- 新增内部 `app.sessionState` 与公开 DTO 的明确边界：公开 session DTO 不再携带 `json:"-"` 内部字段；
- `contract.SessionRef` 移除旧 `SessionID`、`ActiveSessionID`、`ConversationID`、`ParentSessionID` 字段，`Submission`/`Messages`/`CommandResult` 移除重复的旧 `SessionID` 字段；
- 事件契约增加稳定公开 `ID`：SSE 对每个事件映射所属会话的稳定 session id，支持同一流期间 `/new`、`resume`、压缩后的正确 ID；
- Store 新增 `StableSessionIDForSession` / `StableSessionIDForEvent` 只读解析 helper；
- 公开 JSON 字段白名单测试 helper（`internal/testutil`），覆盖 Local API、SSE、Dashboard、ACP、CLI session JSON；
- `check-boundaries.sh` 增加 contract 旧 segment/binding 字段守卫。

## Changed

- Local API SSE 不再在订阅时缓存单个 public session id，而是按事件输出稳定 ID，且不输出 `conversation_id`；
- 文档版本基线、发布历史、公开/管理/内部字段可见性口径统一；
- 文档新增 `docs/archive/plans/v1.27-plan.md`，`v1.26-11` 明确为 deferred。

## Limits

- 零迁移，schema 仍 v8；内部 session segment/binding 表与 store 路由保持；
- 搜索/审计等管理输出保留内部 conversation/segment id（文档已明确分级）；
- 不新增第三方依赖、cgo、schema/config 键或平台支持。

## Verification

```text
make check
make gate
make release-smoke
```
