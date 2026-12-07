# Web 工具（v1.5）

v1.5 新增只读 Web 工具，默认关闭。启用后 Agent 可以抓取公开网页并返回可读
文本，或通过配置的搜索 provider 检索网页。所有模型可控 URL 都经过
`security.NetGuard`：SSRF、DNS rebinding、重定向、响应大小与超时都在这里
统一处理。

> 默认 `web.enabled: false`。关闭时不注册工具、不读取搜索密钥、不发起任何
> 网络请求；工具 schema 与 v1.4 一致。

## 1. 配置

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

`web.enabled=true` 要求 `security.ssrf_protection=true`（默认）。配置校验会
拒绝越界值、非法域名条目与不完整的 provider 配置。回滚到 v1.4 前必须删除
整个 `web` 块，否则 v1.4 的严格 YAML 解码会报未知字段。

### 1.1 搜索 provider

| provider | 必填 | 说明 |
|---|---|---|
| `searxng` | `base_url` | SearXNG 实例根地址；loopback 允许 `http`，其他 host 必须 `https` |
| `brave` | `api_key_env` | Brave Search API；`base_url` 为空时使用官方端点，必须 `https` |

`searxng` 的密钥可选，若配置了 `api_key_env` 则作为 Bearer token 发送。
Brave 的密钥只从 profile `.env`/进程环境读取；缺失时启动失败，错误只报环境
变量名。`provider` 为空时不注册 `web_search`。

## 2. `web_extract`

参数：

| 参数 | 说明 |
|---|---|
| `url` | 公开 http(s) URL，最多 2048 字节 |
| `max_chars` | 可选；1000–100000，默认 `web.max_chars` |

行为：

- 仅 GET；不发送 Cookie/Authorization，不执行 JavaScript，不下载文件。
- 只接受 text-like 响应：`text/*`、HTML/XHTML、JSON、XML；其他类型返回
  `UNSUPPORTED_CONTENT`。
- HTML 会移除注释、`script`/`style`/`noscript`/`template`/`title`/`svg`/
  `iframe`/`object`/`embed`，保留正文与块级换行，解码实体并折叠空白。
  `<title>` 单独返回。
- charset 依次取 BOM、Content-Type、HTML `<meta charset>`；支持 UTF-8、
  ASCII、ISO-8859-1、Windows-1252 与 UTF-16 BOM；其他 charset 尽力按 UTF-8
  解码并标记 `charset_unsupported`。
- 结果标记 `untrusted: true`，包含 `url/final_url/status/title/content_type/
  charset/truncated/injection_warnings/content`；注入扫描只返回命中类别，
  不返回匹配文本。
- 超过 `max_chars` 时截断；大结果继续走工具注册表的 artifact/头尾预览。

## 3. `web_search`

参数：`query`（1–500 字符）、`count`（1–10，可选）。返回
`{untrusted, provider, query, results, truncated}`；每条结果包含
`title/url/snippet/source`。结果按 URL 去重，只保留 http(s)，snippet 与
title 有界。provider 的 401/403、429、5xx、畸形 JSON、超时分别映射为稳定
工具错误码；密钥、查询与响应原文不写日志或错误。

## 4. NetGuard 安全底线

所有 `web_extract` 请求：

- 仅允许 `http`/`https`，拒绝 userinfo、非 ASCII host、非法端口、控制字符
  与超长 URL。
- 解析 A/AAAA，拒绝 loopback、RFC1918/ULA、link-local、multicast、
  unspecified、metadata、IPv4-mapped IPv6、CGNAT、6to4、NAT64 与文档网段；
  解析结果中只要有一个非公网地址即整体拒绝。
- 每次请求/hop 解析一次并固定公网 IP，`DialContext` 只拨这些 IP，避免 DNS
  rebinding。
- 手动跟随最多 5 次重定向，每跳重新校验 URL、DNS 与域名策略。
- 响应 body 受 `web.max_bytes` 限制；有 Content-Length 时提前拒绝，未知时
  读取到上限 +1 后返回 `RESPONSE_TOO_LARGE`。
- 禁用环境代理；TLS 使用系统根证书并校验主机名；连接/TLS/响应头/总超时
  都有界。
- 域名策略：`allowed_domains` 为空允许任意公网 host；条目匹配 exact host
  或子域；`denied_domains` 优先；重定向后的 host 也重新匹配。

## 5. 工具集与上下文

- toolset 为 `web`；`readonly` 预设包含 Web 工具；`subagent` 与 `cron`
  默认继承（`web.enabled=true` 时）。
- Web 工具是只读网络工具，不触发审批；默认关闭、域名策略、NetGuard 与
  `untrusted` 包装是控制边界。
- CLI、attach、ACP、Web chat、Telegram/Webhook 私聊共享同一 Runtime 工具
  快照；关闭时所有入口都没有这两个工具。

## 6. 审计与隐私

- `web_extract` 的事件 `args_preview` 与审计 `ArgsRedacted` 只记录
  host+path，去掉 query/fragment；结果摘要只记录状态、content-type、字符
  数、截断与注入类别数，不写正文。
- `web_search` 审计只记录 provider、结果数与状态，不写 query 或 snippet。
- 日志不记录完整 URL 查询、响应 body、搜索密钥或 MCP HTTP header 值。
- Web 内容视为不可信数据；注入扫描结果只作为提示，不进入 system prompt，
  不自动写入记忆/技能。

## 7. 已知限制

- 不执行 JavaScript，不登录、不带 Cookie、不下载文件、不处理 PDF/OCR/
  图片/音频。
- HTML 提取是标准库的有界文本提取，不做 readability 评分或 DOM 重排；
  某些动态页面可能只得到很少正文。
- 搜索 provider 只支持 SearXNG 与 Brave；不抓取 Google/DuckDuckGo HTML。
- Web 工具默认关闭；模型仍可能把数据放进公开 URL 的 query/path 造成外带，
  敏感环境应配置 `allowed_domains`。
- `web_extract` 的成功路径无法在完全离线的自动化测试中覆盖；M9 gate 使用
  本地搜索/MCP 服务并验证 SSRF 拒绝，真实公网抓取属于发布前手工验收。

## 8. 验证

```bash
go test ./internal/security ./internal/web ./internal/websearch ./internal/tool/builtin/web -count=1
go test -race ./internal/security ./internal/web ./internal/websearch ./internal/tool/builtin/web -count=1
make m9-gate
```

`make m9-gate` 使用真实二进制、fake provider、loopback SearXNG 与
Streamable HTTP MCP server，覆盖工具注册、搜索、MCP 调用、SSRF 拒绝与
审计脱敏；有 `v1.4.0` tag 时再验证互开。
