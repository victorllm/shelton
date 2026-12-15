# Shelton v1.5.0 发布说明

> 状态：**已发布**（2026-12-07；tag `v1.5.0` → `d05cc52`，Release run
> `47724063981` 的 verify/verify-windows/publish/docker 全部 success；
> GitHub Release 7 个资产与 GHCR `ghcr.io/victorllm/shelton:v1.5.0`/
> `latest` 已发布）。本机发布日门禁与结果见
> [v1.5-release-checklist.md](./v1.5-release-checklist.md)；真实公网/平台
> 与 72h soak 留发布后人工验收。
> v1.5 是“联网与互操作”版本：默认关闭的 Web 抓取/搜索、统一 SSRF 底线与
> MCP Streamable HTTP。零迁移，schema 仍为 v5；新增 `web.*` 与 MCP
> `transport/url/headers` 配置键。

## 亮点

- **默认关闭的 Web 工具**：新增 `web_extract` 与 `web_search`。`web.enabled`
  默认 false；关闭时不注册工具、不读取搜索密钥、不发起网络请求。启用后
  `web_extract` 抓取公开 http(s) URL 并返回有界可读文本，
  `web_search` 通过 SearXNG 或 Brave 检索；结果标记 `untrusted` 并做注入
  扫描。
- **NetGuard SSRF 底线**：所有模型可控 URL 仅允许 http/https，拒绝
  userinfo、非 ASCII host、loopback/private/link-local/multicast/
  unspecified/metadata/CGNAT/6to4/NAT64/文档网段；DNS 解析后固定公网 IP
  拨号防 rebinding；重定向逐跳重校验（≤5）；响应大小与连接/TLS/首字节/
  总超时；禁用环境代理。
- **搜索 provider**：SearXNG（自托管 JSON API）与 Brave Search；后者密钥
  只从 `.env`/进程环境读取。未配置 provider 时 `web_search` 不注册。
- **MCP Streamable HTTP（P1）**：`mcp.servers.<name>.transport: http` 使用
  单端点 POST JSON-RPC，支持 JSON/SSE 响应、`Mcp-Session-Id`、协议
  `2025-06-18`（stdio 保持 `2024-11-05`）、会话失效仅对 initialize/list
  重试一次、8 MiB 上限、无重定向、HTTPS（loopback 例外）与 header 白名单。
  stdio 行为、审批、过滤与工具命名不变。
- **v1.5 集成门禁**：新增 `cmd/shelton/m9_demo_test.go`
  （`TestM9GateDemo`/`TestM9VersionInterop`）、`scripts/m9-gate.sh` 与
  `make m9-gate`。

## 行为变化

1. `web.enabled` 默认 false；只有显式启用才会出现 `web_extract`/
   `web_search`。
2. 外部群聊仍拒绝内容型命令；Web 工具在 CLI/attach/ACP/Web chat/
   Telegram/Webhook 私聊与 cron/subagent（启用时）共享同一工具快照。
3. 新增 `web` 与 MCP `transport/url/headers` 配置键；v1.4 严格 YAML 在
   回滚前必须删除这些键。
4. Web 工具审计只记录 host+path、状态与计数；搜索 query、URL query、
   页面正文、snippet 与 MCP header 值不写审计/日志/错误。

## 配置与隐私

```yaml
web:
  enabled: true
  timeout_seconds: 20
  max_bytes: 2097152
  max_chars: 20000
  allowed_domains: []
  denied_domains: []
  search:
    provider: searxng
    base_url: http://127.0.0.1:8888
    api_key_env: ""
    timeout_seconds: 10
    max_results: 5
```

- `web.enabled=true` 要求 `security.ssrf_protection=true`；NetGuard 基线
  没有关闭开关。
- Web 工具不发送 Cookie/Authorization、不执行 JS、不下载文件。
- 搜索密钥与 MCP HTTP header 只从 `.env`/进程环境读取，不写日志或错误。
- 残余风险：模型仍可能把数据放进公开 URL 的 query/path 造成外带；敏感
  环境应配置 `allowed_domains`。

## 升级

无需数据库迁移，替换二进制并重启 `serve` 即可：

```bash
shelton backup --out ~/shelton-pre-v1.5.0.tar.gz
bash install.sh --version v1.5.0
shelton doctor
```

现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
schema 仍为 v5；`doctor` 的 migrations 检查应报告当前版本。

## 回滚

1. 停止 `serve`。
2. 从 `config.yaml` 删除 `web` 块与 MCP `servers.<name>` 的
   `transport/url/headers` 键（或使用不含新键的配置）。
3. 安装并启动 v1.4.0 二进制；数据库 schema 仍为 v5，可直接打开。
4. 如需完全回到升级前状态，使用升级前 `shelton backup` 归档执行
   `restore --from <archive> --yes`。

回滚后 Web 工具与 MCP HTTP 不可用；stdio MCP、会话、记忆、cron 与 gateway
历史不受影响。

## 已知限制

- Web 默认关闭；不支持 JS/登录/Cookie/文件下载/PDF/OCR/图片/音频；动态
  页面可能只得到很少正文。搜索 provider 仅 SearXNG/Brave。
- Web 工具不触发审批；默认关闭、域名策略、NetGuard 与 `untrusted` 包装
  是控制边界。公开 URL 外带风险需用 `allowed_domains` 收紧。
- MCP HTTP 不支持旧 HTTP+SSE、OAuth、resources/prompts/sampling/roots、
  `tools/list_changed` 热刷新；`tools/call` 不自动重试会话失效。
- 新增配置键使 v1.4 无法直接读取 v1.5 配置；数据库可互开。
- 自动化门禁使用 loopback fake 搜索/MCP 服务；真实公网抓取、真实
  SearXNG/Brave、真实远程 MCP、Docker/SSH/Telegram/Windows 与 72h soak
  仍为发布日人工门禁。

## 验证

本地结果见 [v1.5-release-checklist.md](./v1.5-release-checklist.md)。
`make check`、未缓存全量 `-race`、`make m9-gate`、`make m8-gate`、15s soak
与 Markdown 检查通过后，才进入发布日流程。
