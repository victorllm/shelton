# v1.9 发布说明：安全治理与数据主权

> 状态：已发布（2026-12-08；tag `v1.9.0` → `c91ca1c`，Release run
> `47950928486`；GitHub Release 7 资产与 GHCR `v1.9.0`/`latest`）。P0 零迁移，
> schema 仍为 v6。

## 亮点

- **审批策略**：配置化 tool、command prefix/glob、cwd allow/deny/require；
  硬黑名单优先，deny > require > allow；headless/off 下 require fail-closed。
- **审计查询**：`shelton audit query`、`GET /local/audit`，按 session/tool/
  status/decision/time 过滤，支持 JSON/JSONL 导出；只返回脱敏字段。
- **加密备份**：age X25519，`backup keygen`、`backup --encrypt-to`、
  `restore --identity`；整个 tar.gz 加密，identity 文件 0600。
- **安全诊断**：`doctor security` 显示审批模式、policy 数量、cron 模式与审计
  保留期，不输出密钥或正文。
- **P1**：session 级授权以哈希文件持久化；`shelton session export` 导出会话
  metadata、消息与引用附件（profile 擦除与附件敏感内容扫描待后续）。

## 配置

```yaml
approvals:
  policy:
    - name: allow-git-status
      tool: terminal
      command_prefix: "git status"
      action: allow
    - name: require-mcp-write
      tool: "mcp__*"
      action: require
```

详见 [security-governance.md](./security-governance.md)。

## 升级与回滚

- P0 不改变 schema（仍 v6）；v1.8 profile 可直接升级。
- 加密备份是可选功能；未加密备份与现有 restore 保持兼容。
- 策略规则新增于 v1.9；回滚 v1.8 前删除 `approvals.policy`。age 加密归档
  必须用支持 age 的 v1.9+ 恢复；identity 丢失不可恢复。

## 已知限制

- age 只加密备份，不加密本地 SQLite/附件。
- 策略只使用 tool/command/cwd 可见信息；文件路径仍由 PathGuard 负责。
- session 级授权已持久化（哈希，run/ 文件）；always/tool 授权仍为进程内。
- `session export` 已实现；profile 擦除与附件敏感内容扫描尚未实现。
- 真实 age 密钥轮换、云存储与 72h soak 需发布前手工验收。

## 验证

- `make check`（fmt/vet/test/全量 `-race`/build）。
- `make m13-gate`：策略矩阵、审计查询、age 加密备份/恢复、doctor security。
- 15s soak、Markdown 链接/围栏检查。
