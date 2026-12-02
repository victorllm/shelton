# M3-08 Checkpoint / Rollback

本文件说明工作区 shadow git 快照、文件/终端写操作的自动检查点、会话级与文件级回滚、配额、审计和 `shelton checkpoint` CLI。

Checkpoint 是**写前保险**：`write_file`、`patch` 和前台 `terminal` 在修改工作区之前先记录当前树；操作完成后记录实际改动的路径。回滚只恢复这些路径，不使用 `git checkout`，也不触碰工作区自己的 `.git`。

## 1. 启用与配置

```yaml
checkpoint:
  enabled: false          # 默认关闭
  max_file_bytes: 8388608 # 8 MiB；更大的文件跳过且永不成为回滚目标
  max_repo_bytes: 536870912 # 512 MiB 软配额
  max_checkpoints: 200    # 1-500
  exclude: []             # 额外的 workspace 相对 glob，例如 "fixtures/*.bin"
```

约束与默认值：

- `checkpoint.enabled` 默认 `false`；启用后第一次写操作会初始化 shadow 仓库。
- `max_file_bytes`、`max_repo_bytes` 必须为正，且单文件上限不得超过仓库上限。
- `max_checkpoints` 限制为 1..500。
- `exclude` 最多 100 条：去空白后非空、无 NUL/换行、不超过 256 rune、无重复、必须是 workspace 相对路径（拒绝绝对路径与 `..`）且为合法 `path.Match` 模式。
- 与 `terminal.backend: ssh` 互斥：SSH 工作区在远端，宿主 shadow 仓库无法覆盖，配置校验直接报错。
- 未安装 `git` 时启用不会在启动阶段失败；第一次 `Begin` 返回 `checkpoint failed: git executable ... not found`，写操作 fail-closed。

## 2. 状态目录

```text
$SHELTON_HOME/checkpoints/<workspace-key>/
├── repo.git/      # bare shadow 仓库
├── state.json     # 保留的 checkpoint 元数据（原子写）
├── audit.jsonl    # append-only JSONL 审计
└── state.lock     # 跨进程写锁（flock/Windows 独占句柄/O_EXCL）
```

- `workspace-key` 是 workspace 绝对路径规范化（`Clean` → `Abs` → `EvalSymlinks`）后的 SHA-256 前 8 字节十六进制；等价路径共享同一仓库，不同 workspace 完全隔离。
- 目录 `0700`，`state.json`/`audit.jsonl`/锁文件 `0600`。
- shadow 仓库位于工作区之外，扫描时显式跳过；`GIT_CONFIG_GLOBAL` 指向状态目录内的空配置，`GIT_CONFIG_NOSYSTEM=1`、`GIT_ATTR_NOSYSTEM=1`，不继承宿主 git hooks/attributes/签名配置。
- 使用 root commit + `refs/checkpoints/<commit>`，不产生工作区 `.git` 变更，也不需要提交历史。

## 3. 快照生命周期

```text
Begin   → 扫描工作区 → hash-object/update-index → write-tree → commit-tree
        → 写 ref → state.json 追加 Open 记录
Finish  → 文件工具用调用方路径；terminal 重新扫描并 diff
        → state.json 记录 Paths、Open=false
Abort   → Finish(paths=[])
```

- `Begin` 在受保护操作**之前**执行；扫描或 git 失败时操作不会发生。
- `write_file` 在 `WriteFile` 前 `Begin`，写入失败 `Abort`，成功后 `Finish` 记录目标路径。
- `patch` 仅在真正发生替换时创建 checkpoint；未匹配/无变化不会产生记录。
- 前台 `terminal` 在命令前 `Begin`，命令后重新扫描工作区并对前后 tree 做 `git diff-tree --name-only -z --no-renames`，因此 shell 的任意文件修改、创建、删除都能被发现。
- 后台 `terminal`（`background: true`）的进程生命周期超出本次调用，**不在 checkpoint 覆盖范围内**。
- checkpoint 在审批之后、实际执行之前创建；审批拒绝或超时不会产生快照。
- 快照失败一律 fail-closed：文件不写、命令不执行。

## 4. 记录内容与排除

快照记录普通文件与符号链接；目录、设备、FIFO 等非普通文件不记录，空目录不会恢复。文件模式只区分可执行位（`100644`/`100755`）；符号链接保存目标路径（`120000`）。

内置排除始终生效，无法通过配置关闭：

| 类别 | 示例 |
|---|---|
| 密钥/凭据文件 | `.env`、`.env.*`、`.envrc`、`.netrc`、`.npmrc`、`.pypirc`、`.pgpass`、`.git-credentials`、`known_hosts`、`authorized_keys`、`id_rsa*` 等 |
| 密钥/证书后缀 | `.pem`、`.key`、`.p12`、`.pfx`、`.jks`、`.keystore`、`.kdbx`、`.ovpn` |
| VCS/Agent 状态 | `.git`、`.hg`、`.svn`、`.shelton` |
| SSH/GPG | `.ssh`、`.gnupg` |
| 依赖/构建/缓存 | `node_modules`、`vendor`、`dist`、`build`、`target`、`.venv`、`__pycache__`、`.cache`、`.pytest_cache`、`.mypy_cache`、`.tox` |
| 敏感目录 | `secrets`、`credentials` |
| 原子写临时文件 | `.shelton-*` |

