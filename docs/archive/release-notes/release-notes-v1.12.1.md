# v1.12.1 发布说明：Gateway Discovery 补丁

> 注：v1.12.1 的 TCP discovery URL 存在回归，已由 v1.12.2 修复。

> 状态：2026-12-13。零迁移，schema 仍 v7；无新增配置键。

## 背景

当 `serve` 使用 TCP 启动时，`attach`/ACP 仍默认连接 Unix socket，导致：

```text
dial unix .../run/shelton.sock: no such file or directory
```

## Added

- `serve` 在监听建立后写入 `<profile>/run/gateway.endpoint`。
- 文件只有一行，内容为实际 endpoint：
  - `unix:/absolute/path`
  - `tcp://127.0.0.1:PORT`
- `attach`/ACP 未显式指定 `--server`/`--socket` 时读取该文件。
- 解析顺序：
  1. 显式参数
  2. `run/gateway.endpoint`
  3. 默认 Unix socket
- TCP discovery 继续使用 `<profile>/run/api.token`。

## Security

- discovery 文件 `0600`，目录 `0700`；
- 原子写、正常退出删除；
- 必须是普通文件，拒绝符号链接；
- Unix socket 必须绝对路径；
- TCP endpoint 必须是 loopback；
- 文件不包含 token、profile、版本或能力信息；
- 显式参数始终优先。

## Limits

- 一个 `serve` 仍只监听一种传输，不支持 Unix + TCP 同时监听。
- 使用自定义 `--token-file` 的 TCP 服务需要显式传 token/token-file；discovery 只记录 endpoint。
- 不是 HTTP/mDNS/远程发现。

## Verification

```text
go test ./...
CGO_ENABLED=0 go build ./cmd/shelton
TestGatewayEndpointRoundTrip
TestGatewayEndpointRejectsUnsafeFiles
```
