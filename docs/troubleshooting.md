# 故障排查

> 先确认版本、配置和 profile 状态，再看日志。不要为了排查把 profile 目录、数据库
> 或 `.env` 上传到公开位置；它们包含对话、路径和配置。

## 1. 先做这四件事

```bash
shelton version
shelton config check
shelton doctor
tail -n 100 ~/.shelton/logs/shelton.log
```

`doctor` 检查 profile 目录、`config.yaml`、`.env` 权限、SQLite 完整性、schema/
迁移、profile 锁和磁盘。退出码：

| 退出码 | 含义 |
|---|---|
| 0 | 全部通过（可能有警告） |
| 1 | 存在错误 |
| 2 | 参数错误 |

机器可读：

```bash
shelton doctor --json
shelton doctor --connectivity    # 额外探测默认模型
```

审计事件在 `<home>/logs/audit-YYYY-MM-DD.jsonl`（按 `logging.audit_file` 的目录/
前缀生成每日文件），权限 0600。审计是 best-effort；关键错误仍以主日志为准。

## 2. 进程与 profile 锁

### 2.1 `profile is already served by pid ...`

同一 profile 同时只能有一个 `serve`/standalone Runtime。错误信息会带 PID、启动
时间和版本。

```bash
shelton attach                 # 附着到已运行的 serve
ps -fp <pid>                   # 确认进程
kill -TERM <pid>               # 优雅停止
```

`chat`、`cron`、`backup`、`restore` 也持有 profile 锁。使用这些离线命令前先停止
`serve`；`usage`、`session list/show/search` 是只读的，可以在 `serve` 运行时执行。

### 2.2 锁文件残留

锁是操作系统文件锁，进程退出后自动释放。不要手工删除 `run/` 下的锁文件来“修
复”；先确认没有进程持有。`doctor` 的 `lock` 检查会报告持有者。

### 2.3 两个 profile

不同 `--profile` 有独立 home、数据库和锁，可以并行运行。确认命令使用同一
`--home`/`--profile`，否则会看到“没有会话/没有任务”。

## 3. 配置

```bash
shelton config check --home ~/.shelton --config ~/.shelton/config.yaml
```

常见错误：

| 现象 | 原因 |
|---|---|
| `field ... not found` | 严格 YAML 校验；拼写错误或字段不属于该节 |
| 多个 YAML 文档 | 只允许一个 `---` 文档 |
| `${VAR}` 原样保留 | 变量未定义；检查 `.env` 和进程环境 |
| 值含 `#`/`:` 被截断 | YAML 中给 `${VAR}` 加引号 |
| `invalid terminal.backend` | 只支持 `local`、`docker`、`ssh` |
| checkpoint + ssh 冲突 | SSH 后端不支持 checkpoint，关闭 `checkpoint.enabled` |
| webhook route 重复 | `path` 或 chat/thread 组合重复 |

配置优先级（高到低）：CLI flags > 进程环境 > profile `.env` > base `.env` >
`config.yaml` > 默认值。排查时先确认没有同名环境变量覆盖。

`config check` 的警告不导致失败；错误退出码为 1。

## 4. Provider 与模型

### 4.1 401/403

- `api_key_env` 指向的变量是否存在于 `.env` 或进程环境；
- profile `.env` 是否覆盖了 base `.env`；
- key 是否被撤销/过期；
- 多 key pool 中是否所有 key 都在冷却（401/403/429 会轮换并冷却 60 秒）；
- Anthropic 使用 `x-api-key`；OpenAI-compatible 使用 `Authorization: Bearer`。

错误只显示环境变量名，不显示 key。不要把 key 粘贴到 issue 或日志。

### 4.2 404

- `openai_chat` 的端点就是 `<base_url>/chat/completions`，**不会**自动补 `/v1`；
  官方默认是 `https://api.openai.com/v1`；
- `openai_responses`：裸域名 → `/v1/responses`，`/v1` → `/v1/responses`；
- `anthropic_messages`：裸域名 → `/v1/messages`，`/v1` → `/v1/messages`；
- 模型名是否存在于该 provider；`<provider>/<model>` 的第一段必须是已注册
  provider，否则整串按默认 provider 的模型名处理；
- 反向代理是否剥离了路径前缀。

### 4.3 429

- 已配置 `model.fallbacks` 时会自动切换；日志会标注实际 provider/model；
- 连续 3 次可回退失败会熔断该 provider 60 秒；
- 超出熔断窗口仍 429：降低并发、检查配额，或增加备份 provider；
- 多 key 会自动轮换，但所有 key 都限流时返回 `unavailable`；
- 没有退避重试；429 后立即尝试下一个目标。

