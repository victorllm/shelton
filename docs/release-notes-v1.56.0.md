# v1.56.0 发布说明：G1–G10 kernel 垂直迁移与收口

> 状态：2026-12-18。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- v1.55.0 计划的 G1–G10 垂直迁移完整落地，CP-G1…CP-G10 全部通过；
- kernel-owned session runtime state/cache/构造/runner/watch/actor/queue；
- kernel-owned read lifecycle、submit/queue/attachments、interrupt/subscribe、stable event ID；
- kernel-owned resume/fork/archive/unarchive、delete session；
- kernel-owned model state/catalog/switch、ContractSession/Model/Command services；
- app session/model adapter 拆分与 `runtime.go` facade 行数/contract service 类型结构门禁。

## Changed

- app `runtime.go` 收薄为 composition/process/Runtime facade；
- app 删除旧 contract service 实现及 session/model 业务实现，保留调用边界与 DTO adapter；
- 文档同步 G1–G10 完成状态、当前架构与发布验证证据；
- 保留 v1.55.0 历史发布说明和 32 个任务增量提交。

## Verification

```text
go test -race ./internal/app/kernel ./internal/app -count=1
make docs-check
make gate
make release-smoke
```

## Limits

- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键或外部协议字段。
- 发布级行为未改变；本版本聚焦内部架构边界与可验证性。