其他边界：

- 单文件超过 `max_file_bytes` 时跳过，并记住该路径；即使调用方把它作为改动路径上报，也不会写入 `Paths`，避免回滚时误删未备份的大文件。
- 单次快照最多 50,000 个候选文件；候选总字节数超过 `max_repo_bytes` 时 `Begin` 返回 `TOOL_ERROR`。
- 用户 `exclude` 对目录模式支持尾部 `/`；匹配目录时整棵子树被跳过。
- `.env` 类文件不进入 shadow 仓库，因此既不能被回滚覆盖，也不能被回滚删除。

## 5. 回滚语义

| 操作 | 行为 |
|---|---|
| `checkpoint rollback <id>` | 恢复该 checkpoint 记录的 `Paths`：快照中存在则写回，不存在（操作新建的文件）则删除。 |
| `checkpoint rollback <id> --path P` | 只恢复指定 workspace 相对路径；可重复。 |
| `checkpoint rollback-session <session>` | 取该 session 最早的 checkpoint，恢复该 session 所有已完成 checkpoint 触碰过的路径；会话开始时不存在、后来新建的文件会被删除。 |
| `rollback-session --path P` | 只恢复 session 路径集合中匹配 `P` 的项。 |

开放式 checkpoint（`Open=true`，例如进程崩溃或上下文取消导致 `Finish` 未完成）没有可信的 `Paths`：

- 直接 `rollback <id>` 拒绝并返回 `CONFLICT`；
- 必须显式提供 `--path`；
- `rollback-session` 会跳过开放式记录、汇总其余已完成记录，并在结果中标记 `Incomplete=true`（CLI 打印 warning）。

恢复规则：

- 路径必须是 workspace 相对路径；绝对路径、`..` 逃逸、被排除/敏感的路径在 `--path` 中会直接报错，不会被静默忽略。
- 逐级解析父目录符号链接，任何指向 workspace 外的链接都拒绝。
- 目标是目录时拒绝替换；删除只允许普通文件与符号链接。
- 恢复符号链接时拒绝绝对目标与逃逸目标。
- 写入使用同目录临时文件 + `chmod` + `fsync` + `rename`；已有普通文件的权限位会被保留（至少应用快照的可执行位）。
- 单个 blob 上限 64 MiB；单次回滚最多 5,000 个路径。
- 部分路径失败不会中止其余路径；失败写入 `RestoreResult.Errors`、审计 `checkpoint.rollback_failed`，CLI 退出码 1。

## 6. 配额与清理

- `max_checkpoints`：超过后从最旧的**已关闭** checkpoint 开始删除；开放式记录永不自动删除。
- `max_repo_bytes`：用 `git count-objects -v` 的 `size + size-pack` 估算；超限时按已关闭记录数的一半批量删除最旧记录（尽量保留最新一条），然后 `git gc --prune=now`。
- 先写 `state.json` 再删 ref：崩溃最多留下无引用的对象（之后 gc 回收），不会出现索引指向已删除对象。
- 只有开放式记录且超过容量时只记录 warning，不阻断写操作。
- checkpoint 清理会记录失去历史的 session；该 session 之后的 `rollback-session` 直接返回 `CONFLICT`（而不是用不完整的记录恢复到错误状态）。如果该 session 的所有记录都被清理，则返回 `NOT_FOUND`。此时应使用文件级 `rollback`。

## 7. 审计

`<state>/audit.jsonl` 记录以下事件（JSONL，单条 Detail 去控制字符并截至 500 rune）：

| 事件 | 触发 |
|---|---|
| `checkpoint.created` | `Begin` 成功 |
| `checkpoint.completed` | `Finish` 成功，含路径数 |
| `checkpoint.failed` | `Finish` 记录路径失败 |
| `checkpoint.rolled_back` | 文件级或会话级回滚成功 |
| `checkpoint.rollback_failed` | 回滚存在失败路径 |

审计不记录文件内容、命令文本或密钥；`Reason` 元数据也只接受调用方提供的短文本，目前工具层不填命令内容。写审计失败只告警，不影响已完成的写操作。

## 8. CLI

```bash
shelton checkpoint list [--session ID] [--limit N] [--json]
shelton checkpoint rollback [--path P]... [--json] <checkpoint-id>
shelton checkpoint rollback-session [--path P]... [--json] <session-id>
shelton checkpoint audit [--limit N] [--json]
```

通用 flag：`--workspace DIR`、`--home DIR`、`--profile NAME`、`--config FILE`。