### 4.4 超时

- provider 请求有超时；连接失败/超时分类为可重试；
- 复杂任务可降低 `agent.max_iterations`？不，迭代多不是超时原因；检查网络、
  代理和模型端延迟；
- 流式在可见输出前失败会单次回退非流式；已经输出后不会重试。

### 4.5 context overflow

错误码 `context_overflow`。Shelton 在每次模型调用前预检：

- 估算 token 超过窗口 50% 触发压缩；
- 输入+输出超过 80% 触发压缩；
- 压缩保留最后 `context.protect_last_n` 条，不拆 tool 对；
- 摘要失败时使用确定性兜底。

仍然溢出时：

1. `/new` 开新会话；
2. 减少 `model.max_output_tokens`，给输入留空间；
3. 检查模型元数据是否与实际窗口一致（内置目录可能偏保守）；
4. 避免一次读入超大文件；用 `offset`/`limit` 分段。

压缩会创建子 session；`--resume` 会自动跟随 active 子段。

### 4.6 流式输出异常

- 端点返回 JSON 时按非流式处理；
- SSE 在可见文本前失败会重试一次非流式；
- 已有可见输出后失败不会重试，避免重复内容；
- 代理必须关闭响应缓冲，并允许 `text/event-stream`。

## 5. 数据库与会话

### 5.1 `quick_check` 失败

```bash
shelton doctor --json
```

不要手工 `sqlite3` 修改生产库。停止 `serve`，先复制整个 profile，再考虑：

```bash
shelton backup --out /safe/place/shelton-backup.tar.gz
```

如果 `state.db` 无法打开，使用最近备份恢复：

```bash
shelton restore --from <archive> --yes
```

恢复会把现有数据移到 `backups/pre-restore-<UTC>/`，不会直接覆盖。

### 5.2 WAL 很大

- 正常退出会执行 `wal_checkpoint(TRUNCATE)`；
- `kill -9` 后 WAL 可能非空；下次启动会恢复并 checkpoint；
- 长期运行且 WAL 持续增长：检查是否有长事务/长读连接；`doctor` 显示 WAL 大小；
- 不要在 `serve` 运行时复制 `state.db`；用 `shelton backup`。

### 5.3 找不到会话

- `--resume` 使用 session id，不是 session key；`chat --resume` 与
  `attach --resume` 都可用；
- 压缩后旧 session 已结束，`--resume` 会跟随 active 子段；
- gateway 会话使用 `gw:...` key；`attach --session` 要匹配，或直接用
  `attach --resume <session-id>` 解析对应 key；
- `shelton session search` 可以跨会话检索；
- 确认 `--profile`/`--home` 一致。

### 5.4 会话被标记 interrupted

进程崩溃或强杀后，运行中的 turn 会在启动时标记 `interrupted`。访问该会话会
原 id 重开并保留历史。这是预期恢复行为，不是数据丢失。

## 6. 工具与审批

### 6.1 命令一直等待审批

- 管道/`-q`/cron/subagent 没有审批前端，危险命令会 fail-closed；
- 交互式 TTY 才会显示审批；
- `attach` 支持 `/approve`/`/deny`；
- 审批超时默认拒绝（`approvals.timeout_seconds`，默认 300）；
- `always` 需要二次确认；shell 授权写入独立 AlwaysGrant 存储（受 TTL/`persist_always` 控制），不改写配置。

### 6.2 命令被硬黑名单拒绝

硬黑名单永远生效，`approvals.mode: off` 也不能绕过。改用安全命令或拆分为可审查
的步骤；不要尝试编码/别名绕过。

### 6.3 `APPROVAL_REQUIRED`

无头环境中的 MCP 工具或需要审批的工具被拒绝。可选：

- 在 `approvals.command_allowlist` 加入必要命令，并使用
  `approvals.cron_mode: allow_safe`；
- 只使用带 `readOnlyHint=true` 的 MCP 工具；
- 改为交互式 `chat`/`attach` 执行。

### 6.4 文件工具拒绝

- 路径逃逸 workspace；
- 命中内置受保护位置（profile/base home、`~/.shelton`、`~/.ssh`、`/etc`）或
  `security.protected_paths` 追加的路径；
- 文件超过 2 MiB 或为二进制；
- 符号链接指向允许根之外；
- 写入目标是目录。

用 workspace 内的相对路径，或调整 `agent.workspace`。不要通过 `terminal`
绕过路径保护。

### 6.5 输出被截断

