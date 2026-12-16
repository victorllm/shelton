# 安全治理与数据主权

> 状态：当前治理文档（自 v1.9/M13 引入；当前版本 v1.33.0，schema v8）。
> 初始版本 P0 不新增表/列；后续迁移以数据库 migration 为准。

## 1. 审批策略

```yaml
approvals:
  mode: manual
  policy:
    - name: allow-git-status
      tool: terminal
      command_prefix: "git status"
      action: allow
    - name: deny-shelton-cwd
      tool: terminal
      cwd_prefix: "/home/me/.shelton"
      action: deny
    - name: require-mcp-write
      tool: "mcp__*"
      action: require
```

匹配顺序：硬黑名单 → 任一 `deny` → 任一 `require` → 任一 `allow` → 既有
mode/allowlist/headless 逻辑。

- `tool` 必填，支持精确名或 `path.Match` glob；
- `command_prefix`/`command_glob` 二选一，可省略；`cwd_prefix` 必须绝对；
- `allow` 不能放行硬黑名单；`deny` 对安全命令也生效；
- `require` 强制审批；headless/`off` 无法提示时 fail-closed；
- 策略只使用可见的命令/tool 信息；文件路径仍由 `PathGuard` 负责。

## 2. 审计查询

```bash
shelton audit query --session <id> --tool terminal --status error --json
shelton audit query --since 2026-12-01 --until 2026-12-08 --export audit.jsonl
```

Local API：`GET /local/audit?session=&tool=&status=&decision=&since=&until=&limit=`。

只返回已脱敏工具审计和使用审批摘要，不返回 prompt、回复或参数原文；JSONL
仍是事实源，DB 查询是索引视图。

## 3. 加密备份

```bash
shelton backup keygen --out ~/.shelton/backup-identity.txt
shelton backup --encrypt-to age1... --out profile.tar.gz.age
shelton restore --from profile.tar.gz.age --identity ~/.shelton/backup-identity.txt --yes
```

- 使用 age X25519；identity 文件必须 `0600`，不得提交或共享；
- `--encrypt-to` 可传 `age1...` 或 recipient 文件；
- 未加密备份仍可用；加密归档在 restore 时自动识别；
- 密钥错误/篡改/缺少 identity 会 fail-closed。

## 4. doctor

`doctor` 的 `security` 检查显示审批模式、policy 规则数、cron 模式和审计
保留天数；`approvals.mode=off` 会 warn。它不读取或输出密钥、prompt 或正文。

## 5. P1 状态

- **session 级授权**：已持久化到 `<home>/run/approval-session-grants.json`
  （只存 session id 与 grant hash，0600；不进入备份）。`always` 命令授权和
  tool 授权仍只在进程内；重启未决审批标记 interrupted，不自动批准。
- **数据导出**：`shelton session export <id|key> --out DIR` 导出
  `session.json`、消息与引用的附件；profile 擦除尚未实现。
- **附件敏感内容扫描**：文本/PDF 提取文本的敏感 finding 扫描待后续。
