# v1.55.0 发布说明：半迁移增量与执行计划落地

> 状态：2026-12-18。零迁移，schema 仍 v16；外部协议与安全行为保持兼容。

## Added

- v1.55.0 执行计划 `docs/v1.55.0-plan.md`，覆盖 G1–G10、32 个任务和检查点；
- kernel 侧会话/读路径/模型/contract 端口的增量契约测试与边界标记。

## Changed

- 按“接受半迁移”约定，对 V2–V10 任务进行增量推进并逐 task 记录提交；
- 保留 V1 `ContractCommandService` 迁移成果与既有 kernel ports/cache/state。

## Limits

- CP-G1 尚未完全通过：`runtimeSession` runner/watch/adopt/close、session 构造路径、session cache/reaper/eviction 运行时所有权仍在 `internal/app`；
- G2–G10 的 session read lifecycle、submit/queue、interrupt/subscribe、resume/fork/archive/delete、model/contract 主状态机仍主要留在 `internal/app/runtime.go` / `runtime_contracts.go`；
- `docs/v1.55.0-plan.md` 已如实记录 `[~]` 偏差；
- 零迁移，schema 仍 v16；无新增依赖/cgo/schema/config 键。

## Verification

```text
make docs-check
make gate
make release-smoke
```