大工具结果会写入 artifacts，并给模型头尾预览。artifacts 在 `serve`/`chat`
启动后与每 6 小时按 `context.artifact_ttl_days`（默认 30 天，`0` 关闭）清理，
并且有权限限制。需要完整内容时让模型分段读取或用 `search_files`。

## 7. Gateway

### 7.1 Telegram 无响应

| 检查 | 说明 |
|---|---|
| `gateway.enabled` | 总开关 |
| `gateway.telegram.enabled` | adapter 开关 |
| `TELEGRAM_BOT_TOKEN` | 只从 `.env`/环境读取；错误只显示变量名 |
| 日志 | `getMe` 失败、401、409 等 |
| 409 Conflict | 同一 bot token 被另一个进程/服务用 `getUpdates` 轮询；停止另一个实例或 webhook |
| 群组消息 | 默认只响应 @mention 或斜杠命令；检查 `group_require_mention` |
| 私聊只回配对码 | 用户未授权；`shelton pairing approve telegram <code>` |
| 未知群组静默 | 设计如此；先加入 allowlist |

### 7.2 Webhook

| 状态码 | 原因 |
|---|---|
| 401 | 签名错误、时间戳超出 ±5 分钟、`request-uri` 不匹配（包含 query） |
| 400 | JSON 非法/字段缺失 |
| 413 | 请求体超过 64 KiB |
| 415 | 不是 `application/json` |
| 404 | route 不存在 |
| 405 | 不是 POST |
| 503 | adapter 正在关闭 |

签名必须对**原始字节**计算：`timestamp + "\n" + request-uri + "\n" + body`。
代理重写路径或添加 query 会导致签名不匹配。重放（同 route + message_id，10 分钟
内）会被幂等忽略。

### 7.3 回调失败

- `callback_url` 必须可被 Shelton 访问；
- 不跟随重定向；
- TLS 证书必须有效；
- 429/408/5xx/网络错误会重试 3 次；
- 检查对端是否校验了相同的 HMAC。

### 7.4 授权

授权顺序：平台全放行 → DM 配对 → 平台 allowlist → 全局 allowlist → 全局全放行
→ 拒绝。`gateway.default_deny: false` 会放开未匹配用户，只应用于完全可信环境。

## 8. Cron 与子 Agent

### 8.1 Cron 不触发

- `cron.enabled` 是否为 true；
- job 是否 paused；
- `next_run_at` 是否存在（一次性任务触发后为空）；
- 守护进程是否在运行；
- `skipped_overlap` 表示上次 run 未结束；
- `missed` 表示停机超过 catch-up 窗口（默认 1 小时）；
- 时区是否有效（IANA 名称）。

### 8.2 Cron 审批被拒

无头审批默认 `deny`。使用安全命令，或设置 `approvals.cron_mode: allow_safe` 并
把命令加入 `command_allowlist`。硬黑名单始终优先。

### 8.3 Cron CLI 获取不到锁

`cron` CLI 持有 profile 锁，必须先停止 `shelton serve`；运行时内用 `cronjob`
工具或 attach 管理。

### 8.4 子 Agent

| 现象 | 处理 |
|---|---|
| `DELEGATION_BUSY` | worker/队列满；减少批量或等待 |
| 结果迟迟不出现 | 父会话没有下一轮；结果仍在 `subagent_jobs` |
| 子 Agent 不知道父历史 | 设计如此；在 `context` 中提供事实 |
| 子 Agent 不能委派 | 固定深度 1 |
| 子 Agent 不能写记忆/技能 | 预设排除；父 Agent 负责汇总 |

## 9. MCP

| 错误 | 处理 |
|---|---|
| `MCP_TIMEOUT` | 单请求超时；检查 server 性能或 `mcp.servers[].timeout_seconds` |
| `MCP_UNAVAILABLE` | 进程崩溃/启动失败/退出；按 250ms→30s 退避重启 |
| `APPROVAL_REQUIRED` | 无审批前端；使用 readOnly 工具或交互式会话 |
| 工具不出现 | 名称非法/超长、schema 未闭合、描述命中注入扫描、include/exclude 过滤 |
| env 缺失 | 只传安全基线 + 显式 `env` + `PWD`；不要把整个环境传给 server |

MCP server 是任意可执行程序，只运行可信 server。stderr 有界；Windows 不杀子
进程树。

## 10. Checkpoint

