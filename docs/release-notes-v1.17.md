# v1.17.0 发布说明：删除 legacy gateway 与重复命令路径

> 状态：2026-12-15。零迁移，schema 仍 v7；外部 HTTP/SSE/ACP/Telegram/Webhook 协议不变。

## Removed

- 删除 legacy gateway router：
  - `startGateway`
  - `startLegacyRouter`
  - `gatewayRunner`
  - `gatewayRuntime`
  - `stopGateway` / `stopRouters`
  - legacy gateway tests
- `gateway.control_plane.enabled=false` 不再支持，配置校验明确拒绝；
- 删除 standalone chat 旧 `handleSlashCommand` legacy parser 分支；
- 删除 attach 客户端旧 slash 命令解析分支；
- 删除 legacy rollback/disabled browser tests。

## Changed

- `serve` 始终启动 gateway control plane + outbox；
- standalone chat 始终使用 embedded command plane；
- attach 除 `/exit` `/quit` 外全部走 Local API command contract；
- gateway control plane 历史读取通过 `contract.SessionService.MessagesForSession`；
- 新增 `make v117-gate` 契约/适配器/ACP 门禁。

## Limits

- v1.17 不新增平台/协议；
- 不删除数据库表/列，保留 v1.16 数据兼容；
- 旧版 attach/ACP 连接 v1.17 需支持 command contract（v1.16+）。

## Verification

```text
go test ./...
make check
make v117-gate
```
