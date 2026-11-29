# M2-05 Cron 使用与验收

M2-05 实现 `design.md` §14 的本地定时任务：任务定义存 SQLite，常驻 `shelton serve` 内每秒调度；Agent 任务在独立 cron 会话中运行（无共享历史），脚本任务跳过模型直接执行；结果写入 run 历史，并可投递到 Telegram/Webhook。

## 1. 配置

```yaml
cron:
  enabled: true
  max_parallel_jobs: 2
  default_timeout_seconds: 1800
  catch_up_grace_seconds: 3600

approvals:
  cron_mode: deny          # deny 或 allow_safe
  command_allowlist: []    # allow_safe 时自动放行的精确命令
```

- `cron.enabled` 默认 `true`；只有 `shelton serve` 会启动调度器。standalone `chat` 可以管理任务，但不会执行它们。
- `max_parallel_jobs` 是全局并发上限；同一任务自身永不并发（见 §4 重叠）。
- job 超时默认 30 分钟；超时由调度器上下文取消，结果记为 `timeout`。
- `catch_up_grace_seconds` 默认 1 小时。进程启动或 tick 延迟后，只有 `next_run_at` 落在 grace 内的任务才补跑一次；更早的记 `missed`，不连续补跑。
- 无头审批：`deny` 拒绝所有需要审批的命令；`allow_safe` 额外允许 `command_allowlist` 中的精确命令。安全命令始终允许，硬黑名单始终优先且不可绕过。cron 运行没有审批前端，因此这里 fail-closed。

## 2. 调度格式

| kind | 示例 | 说明 |
|---|---|---|
| `cron` | `0 9 * * 1-5` | 五段（分 时 日 月 周），支持 `*`、列表、范围、步长、月份/星期英文缩写；周 7 归一到 0；日与周同时受限时按 Vixie 的 OR 语义 |
| `every` | `every 2h`、`every 90s` | 固定间隔；最小 1 分钟，最大 365 天 |
| `every ... at` | `every 1d at 09:00` | 每天固定时间；下一次严格晚于当前时间 |
| `at` | `2026-12-01T09:00:00+08:00` | RFC3339 一次性任务；活动任务必须指向未来 |

`timezone` 接受 IANA 名称，缺省为进程本地时区。所有时间在存储与 API 输出中使用 UTC；`shelton cron` 显示 UTC RFC3339。

## 3. CLI

```bash
shelton cron list
shelton cron show <job>
shelton cron add <name> --schedule-kind every --schedule "every 2h" --prompt "summarize the day"
shelton cron add <name> --schedule-kind cron --schedule "0 9 * * 1-5" --prompt-file task.txt --skill report
shelton cron add watchdog --schedule-kind every --schedule "every 5m" --script "df -h | tail -1"
shelton cron pause <job>
shelton cron resume <job>
shelton cron run <job>
shelton cron runs <job> --limit 20
shelton cron delete <job>
```

`<job>` 可以是任务 ID 或唯一名称。flag 可放在操作数前后。

`add` 的 flag：

| flag | 说明 |
|---|---|
| `--schedule-kind`, `--schedule` | 必填；见 §2 |
| `--timezone` | IANA 时区 |
| `--prompt`, `--prompt-file` | Agent 模式任务；二者互斥，文件上限 1 MiB |
| `--script`, `--script-file` | 脚本模式；与 prompt 模式互斥，文件上限 1 MiB |
| `--skill` | 可重复；按顺序把技能正文注入 cron 会话 |
| `--workdir` | 已存在的绝对目录；缺省为 `agent.workspace` |
| `--deliver-platform`, `--deliver-chat`, `--deliver-thread` | 可选投递目标；`telegram` 或 `webhook` |
| `--paused` | 创建后暂停；暂停的一次性任务允许过去时间 |

CLI 直接打开 profile 数据库并持有 profile 锁，因此**必须先停止 `shelton serve`**（或在运行中的运行时里使用 agent 的 `cronjob` 工具）。停止期间新增的任务会在下一次 `shelton serve` 启动时参与调度。

`run` 把 `next_run_at` 设为当前时间，任务在下一次调度 tick 执行；若任务原本是暂停状态，`run` 会**取消暂停**（之后按正常计划继续运行），需要保持暂停时请在运行结束后再次 `pause`。

## 4. 调度语义

- 引擎每秒 tick，查询 `next_run_at <= now` 且未暂停的任务。
- 每次触发通过一条原子 `UPDATE ... WHERE id=? AND paused=0 AND next_run_at=?` 抢占：只有更新成功的 tick 才插入 `cron_runs`，并把 `next_run_at` 推进到下一次。重复 tick、并发进程或旧快照不会重复执行。
- 同一 job 仍有 `running` 记录时，本次记 `skipped_overlap`，不堆积执行。
- 全局运行数达到 `max_parallel_jobs` 时，剩余到期任务留到后续 tick。
- 超出 grace 的到期任务记 `missed`（错误说明延迟量），并直接推进到下一次。
- 一次性任务触发前 `next_run_at` 被置空；之后不会再运行。
- 失败不会自动重试（避免重复副作用），错误写入 run 与 job 的 `last_status`/`last_error`。

