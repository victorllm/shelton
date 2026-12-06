# 从 Hermes / Claude Code 迁移

> Shelton 复用了 Hermes/Claude Code 的若干约定（项目上下文文件、`SKILL.md`、
> `MEMORY.md`、stdio MCP），但不是它们的兼容实现。迁移是**复制并调整**，不是
> 直接指向旧目录。

## 1. 迁移前

```bash
# 先停旧 Agent，确认没有进程写同一批文件
shelton version
shelton config check
shelton doctor
```

先备份旧数据（至少 `MEMORY.md`、`USER.md`、`SOUL.md`、技能目录、MCP 配置）。
Shelton 的 profile 默认在 `~/.shelton`；迁移期间建议先用独立 profile 验证：

```bash
export SHELTON_HOME=/tmp/shelton-migration
shelton config check
```

## 2. 从 Claude Code 迁移

### 2.1 项目上下文

Claude Code 的 `CLAUDE.md` 会被 Shelton 自动识别。项目根目录（最近的 `.git`
祖先，或 workspace 本身）按以下顺序只加载**一个**文件：

```text
.shelton.md → .hermes.md → AGENTS.md → CLAUDE.md → .cursorrules
```

因此：

- 已有根级 `CLAUDE.md` 时通常不需要改名；
- 如果同时存在 `AGENTS.md`，`AGENTS.md` 优先，`CLAUDE.md` 不会被加载；
- 只在项目根加载；子目录的 `CLAUDE.md` 不会进入 system prompt；
- 不支持 `@path` 导入；把被导入内容展开到根文件；
- 上限 20,000 rune，保留头 14,000 + 尾 4,000；超过 2 MiB 的文件被拒绝；
- 内容会做注入扫描；不要把密钥写进上下文文件。

如果希望使用 Shelton 专属规则而不影响 Claude Code，创建 `.shelton.md` 并把
`.shelton.md` 放在优先级更高的位置。注意：一旦存在 `.shelton.md`，`CLAUDE.md`
就不再被加载，需要把必要内容合并进去。

### 2.2 全局指令

Claude Code 的 `~/.claude/CLAUDE.md` 是用户级指令。Shelton 没有同名的全局
上下文文件，对应位置是：

- `<home>/SOUL.md`：Agent 的人格/操作原则；
- `<home>/memories/USER.md`：用户画像和偏好；
- `<home>/memories/MEMORY.md`：Agent 的长期笔记。

把全局指令按性质拆分到以上文件。`SOUL.md` 进入 system prompt；记忆是独立块。

### 2.3 技能

Claude Code 技能通常是 `.claude/skills/<name>/SKILL.md`。Shelton 的发现根是：

```text
<home>/skills/<category>/<name>/SKILL.md
<home>/skills/<name>/SKILL.md
skills.external_dirs 配置的目录
```

迁移方式二选一：

```bash
# 方式 A：复制到 Shelton 本地技能（可编辑）
mkdir -p ~/.shelton/skills
cp -R /path/to/project/.claude/skills/<name> ~/.shelton/skills/

# 方式 B：把现有目录加入只读 external_dirs
```

```yaml
skills:
  external_dirs:
    - /path/to/project/.claude/skills
```

差异：

| 项目 | Claude Code | Shelton |
|---|---|---|
| frontmatter `name`/`description` | 必需 | 必需，name 必须是 `[A-Za-z0-9][A-Za-z0-9._-]{0,63}` |
| `allowed-tools` 等额外字段 | 支持 | 忽略；用 `requires_tools`/工具集控制 |
| 调用 | `/name` | `/name`、`skill_view`、`skills_list` |
| 外部目录 | 可编辑 | 只读 |
| 脚本自动执行 | 视配置 | 从不自动执行；需 `terminal` + 审批 |
| 支持文件 | 目录内 | 仅限 `references/`、`templates/`、`scripts/`、`examples/`、`assets/` |
| 扫描 | 无/有限 | 安装和读取时扫描注入/凭据 |

Claude Code 技能中的 `$ARGUMENTS` 等占位符不会自动展开；Shelton 的
`/<skill> args` 把正文和参数一起作为 user 消息注入。

### 2.4 MCP

Claude Code 的 `.mcp.json`：

```json
{
  "mcpServers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": {"GITHUB_TOKEN": "..."}
    }
  }
}
```

对应 Shelton `config.yaml`：

```yaml
mcp:
  servers:
    github:
      enabled: true
      command: npx
      args: ["-y", "@modelcontextprotocol/server-github"]
      env:
        GITHUB_TOKEN: "${GITHUB_TOKEN}"
      timeout_seconds: 30
      tools:
        include: []
        exclude: []
```

要点：

- Shelton 只支持 stdio，不支持远程 HTTP/SSE MCP；
- 只实现 tools 能力，不实现 resources/prompts；
- 子进程只继承安全基线 + 显式 `env` + `PWD`，不会继承完整环境；
- 密钥放 `.env`，用 `${VAR}` 引用；不要写在 `config.yaml`；
- 工具名是 `mcp__<server>__<tool>`；
- 非法名称、未闭合 schema、命中注入扫描的工具会被跳过；
- 审批：manual 每次询问，`allow_safe` 只放行 `readOnlyHint` 工具。

### 2.5 命令与功能映射

