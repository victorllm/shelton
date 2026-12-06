# M3-07 Memory / Skill Curator

本文件说明技能使用统计、记忆/技能审查、建议生命周期、回滚与审计、`shelton curator` CLI 和运行时常驻审查。

Curator 是**建议者**，不是自动编辑器：默认只生成 `pending` 建议，用户确认后才修改记忆；自动应用仅在 `memory.auto_curate: true` 时启用，且只覆盖低风险的新增条目。

## 1. 状态目录

```text
$SHELTON_HOME/curator/
├── usage.json        # 技能使用统计（按技能名）
├── suggestions.json  # 建议及其状态、回滚快照
├── audit.jsonl       # append-only JSONL 审计
└── state.lock        # 进程间文件锁（flock/独占句柄）
```

目录 `0700`，文件 `0600`；写入采用临时文件 + `fsync` + `rename`，损坏的 JSON 返回 `store` 类型化错误而不是被静默覆盖。选择文件而非新 SQLite 表是有意为之：不改变既有 session/message schema，`serve` 运行时 CLI 仍可通过文件锁安全读写。

## 2. 技能使用统计

`internal/skill.Manager` 新增可选 `UsageSink` 接口：

```go
type UsageSink interface {
    RecordSkillUse(name string, success bool, tokens int)
}
```

- `View` / `skill_view`：成功记录实际技能名与 `ctxmgr` 估算的正文 token；失败记录请求名与 0 token。
- `Command` / `/<skill>` 与 bundle：成功按使用到的技能均分估算 token（余数给第一个），bundle 中缺失的技能不记录；失败记录第一个请求名。
- sink 在技能管理器锁外调用；`internal/curator.Recorder` 只在内存中累加，避免每轮对话写盘。
- 持久化时机：`serve` 关闭时 `FlushUsage`、`curator review` 开始时、`chat` 退出时（3 秒超时）。写入失败只告警，不影响对话。

`SkillStat` 保存 `Loads`、`Failures`、`Tokens`、`LastUsedAt`，上限 500 个技能，按名称排序持久化；`FailureRate()` 与 `AverageTokens()` 为派生值。

## 3. 审查触发

| 触发 | 行为 |
|---|---|
| `shelton curator review [--session ID]` | 总是运行确定性检查；配置 `auxiliary.curator` 且指定 session 时追加一次模型审查 |
| `shelton serve` 空闲 | 成功的 turn 结束后重置 2 分钟防抖计时器；到期后用最后一个活跃 session 运行一次审查（最长 2 分钟） |
| 测试/嵌入 | `curator.Service.Review(ctx, sessionID)` |

运行时空闲审查不阻塞 turn：只有 `turn.finished` 且无错误时刷新计时器；会话错误会继续等待下一次成功 turn，不会清空已记录的 session。`Runtime.Close` 取消并等待审查 goroutine，再 flush 使用统计。

### 3.1 确定性检查

| 检查 | 条件 | 建议 |
|---|---|---|
| 记忆容量 | `MEMORY.md` 或 `USER.md` 使用率 ≥ 85% | `memory_usage`（仅提示，不能 apply） |
| 技能过期 | 本地、非只读技能超过 30 天未使用（`StaleAfter`） | `skill_stale`（仅提示） |
| 技能失败率 | `Loads >= 4` 且 `Failures*2 >= Loads` | `skill_stale`，原因写明失败率 |

外部目录与 `official/` 只读技能、从未使用过的技能不产生过期建议；过期建议每次审查最多 20 条。

### 3.2 可选模型审查

配置：

```yaml
auxiliary:
  curator:
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
```

- 只读取该 session 最近 40 条消息，每条截断 2000 rune、总计 30k rune；tool 参数与结果不进入 payload。
- 系统 prompt 明确对话内容是**不可信数据**，模型只能输出 JSON 数组，kind 仅限 `memory_add` / `memory_replace` / `memory_remove`，最多 8 条。
- 输出逐条校验：目标只能是 `memory`/`user`；`memory_remove`/`memory_replace` 的 `entry` 必须与现有条目**完全一致**；重复项、超长文本、`security.ScanMemory` 命中（注入/凭据/隐藏字符）的建议被丢弃。
- 模型调用失败不使审查失败：`ReviewResult.ModelError` 记录脱敏摘要，`review.model_failed` 写入审计，确定性建议仍然生成。
- 运行时审查必须已有成功 turn 的 session id；没有历史时只做确定性检查。

## 4. 建议类型与生命周期

| Kind | 字段 | 可 apply | 说明 |
|---|---|---|---|
| `memory_add` | `entry` | 是 | 新增一条记忆 |
| `memory_replace` | `entry` + `new_entry` | 是 | 替换唯一匹配的现有条目 |
| `memory_remove` | `entry` | 是 | 删除唯一匹配的现有条目 |
| `memory_usage` | — | 否 | 容量提示 |
| `skill_stale` | `skill` | 否 | 过期/高失败技能提示 |

状态：`pending` → `applied` / `dismissed`；`applied` → `rolled_back`。

