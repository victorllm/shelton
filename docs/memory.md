# 记忆

> Shelton 使用两个明文 Markdown 文件保存长期记忆。记忆在会话开始时读取并冻结，
> 通过 system prompt 注入；写入只影响后续会话。

## 1. 文件

| 文件 | 目标 | 默认上限 | 用途 |
|---|---|---|---|
| `<home>/memories/MEMORY.md` | `memory` | 2200 rune | Agent 自己的长期笔记、项目事实、偏好 |
| `<home>/memories/USER.md` | `user` | 1375 rune | 用户画像、沟通偏好、身份信息 |

目录与文件由记忆管理器以 `0700`/`0600` 创建并原子写入。人工编辑也应保持
`0600`。

## 2. 格式

每个条目是一个独立段落，条目之间用单独一行 `§` 分隔：

```markdown
用户偏好简洁的中文回答，先给结论。
§
项目使用 Go 1.25，质量门禁是 `make check`。
§
不要自动提交 git commit，除非用户明确要求。
```

规则：

- 条目内容必须是合法 UTF-8，不能包含 NUL；
- 条目内不能出现单独的 `§` 行；
- 空文件表示没有记忆；
- 字符数按 rune 计算，包含条目之间的 `§` 行和换行；
- 手工编辑后不需要迁移数据库，下一次新会话即可读取。

system prompt 中的记忆呈现为：

```text
══════════════════════════════════════════════
MEMORY (your personal notes) [42% — 924/2,200 chars]
══════════════════════════════════════════════
...
```

## 3. `memory` 工具

父 Agent 通过 `memory` 工具读写：

| 参数 | 说明 |
|---|---|
| `target` | `memory` 或 `user` |
| `action` | `add`、`replace`、`remove` |
| `content` | `add`/`replace` 的新内容 |
| `old_text` | `replace`/`remove` 用来定位条目的唯一子串 |

行为：

- `add` 追加条目；重复内容返回 `duplicate_entry`，并返回当前状态；
- `replace`/`remove` 用 `old_text` 唯一匹配；没有匹配返回 `entry_not_found`，
  多处匹配返回 `ambiguous_match`；
- 超过上限返回 `memory_limit_exceeded`，并返回当前 entries/usage，模型可以据此
  合并或删除；
- 写入前做注入扫描和凭据扫描；命中返回 `memory_rejected`；
- 所有 mutation 返回实时 `entries` 与 `usage`。

示例对话：

```text
> 记住：这个项目用 make check 作为提交前门禁。
```

模型通常会调用：

```json
{"target":"memory","action":"add","content":"项目用 make check 作为提交前门禁。"}
```

## 4. 冻结与生效时机

- `chat`/`serve` 在构建新 prompt 快照时读取记忆；
- 同一会话内，`memory` 写入只落盘，不改变当前 system prompt；
- `--resume` 复用持久化的旧快照；
- 需要看到新记忆时使用 `/new` 或新会话；
- `memory` 工具在 cron 和 subagent 预设中被排除，避免无头任务写共享记忆。

压缩会创建新的 session segment，并重新构建 prompt 快照；此时会读取最新记忆。
旧 segment 的快照仍保留用于审计。

## 5. 安全

记忆是明文存储，且可能进入 prompt 快照（SQLite 明文）。因此：

- 不要写入 API key、token、私钥、密码；
- 注入扫描只拦截明显模式和常见凭据格式，不能替代人工判断；
- `security.scan_memory` 目前始终开启；
- 记忆内容视为不可信数据，不会作为 system prompt 指令拼接；
- 备份归档包含 `memories/`，离机保存前应加密。

## 6. 容量管理

查看当前使用量：

```bash
shelton curator status
```

超过上限时：

1. 合并重复/过时条目；
2. 删除不再需要的细节；
3. 把长内容放到项目文档或技能，而不是记忆；
4. 用 `memory replace` 原地压缩，而不是不断 `add`。

Curator 会在记忆达到 85% 容量时给出确定性建议。`memory.auto_curate: true` 只自动
应用 ≤500 rune 的 `memory_add`，其他建议仍需人工确认。

## 7. Curator

```bash
shelton curator status
shelton curator review                 # 确定性检查
shelton curator review --session <id>  # 配置 auxiliary.curator 后追加模型审查
shelton curator suggestions
shelton curator apply cur_<id>
shelton curator dismiss cur_<id>
shelton curator rollback cur_<id>
shelton curator audit --limit 20
```

- 状态与审计在 `<home>/curator/`；
- 建议默认 pending，不自动应用；
- apply 前保存完整记忆快照，rollback 通过 `memory.Manager.Restore` 恢复；
- 模型审查只读最近 40 条消息，单条 2000 / 总计 30k rune；
- 技能建议只供人工处理，不会自动改技能。

详见 [m3-curator.md](./m3-curator.md)。

## 8. 常见错误

| 错误码 | 含义 | 处理 |
|---|---|---|
| `invalid_target` | target 不是 memory/user | 使用正确 target |
| `invalid_content` | 空内容、非法 UTF-8、NUL 或单独 `§` 行 | 修正内容 |
| `duplicate_entry` | 条目已存在 | 用 `replace` 更新 |
| `entry_not_found` | `old_text` 无匹配 | 换一个唯一子串 |
| `ambiguous_match` | `old_text` 匹配多处 | 提供更长、更唯一的子串 |
| `memory_limit_exceeded` | 超过 rune 上限 | 合并/删除条目 |
| `memory_rejected` | 命中注入/凭据扫描 | 移除敏感或可疑内容 |
| `memory_io_error` | 文件读写失败 | 检查权限、磁盘和锁 |

## 9. 手工恢复

记忆文件是普通 Markdown。误删后可以从备份恢复：

```bash
# 备份归档包含 memories/
shelton restore --from <archive> --yes
```

或直接编辑：

```bash
chmod 600 ~/.shelton/memories/MEMORY.md
$EDITOR ~/.shelton/memories/MEMORY.md
```

手工编辑不会自动重建当前会话的 prompt；新会话生效。
