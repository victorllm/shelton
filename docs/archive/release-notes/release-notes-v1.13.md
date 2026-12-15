# v1.13.0 发布说明：跨入口 ACP 生命周期与凭据韧性

> 状态：2026-12-14。零迁移，schema 仍 v7；无新增必需配置项。

## Added

- ACP session id 新增 `sl_<base64url(key)>` 与 `sid_<session-id>` 形式；
- ACP `session/load` 可加载 CLI/Dashboard/Telegram 创建的任意合法会话；
- ACP 扩展方法：
  - `shelton/session/resume`
  - `shelton/session/fork`
  - `shelton/session/archive`
  - `shelton/session/unarchive`
- ACP `initialize._meta` 广告 session 生命周期能力；
- `serve` 默认复用合法 `api.token`，新增 `--rotate-token`；
- Local API 客户端在 401 时重新读取 token 文件并重试一次；
- `doctor` 新增 `gateway_discovery` 只读检查。

## Changed

- `attach`/ACP 读取 `run/gateway.endpoint` 后使用 HTTP base URL 连接 TCP；
- resume/fork 继续保留 session 的 model/model_config 与 workspace 校验；
- ACP archive 后移除该 key 的 ACP session 映射。

## Limits

- ACP resume/fork/archive 扩展不是 ACP 标准方法，标准客户端只能使用 `session/load`；
- 一个 `serve` 仍只监听一种传输，不支持 Unix + TCP 同时监听；
- 自定义 `--token-file` 的 TCP 服务仍需显式 token/token-file；discovery 只记录 endpoint；
- 跨入口 fork/resume 仍需满足 workspace 一致性与单 writer 约束。

## Verification

```text
go test ./...
make check
make release VERSION=v1.13.0
make release-smoke
```
