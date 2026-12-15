# v1.12.2 发布说明：Gateway Discovery TCP URL 修复

> 状态：2026-12-13。零迁移，schema 仍 v7。

## Fixed

v1.12.1 的 discovery 文件内容为：

```text
tcp://127.0.0.1:8787
```

但 Local API 客户端要求 HTTP base URL，导致：

```text
localapi: unsupported base URL scheme "tcp"
```

v1.12.2 在读取 `tcp://` endpoint 后转换为：

```text
http://127.0.0.1:8787
```

Unix discovery 行为不变。

## Verification

```text
TestAttachUsesDiscoveredTCPAsHTTP
go test ./...
```