- 每条建议有 `cur_<16 hex>` ID、`Source`（`deterministic` / `model`）、`Reason`、`CreatedAt`/`UpdatedAt`。
- 相同 fingerprint 的 pending 建议不会重复创建；同一记忆文件/技能最多 3 条 pending；总列表上限 200，pending 永不裁剪，超出时丢弃最旧的已解决建议。
- `ReviewResult.Suggestions` 只包含本次新增的建议；已存在的 pending 不会重复报告。

## 5. 应用、忽略与回滚

`apply <id>`：

1. 仅接受 `pending` 的记忆类建议；`memory_usage`/`skill_stale` 返回 `INVALID_INPUT`。
2. 读取目标记忆文件的完整 entries 作为快照，再调用 `memory.Manager.Add/Replace/Remove`（去重、唯一子串、rune 上限等规则不变）。
3. 成功后把 `Status=applied`、`AppliedAt` 与 `PreviousEntries` 一次写入 suggestions.json；写入失败会恢复刚修改的记忆，避免不可追踪的变更。
4. 写入 `suggestion.applied` 审计；失败写 `suggestion.apply_failed`。

`rollback <id>`：

- 仅接受 `applied` 且保存过快照的建议；用 `memory.Manager.Restore` 原样恢复条目顺序，包括“应用前是空文件”的情况。
- 恢复成功后状态改为 `rolled_back`；回滚不删除审计和旧快照。
- 冲突（状态已变化、目标无效）返回 `CONFLICT`，不触碰记忆。

`dismiss <id>`：pending → `dismissed`，不修改记忆。

## 6. 自动应用边界

`memory.auto_curate: true` 时，审查新增的建议中只有同时满足以下条件的才会立即应用：

- `Kind == memory_add`；
- `entry` ≤ 500 rune；
- 通过常规去重与容量校验。

不会自动 `replace`/`remove` 任何用户内容，也不会自动处理技能建议；任何自动应用都会记录 `AutoApplied=true`、快照与 `suggestion.applied`（`auto=true`）审计，仍可 `rollback`。应用失败只写 `suggestion.apply_failed` 并保持 pending，不影响同批其他建议。

## 7. 审计

`audit.jsonl` 每行一个 JSON 对象：

```json
{"time":"2026-12-02T10:00:00Z","event":"suggestion.applied","suggestion_id":"cur_...","kind":"memory_add","target":"memory","source":"model","detail":"..."}
```

事件：`suggestion.created`、`suggestion.applied`、`suggestion.apply_failed`、`suggestion.dismissed`、`suggestion.rolled_back`、`review.completed`、`review.model_failed`。`detail` 经过单行化与 500 rune 截断；审计写失败只告警（best-effort），不阻断记忆操作。`curator audit --limit N` 只读取文件尾部 8 MiB 内最新的 N 条（默认 50，最大 500）。

## 8. CLI

```bash
shelton curator status [--json]
shelton curator suggestions [--all] [--json]
shelton curator review [--session ID] [--json]
shelton curator apply <id>
shelton curator dismiss <id>
shelton curator rollback <id>
shelton curator audit [--limit N] [--json]
```

- 通用 flags：`--home`、`--profile`、`--config`；`--json` 用于 status/suggestions/review/audit。
- 退出码：`0` 成功，`1` 运行/存储/模型配置错误，`2` 参数错误；`review` 中模型失败仍返回 0，并在 `ReviewResult.ModelError`/stderr 提示。
- `status` 显示 MEMORY.md/USER.md 容量、技能统计、建议计数；`suggestions` 显示 DETAIL（新增/替换/删除的条目或 `old -> new`）。
- CLI 不获取 profile 锁：suggestions/audit 是普通文件；`review --session` 在需要 transcript 时才以只读 WAL 打开 SQLite，因此 `serve` 运行期间也可用。
- `auxiliary.curator` 配置无法解析时不阻止其他命令，`review` 打印 warning 并退回确定性检查。

## 9. 配置

```yaml
memory:
  auto_curate: false   # 仅自动应用 <=500 rune 的 memory_add

auxiliary:
  curator:             # 可选；未配置则只做确定性检查
    provider: openrouter
    model: openrouter/deepseek/deepseek-chat
```

## 10. 限制

- 技能使用统计只覆盖 `skill_view` 工具、`/<skill>` 与 bundle 加载；子 Agent 与 cron 使用各自技能管理器时不会写入父运行时的用量文件。
- 过期判断基于本地技能且要求历史用量；新安装、从未加载的技能不会被标记。
- 模型审查每次只读最近 40 条消息，且只有 `--session`（CLI）或最近成功 turn（运行时）触发；不做跨会话聚类。
- 建议只修改 `MEMORY.md`/`USER.md`，不会编辑 `SKILL.md`；技能建议仅供人工处理。
- 审计 JSONL 按天分文件并按窗口清理；`audit` 只读尾部 8 MiB。
- 文件锁按 curator 目录跨进程互斥；手动编辑 `usage.json`/`suggestions.json` 可能被后续写入覆盖。