- checkpoint ID 是 shadow commit hash，支持唯一前缀。
- `--workspace` 默认取 `agent.workspace`；相对路径按当前目录解析，与服务端一致。
- CLI 不获取 profile 锁，也不打开 SQLite，因此 `shelton serve` 运行时可以列出和回滚。写操作仍通过 `state.lock` 与其他进程串行。
- 退出码：0 成功，1 配置/检查点/恢复失败，2 参数错误。
- 冲突提示：`checkpoint.enabled is false in the profile configuration` 表示当前 profile 未启用；不会自动启用。

示例：

```bash
# 查看最近记录
shelton checkpoint list --limit 20

# 恢复某次写操作前的状态
shelton checkpoint rollback 1a2b3c4d

# 只恢复一个文件
shelton checkpoint rollback 1a2b3c4d --path src/main.go

# 撤销整个会话段对工作区的修改（session id 从 list 输出复制）
shelton checkpoint rollback-session 3f2a9c1e-...

# 查看审计
shelton checkpoint audit --limit 100 --json
```

`session` 值来自 `approval.SessionFromContext`，即数据库 `sessions.id`（内部 UUID），不是 CLI/binding 的 session key；`shelton checkpoint list` 的 SESSION 列显示它，直接复制即可。gateway、cron、子 Agent 使用各自新建的 session 记录。压缩会创建新的 session 段并分配新 id，因此会话级回滚只覆盖同一个段内的 checkpoint；跨压缩段需要按各段 id 分别执行，或使用文件级回滚。

## 9. 运行位置

| 调用方 | workspace | 说明 |
|---|---|---|
| `chat` / `serve` 主 Agent | `agent.workspace` | 本地与 Docker 后端均覆盖；Docker 的文件修改通过宿主机 bind mount 可见 |
| cron run | 固定 `workdir` | 每次 run 创建独立 manager，同一工作区共享历史 |
| 子 Agent | 父 workspace | 子 Agent 的 session id 独立，可单独回滚 |
| CLI | `agent.workspace` 或 `--workspace` | 只读配置，不持有 profile 锁 |

SSH 后端在配置校验阶段拒绝启用 checkpoint。

## 10. 安全边界

- shadow 仓库与状态文件位于 profile home，权限 `0700`/`0600`，不是工作区内容。
- 默认排除 `.env`、私钥、证书、凭据、VCS 元数据与构建缓存；排除发生在扫描阶段，敏感内容不会写入 git 对象。
- 工具输出/命令文本不进入审计；checkpoint 元数据只包含路径、工具名、session id 和时间。
- 回滚路径经过与文件工具相同的 containment 与符号链接检查，不是任意路径写入。
- 不使用 `git checkout`/`git restore`，避免 git filters、hooks、attributes 或工作区 `.git` 配置影响恢复目标。
- 硬黑名单与审批仍然在 checkpoint 之前生效；checkpoint 不绕过任何审批策略。
- 跨进程写（Begin/Finish/prune/gc/audit）由 `state.lock` 串行；读（list/get/rollback 内容读取）依赖保留的 ref 保护对象。

## 11. 限制

- 后台 terminal 命令不创建 checkpoint；需要可回滚时使用前台命令。
- 进程在 `Begin` 后崩溃会留下开放式 checkpoint；只能显式 `--path` 回滚，或等待会话回滚跳过它。
- 大文件（> `max_file_bytes`）和内置排除文件不记录，回滚不会恢复/删除它们。
- 空目录、权限位（除可执行位）、ACL、xattr、mtime 不记录。
- 配额清理可能删除某个 session 的 checkpoint；该 session 的会话级回滚会 fail-closed（`CONFLICT`），需改用文件级回滚。
- 需要系统 `git`；缺少 git 时启用 `checkpoint.enabled` 会使写工具 fail-closed。
- 不覆盖 MCP 工具、cron 脚本对工作区的直接修改或用户手工修改；只有内置文件工具与前台 terminal 的调用被保护。
- `git` 进程输出上限 4 MiB，workspace 文件数上限 50,000；超大仓库需要缩小 workspace 或增加排除。

## 12. 测试覆盖

- `internal/checkpoint`：文件恢复、新建文件删除、符号链接、敏感/大文件排除、配额裁剪、会话级恢复、路径逃逸/目录替换拒绝、开放式 checkpoint、审计尾部、并发串行、workspace key 规范化。
- `internal/tool/builtin/file`：`write_file`/`patch` 创建与回滚、patch 无变化不创建、git 不可用时 fail-closed。
- `internal/tool/builtin/terminal`：shell 修改文件后按 diff 发现路径并回滚。
- `internal/config`：默认值、边界、排除模式校验、SSH 后端互斥、`EnsureDirs`。
- `cmd/shelton`：list/rollback/rollback-session/audit、JSON、`--path`、退出码与未启用提示。
