# v1.10 发布说明：可观测性与自动化收尾

> 状态：已发布（2026-12-08；tag `v1.10.0` → `a700538`，Release run
> `47999265774`；GitHub Release 7 资产与 GHCR `v1.10.0`/`latest`）。零迁移，
> schema 保持 v6。

## 亮点

- **队列可观测**：Dashboard 会话列表/详情显示 queued、running、interrupted
  与最老等待；doctor 输出队列年龄；不暴露消息正文。
- **子 Agent 预算树**：父 conversation 与委派子 Agent 共享 token/cost 预算；
  usage 聚合按 `sessions.parent_session_id` 递归；独立 cron 不受影响。
- **附件敏感内容扫描**：文本与 PDF 提取文本用现有 security 扫描；只把
  finding 类型写入附件 sidecar，审计只记录计数，不阻断、不修改内容。
- **低基数指标**：`/local/metrics` 新增 turn/provider/tool/queue/cron duration
  histogram；固定 bucket、固定标签，不包含 session、命令或正文。
- **长稳门禁**：新增 `make m14-gate`，覆盖组件、真实 serve demo 与 15s soak；
  72h 仍通过 `SOAK_DURATION=72h make soak` 人工执行。

## 兼容与升级

- 零迁移，schema v6；v1.9 数据可直接升级。
- 新增指标只增不减，重启后清零；不影响现有指标分组。
- 历史 v1.1–v1.6 interop 在 schema v6 下会明确 SKIPPED（旧二进制无法读取）。

## 已知限制

- 附件扫描只覆盖文本与 PDF 提取文本；图片/二进制不扫描。
- queue wait histogram 只统计本进程内新入队的消息；恢复队列的历史等待不补记。
- turn/provider/tool histogram 目前接入 Runtime、cron 与 subagent；standalone
  chat 无 scrape surface。
- P1：`approvals.persist_always` 默认关闭；开启后 shell always 授权以哈希
  +TTL 持久化，tool always 仍进程内；`shelton approvals revoke` 撤销。
- P1：`shelton profile export` 可读导出且排除 `.env`/run/日志/密钥；
  `shelton profile erase` 默认 dry-run，真实擦除要求备份、`--yes` 与
  `--confirm erase`，保留 config/.env/backups。