| 现象 | 处理 |
|---|---|
| 没有记录 | `checkpoint.enabled` 默认 false；开启后新会话生效 |
| 回滚找不到文件 | 文件被排除（`.env*`/密钥/VCS/依赖缓存）或超过 `max_file_bytes` |
| SSH 后端不可用 | checkpoint 不支持 ssh；关闭 checkpoint 或改用 local/docker |
| 开放式记录 | 崩溃遗留；需显式 `--path` 回滚 |
| 记录被裁剪 | 数量/仓库大小配额会删除最旧已关闭记录；被裁剪 session 的会话级回滚 fail-closed |
| shell 改动未记录 | 后台 terminal、MCP、脚本、手工修改不覆盖；只有前台 terminal 重扫 |
| 需要 `git` | shadow repo 依赖系统 `git` |

回滚是逐路径恢复或删除新建文件，不恢复空目录、权限位、mtime、xattr。压缩产生的
新 session 段需分别回滚。

详见 [m3-checkpoint.md](./m3-checkpoint.md)。

## 11. 执行环境

### 11.1 Docker

- 宿主必须有 `docker` CLI 和可达 daemon；
- 镜像必须已拉取；
- 容器只读根，写操作只能落在 bind mount 的 workspace 和 `/tmp` tmpfs；
- 默认 `--network=none`；需要网络时显式配置并评估风险；
- Windows 宿主拒绝 Docker 后端；
- 启动失败会 `docker rm -f` 清理；
- 强杀 docker exec 客户端不保证立即向容器内进程发信号。

### 11.2 SSH

- `ssh` 客户端必须存在；
- `known_hosts` 必须包含目标 host key；`StrictHostKeyChecking=yes`；
- 私钥路径可配置，但 Shelton 不读取私钥内容；
- `BatchMode=yes`，不能交互输入密码/口令；
- 远端 workspace 必须是绝对、已存在目录；
- 远端需要 POSIX 工具（`realpath`、`mktemp`、`stat`、`find`、`grep` 等）；
- exit 255 通常表示连接/认证/主机密钥/control socket 失败；
- 远端 workspace 与本地 prompt/记忆/技能/gateway inbox 分离；
- 不转发环境变量（`terminal.env_passthrough` 被忽略并警告）；
- 真实集成测试需 `SHELTON_SSH_TEST_*`，默认 skip。

## 12. 权限

| 现象 | 处理 |
|---|---|
| `permission denied` 读写 `.env` | `chmod 600 ~/.shelton/.env` |
| profile 目录权限过宽 | `chmod 700 ~/.shelton` |
| socket 连接失败 | 检查 `run/shelton.sock` 权限和 `serve` 是否运行 |
| 日志无法写入 | 检查 `logs/` 属主和 0700 |
| 磁盘满 | `doctor` 报告；清理旧 artifacts/backups/logs 后再启动 |
| Windows 磁盘检查 skip | 预期；Windows 无 statfs 等价检查 |

`install.sh` 会创建 0700 目录和 0600 文件；手工部署也要保持同样权限。

## 13. 备份与恢复

| 现象 | 处理 |
|---|---|
| `profile is already served` | 停止 `serve` 再备份/恢复 |
| 归档校验失败 | 重新生成；不要手工改 `manifest.json` |
| 成员不在白名单 | 归档包含不允许的路径；拒绝恢复 |
| 恢复后没有 `.env` | 设计如此；`.env` 不进入备份，需单独安全保存 |
| 恢复后旧数据不见了 | 已移到 `backups/pre-restore-<UTC>/` |
| 需要加密 | 用 `age`/`gpg` 对归档加密后再离机保存 |

## 14. 技能与 Curator

| 现象 | 处理 |
|---|---|
| Hub 下载失败 | 仅 HTTPS；GitHub codeload；检查网络/代理 |
| 私网地址被拒 | 默认 HTTP client 拒绝私网；不要在 profile 内导入内网地址 |
| `skills verify` 失败 | 文件被修改；重新安装或更新 lock |
| 技能被扫描拒绝 | 移除可疑注入/凭据内容 |
| Curator 建议不出现 | 确定性阈值（85% 容量/30 天未用/高失败率）；模型审查需 `auxiliary.curator` |
| `apply` 后想撤销 | `shelton curator rollback <id>` |

## 15. 收集诊断信息

在求助前收集（**不要包含密钥**）：

```bash
shelton version
shelton config check 2>&1
shelton doctor --json 2>&1
tail -n 200 ~/.shelton/logs/shelton.log
ls -la ~/.shelton ~/.shelton/logs ~/.shelton/run
```

发送前检查并移除：API key、Telegram token、webhook secret、SSH 私钥路径、
用户 id、聊天内容。`config.yaml` 本身可能含敏感路径和 provider 配置；`.env`
永远不要发送。