| Claude Code | Shelton | 说明 |
|---|---|---|
| `claude` 交互 | `shelton chat` | 终端 REPL |
| `claude -p` | `shelton chat -q` | stdin 单轮 |
| `--resume` | `shelton chat --resume <id>` / `shelton attach --resume <id>` | session id |
| `/clear` | `/new` | 新会话 |
| `/compact` | `/compact` | 手动压缩 |
| `/model` | `/model [name]` | chat/attach/ACP/Web/外部私聊；切换仅 idle |
| 后台常驻 | `shelton serve` + `attach` | 单 profile 单运行时 |
| `.claude/commands/*.md` | 技能 | 斜杠命令文件不直接支持；改写为 `SKILL.md` |
| `.claude/agents/*.md` | `delegate_task` | 不支持子 Agent 定义文件；用 goal/context 描述 |
| hooks / settings.json | 无 | 不支持 Claude Code hooks/权限配置 |
| 插件/statusline/output styles | 无 | 不支持 |
| MCP | `mcp.servers` | stdio tools only |
| 项目记忆 `CLAUDE.md` | 同名自动加载 | 只加载根级一个 |

## 3. 从 Hermes 迁移

### 3.1 目录

Hermes 和 Shelton 都使用 `<home>` 下的 Markdown + SQLite 结构，但数据库 schema
和配置格式不同。**不要直接把 Hermes 的 `state.db` 指向 Shelton**；迁移对话历史
没有官方工具，建议保留旧库只读归档，新对话从 Shelton 开始。

可迁移的文件：

| Hermes | Shelton |
|---|---|
| `SOUL.md` | `<home>/SOUL.md` |
| `MEMORY.md` | `<home>/memories/MEMORY.md` |
| `USER.md` | `<home>/memories/USER.md` |
| `skills/**/SKILL.md` | `<home>/skills/**/SKILL.md` 或 external dirs |
| `.hermes.md` | 根级 `.hermes.md` 会被自动识别 |
| `.env` | 按变量名逐项复制，不要整文件覆盖 |

`SOUL.md` 直接复制通常可用；注意 Shelton 会在构建 prompt 时扫描注入内容。
`MEMORY.md`/`USER.md` 需要符合 Shelton 的 `§` 条目格式和 rune 上限。

### 3.2 记忆格式

Shelton 的条目用单独一行 `§` 分隔：

```markdown
第一条记忆。
§
第二条记忆。
```

如果旧文件已经是 `§` 分隔，直接复制到 `~/.shelton/memories/MEMORY.md`。如果是
空行分隔的段落，需要手工在段落之间插入 `§`：

```markdown
第一条记忆。
§
第二条记忆。
```

不要保留空条目；不要写入密钥。默认上限：`MEMORY.md` 2200 rune，`USER.md`
1375 rune。超限时 `memory` 工具会返回 `memory_limit_exceeded`；迁移时先精简。

验证：

```bash
shelton curator status
shelton chat -q "列出你记得的项目约定"
```

### 3.3 技能

Hermes 技能如果已经是 `SKILL.md` + frontmatter，通常可直接复制。Shelton 额外
要求：

- `name` 匹配 `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`；
- `description` 非空；
- 正文非空；
- 不命中注入/凭据扫描；
- 支持文件只在 `references/`、`templates/`、`scripts/`、`examples/`、`assets/`。

外部目录只读；需要 Agent 修改时复制到本地 `skills/`。验证：

```bash
shelton skills list
shelton skills verify      # 仅对通过 Hub 安装并有 lock 的技能
```

### 3.4 配置映射

| Hermes 概念 | Shelton 配置 |
|---|---|
| provider/model | `model.default` + `providers.<name>` |
| API key | `.env` + `providers.<name>.api_key_env` |
| fallback | `model.fallbacks` |
| Telegram | `gateway.telegram` |
| Webhook | `gateway.webhook` |
| cron | `cron` + `shelton cron` |
| 子 Agent/委派 | `delegation` + `delegate_task` |
| 审批 | `approvals.mode`/`cron_mode`/`command_allowlist` |
| workspace | `agent.workspace` |
| MCP | `mcp.servers`（仅 stdio tools） |
| 压缩 | `context.*` + `auxiliary.compression` |

字段名和语义不完全相同；以 [configuration.md](./configuration.md) 为准。

### 3.5 Gateway

Hermes 的 Telegram 配置不能直接复制。Shelton 要求：

```yaml
gateway:
  enabled: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
```

```bash
# ~/.shelton/.env
TELEGRAM_BOT_TOKEN=...
```

用户授权默认拒绝；迁移后先 `shelton pairing list`，再逐个批准用户。群组默认
只响应 @mention/斜杠命令。

## 4. 迁移检查清单

- [ ] `shelton config check` 通过，无密钥警告
- [ ] `shelton doctor` 通过（权限、DB、迁移、磁盘）
- [ ] `shelton chat` 能完成一轮对话
- [ ] 项目根上下文文件被加载（问 Agent 复述项目约定）
- [ ] `shelton skills list` 能看到迁移技能
- [ ] `shelton curator status` 显示记忆容量正常
- [ ] MCP 工具出现在工具列表（需要新会话）
- [ ] `shelton doctor --connectivity` 能连通默认模型
- [ ] 旧 Agent 已停止，避免两个进程同时写同一 workspace
- [ ] 备份和 `.env` 已单独保存

## 5. 不能直接迁移的东西

- Hermes/Claude Code 的 SQLite 对话历史（schema 不同）；
- Claude Code hooks、settings.json 权限、插件、statusline、output styles；
- Claude Code 子 Agent 定义文件（用 `delegate_task` 目标描述替代）；
- Hermes 的平台适配器/插件（Shelton 仅 Telegram + Webhook）；
- 远程 MCP、MCP resources/prompts；
- 旧 Agent 的审批状态和运行中 turn。

这些需要重新配置或改写为 Shelton 的技能/提示词/工具调用。
