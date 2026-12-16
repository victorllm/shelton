# 技能

> 技能是可按需加载的 Markdown 指令包。Shelton 会把技能的 L0 索引放入 system
> prompt；模型可用 `skill_view` 读取 L2 正文，或用 `/<skill>` 把正文作为 user
> 消息注入。系统 prompt 不因调用技能而改变。

## 1. 目录布局

```text
<home>/skills/<category>/<name>/SKILL.md
<home>/skills/<category>/<name>/references/...
<home>/skills/<category>/<name>/templates/...
<home>/skills/<category>/<name>/scripts/...
<home>/skills/<category>/<name>/examples/...
<home>/skills/<category>/<name>/assets/...
```

也支持直接在 `skills/<name>/SKILL.md` 下放置（无 category）。发现规则：

- 最大深度 4；
- 跳过隐藏目录和符号链接目录；
- 本地 `skills/` 优先于 `skills.external_dirs`；
- 本地同名技能先到先得；扫描按目录名排序；
- 外部目录只读，不能 `skill_manage`；
- 索引按类别 + 名称稳定排序，受 `skills.index_token_budget` 限制。

## 2. `SKILL.md` 格式

```markdown
---
name: check
description: Review a change for correctness and minimal scope
version: 1.0.0
platforms: [linux, darwin]
metadata:
  shelton:
    category: review
    tags: [quality]
    requires_tools: [terminal]
    requires_toolsets: [core]
    fallback_for_tools: []
    config:
      - key: style
        description: Review style
        default: concise
---

# Check

## When to Use

Use when reviewing a diff.

## Procedure

1. Read the diff.
2. Run the tests.
3. Report correctness issues before style issues.
```

字段：

| 字段 | 必填 | 说明 |
|---|---|---|
| `name` | 是 | 短 ASCII slug：`[A-Za-z0-9][A-Za-z0-9._-]{0,63}` |
| `description` | 是 | 一行描述，用于 L0 索引 |
| `version` | 否 | 技能版本字符串 |
| `platforms` | 否 | `linux`、`darwin`、`windows`；空表示全平台 |
| `metadata.shelton.category` | 否 | 类别目录名；不填则从路径推断 |
| `metadata.shelton.tags` | 否 | 检索标签 |
| `requires_tools` | 否 | 所需工具名；缺失则技能不激活 |
| `requires_toolsets` | 否 | 所需 toolset |
| `fallback_for_tools` | 否 | 仅当这些工具不可用时激活 |
| `fallback_for_toolsets` | 否 | 仅当这些 toolset 不可用时激活 |
| `config` | 否 | 技能配置字段；当前解析但不弹配置 |

正文不能为空。技能正文与支持文件在发现/读取时都会做注入和凭据扫描。

## 3. 调用方式

### 3.1 自动索引

新会话的 system prompt 包含技能 L0 索引。模型看到技能名称与描述后，可以调用：

```json
{"name":"check"}
```

`skill_view` 返回正文；`skill_view` 带 `path` 可读取支持文件。技能正文作为工具
结果进入对话，不会改写 system prompt。

### 3.2 斜杠命令

```bash
printf '/check auth changes\n' | shelton chat -q
```

`/check auth changes` 会被展开为带 `<skill>` 块的 user 消息：

```text
<skill name="check">
...SKILL.md 正文...
</skill>

auth changes
```

system prompt 字节不变。`/<skill>` 只在 standalone chat、attach 和 gateway 中
生效；不是技能名时先尝试技能展开，再提示未知命令。

### 3.3 技能工具

| 工具 | 作用 |
|---|---|
| `skills_list` | 列出索引中的技能 |
| `skill_view` | 读取正文或支持文件 |
| `skill_manage` | 创建/修改/删除技能 |

`skill_manage` 动作：

| action | 说明 |
|---|---|
| `create` | 新建 `SKILL.md`；需 `name`、`content`，可选 `category` |
| `patch` | 用 `old_string`/`new_string` 修改正文；必须唯一匹配 |
| `edit` | 用完整 `content` 替换 |
| `delete` | 删除本地技能 |
| `write_file` | 写支持文件；`path` 必须在允许目录下 |
| `remove_file` | 删除支持文件 |

外部技能只读；`skills.allow_agent_create: false` 会禁用 `create`。写入是原子
`0600`，目录逐级防符号链接。

## 4. 冻结与加载

- 技能索引（L0）在会话开始时冻结；
- 当前会话新建/修改/删除技能会立即反映在 `skills_list`/`skill_view` 和后续
  斜杠命令中；