## 5. 执行

### 5.1 Agent 模式

1. 校验 workdir，固定为本次运行的 workspace 根。
2. 创建新的 `conversation(kind=cron)` 与 `session(source=cron)`，不继承任何会话历史。
3. 若配置了 skills，按顺序读取正文，包装为“procedural guidance”后放在 user 消息中，再附 `Task:\n<prompt>`；system prompt 不变。
4. 为该次运行创建工具集：`terminal`、`process`、文件工具与技能读取；`cronjob` 与 `memory` 由 `cron` 预设排除，防止递归创建任务或写共享记忆。
5. 调用 `AgentRunner`，取最终 assistant 文本作为 run output。
6. 写入 `cron_runs`、更新 job 结果；有 delivery 时投递。

cron 会话的 session 会保留在 SQLite 中，可用 `--resume` 或消息检索查看。

### 5.2 脚本模式

`script` 非空时完全跳过模型：在 job workdir 中通过 local 环境执行脚本，stdout 作为 output，stderr/退出码写入错误。脚本受与 terminal 相同的输出上限约束；job 超时通过上下文取消整个进程组。

脚本只能由用户在 CLI 创建（agent 的 `cronjob` 工具不接受 `script`），这是设计 §14.4 的显式操作要求。

### 5.3 投递

配置 delivery 后，成功输出直接投递；失败时投递输出加错误摘要。没有 delivery 时结果只留在 `cron_runs`。未启用对应 gateway 时投递被跳过并记录警告，不影响 run 状态。

## 6. Agent 工具

`cronjob`（toolset `agent`）支持：

| action | 参数 | 说明 |
|---|---|---|
| `create` | `name`, `schedule_kind`, `schedule_expr`, `timezone`, `prompt`, `skills`, `delivery` | 创建 prompt 任务；不接受 `script`/`workdir` |
| `list` | — | 列出任务 |
| `show` | `job` | 查看任务 |
| `pause` / `resume` / `run` / `delete` | `job` | 管理任务；delete 保留 run 历史 |
| `runs` | `job`, `limit` | 最近 run；默认 10，最大 100 |

返回 JSON 包含 UTC RFC3339 时间；script 任务只显示 `"script": true`，不返回脚本正文。错误使用稳定代码：`CRON_INVALID_ARGUMENTS`、`CRON_JOB_NOT_FOUND`、`CRON_JOB_EXISTS`、`CRON_IO_ERROR`；schedule 语法错误归入 `CRON_INVALID_ARGUMENTS`。

## 7. 启动恢复

`shelton serve` 启动时复用 `Store.Recover`：

- 把上次进程遗留的 `running` run 改成 `interrupted`，写入结束时间与错误；
- 调度器启动时清理暂停任务的 `next_run_at`，为缺少 `next_run_at` 的活动循环任务重算下一次；
- 被抢占过的一次性任务保持无 next，**不会**因为崩溃而重跑，避免重复副作用；
- 仍处于 due 窗口的任务由第一次 tick 按 grace 规则补跑或记 `missed`。

## 8. 验收与测试

```bash
go test ./internal/cron
go test ./internal/store/sqlite
go test ./internal/tool/builtin/cronjob
go test ./internal/approval
go test ./internal/app -run Cron
go test ./cmd/shelton -run Cron
go test -race ./internal/cron ./internal/app ./internal/store/sqlite
make check
```

覆盖：五段/步长/名称/时区/DOM-DOW OR/闰日/一次性边界；原子抢占、重叠跳过、全局并发、超时、grace 补跑与 missed、输出截断、投递、启动恢复；service 校验与 CRUD；store 迁移/CRUD/claim/finish/恢复；headless 审批；cronjob 工具 schema/错误映射/隐藏脚本；脚本执行/workdir/失败；Agent 会话、skills 注入、工具排除；真实 `startCron` 脚本运行与投递；CLI 全生命周期。

## 9. 已知限制

- **默认回原会话未实现**：`design.md` §14.1 的 `delivery` “默认回原会话”需要记录任务创建来源，当前 schema 与工具调用都没有该信息。v1 中未显式配置 delivery 的任务只写 run 历史；后续需要新增 origin 字段并由工具/CLI 填充。
- 失败重试未实现：当前不自动重试；`design.md` §14.3 的“可配置最多 1 次重试”留待后续。
- `run` 会取消暂停，见 §3。
- CLI 管理与 `shelton serve` 不能并发（profile 锁）；运行中请用 `cronjob` 工具或 `attach`。
- Webhook/Telegram 投递要求对应 gateway 在启动时已配置；cron 启动顺序在 gateway 之后。
- 一次性任务完成后保持 active 且 `next_run_at` 为空，不会自动进入 `paused` 状态。
- 未实现跨 profile 调度、事件触发（webhook → job）与脚本模式的自然语言创建。