- system prompt 的 L0 索引要等 `/skills reload`（仅空闲时）或新会话才更新；
- `requires_tools`/`requires_toolsets` 按会话冻结前的工具快照判断；
- 技能脚本不会自动执行；Agent 可以通过 `terminal` 显式运行，审批规则不变。

## 5. CLI

```bash
shelton skills list
shelton skills install official/skill-authoring
shelton skills install github:owner/repo/skills/check@v1
shelton skills install https://example.com/path/SKILL.md
shelton skills lock
shelton skills verify
```

来源：

| 形式 | 说明 |
|---|---|
| `https://.../SKILL.md` | 单个 HTTPS 文档 |
| `github:owner/repo/path[@ref]` | GitHub codeload tar.gz 子目录 |
| `owner/repo/path[@ref]` | `github:` 简写 |
| `official/<name>` | 二进制内嵌官方目录 |

安装选项：

| 选项 | 说明 |
|---|---|
| `--ref REF` | GitHub ref/commit，默认 `HEAD` |
| `--category NAME` | 要求或设置 `metadata.shelton.category` |
| `--force` | 替换同名本地技能 |
| `--json` | 机器可读输出 |

安装流程：

1. 下载/解析到 `skills/.hub/quarantine`；
2. UTF-8、注入、凭据扫描；
3. 只复制正文显式引用的支持文件；
4. 写入 `skills/.hub/lock.json`（SHA256）；
5. 追加 `skills/.hub/audit.log`。

`skills verify` 检查已安装文件是否仍匹配 lock，退出码 1 表示不匹配。`skills`
CLI 的 install/lock/bundle 写命令会获取 profile 独占锁，需先停止 `serve`；list/verify 为无锁只读。

## 6. Bundles

把多个技能组合成一条斜杠命令：

```bash
shelton skills bundle create review \
  --skill check --skill skill-authoring \
  --description "Review a change" \
  --instruction "Review correctness and minimal scope."
shelton skills bundle list
shelton skills bundle show review
shelton skills bundle delete review
```

bundle 文件在 `<home>/skill-bundles/*.yaml`。调用：

```bash
printf '/review auth changes\n' | shelton chat -q
```

bundle 展开为 user 消息，依次包含各技能正文和 instruction；缺失技能会跳过。
bundle 不改变 system prompt、L0 索引或工具集。bundle 只在 standalone chat、
attach、gateway 的斜杠命令路径生效。

## 7. 安全

- 技能正文/支持文件视为不可信数据；
- 注入与凭据扫描始终开启；
- 只读外部目录不能写入；
- 支持文件只能位于允许子目录，路径不能逃逸；
- 技能不会自动执行脚本；
- 从 Hub 安装依赖 HTTPS；没有签名元数据，lock 只保证内容未变。

## 8. 排查

| 现象 | 处理 |
|---|---|
| 技能不出现在索引 | 检查路径深度、隐藏目录、`platforms`、`requires_*` |
| `invalid_name` | name 必须是短 ASCII slug |
| `description is required` | frontmatter 缺 description |
| `skill body is empty` | 补正文 |
| `skill_rejected` / 扫描失败 | 移除可疑指令或凭据 |
| `external skill is read-only` | 复制到本地 `skills/` 再修改 |
| 修改后 prompt 未更新 | `/skills reload` 或新会话 |
| `skills verify` 失败 | 文件被修改；重新安装或更新 lock |

完整 Hub 语义见 [m3-skills-hub.md](./m3-skills-hub.md)；Curator 对技能的建议见
[m3-curator.md](./m3-curator.md)。


## Hermes / Claude Skill 兼容（v1.14）

导入器除 `metadata.shelton` 外，兼容以下写法：

```yaml
metadata:
  hermes:
    category: meta
    tags: [demo]
    requires_tools: [read_file]
    requires_toolsets: [core]
```

也接受顶层的 `tags`、`category`、`requires_tools`、`requires_toolsets`、
`fallback_for_tools`、`fallback_for_toolsets` 作为兼容别名。

优先级：

```text
metadata.shelton > metadata.hermes > 顶层兼容字段
```

Claude Code 的 `allowed-tools`、`license` 等额外字段会被接受但忽略；
Shelton 仍使用 `requires_tools` / `requires_toolsets` 控制可见性，且所有
技能正文与支持文件继续经过 UTF-8、注入与凭据扫描。技能脚本不会自动执行。
