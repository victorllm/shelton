# M3-06 Skills Hub 与 Bundles

本文件说明 Skills Hub 导入、quarantine/扫描/哈希/lock、`shelton skills` CLI、bundle 文件与斜杠命令语义。

## 1. 目录布局

```text
$SHELTON_HOME/skills/
├── <category>/<name>/
│   ├── SKILL.md
│   └── references/ templates/ scripts/ examples/ assets/
├── .hub/
│   ├── lock.json          # 已安装技能的可复现记录
│   ├── audit.log          # append-only JSONL
│   └── quarantine/        # 下载/解包暂存；失败时保留
└── .hub/lock.json.lock    # 进程间更新锁（flock/独占句柄）
$SHELTON_HOME/skill-bundles/
└── <slug>.yaml
```

Hub 只写 `skills/`。外部目录（`skills.external_dirs`）与内置 `official/` 目录只读；不复制、不修改。

## 2. 导入来源

| 形式 | 示例 | 行为 |
|---|---|---|
| URL | `https://example.com/skill/SKILL.md` | 只下载单个 `.md`，不抓取页面 |
| GitHub | `github:owner/repo/path[@ref]` | 从 `codeload.github.com` 下载 tar.gz，只取指定目录 |
| GitHub URL | `https://github.com/owner/repo/tree/main/skills/foo` | 转换为 `github:` 形式；`blob` 亦可 |
| Shorthand | `owner/repo/path[@ref]` | 等价于 `github:` |
| 官方 | `official/<name-or-path>` | 从二进制内嵌的 `skills/official/` 目录解析 |

`@ref` 可为分支、tag 或 commit；缺省为 `HEAD`。`--ref` 覆盖 URL/短写中的 ref，且只用于 GitHub 来源。

## 3. 导入流水线

1. 解析来源并写 `install.started` 审计；创建 `skills/.hub/quarantine/<timestamp>-<random>/`（`0700`）。
2. 下载/解包到 quarantine：
   - URL 上限 1 MiB，拒绝 `text/html`、userinfo、非 http(s)。
   - GitHub tar.gz 压缩上限 32 MiB，条目上限 5000，解包上限 16 MiB/200 文件；只接受普通文件，丢弃符号链接/设备/绝对路径/`..` 穿越；去掉仓库根目录组件后匹配指定子目录。
   - 官方目录按路径或 frontmatter `name` 解析；重名视为歧义。
3. 解析 `SKILL.md`（frontmatter、UTF-8、注入/凭据扫描、名称/路径校验）。
4. 从正文提取显式引用的支持文件：
   - 只识别 `references/`、`templates/`、`scripts/`、`examples/`、`assets/` 下的相对路径；
   - 目录引用（`scripts/` 或 `examples/demo/`）递归复制其中普通文件；
   - URL、`..`、绝对路径、符号链接、非普通文件被忽略或拒绝；
   - 不存在的引用记录在结果的 `missing_references` 中，不阻止安装。
5. 对每个将复制的文件再次做 UTF-8、大小（单文件 1 MiB、总计 16 MiB）与 `security.ScanSkill` 扫描；命中即拒绝。
6. 在 quarantine 内的 `.stage` 组装最终目录，按 `(path, sha256)` 排序计算确定性 tree hash。
7. 冲突检查：本地同名技能需 `--force`；外部/官方目录中的同名技能始终拒绝（只读）；目标目录存在但不属于同名技能时拒绝。
8. `--force` 时先把旧目录移到 `.hub/replaced-*`，安装成功后删除；失败则尝试恢复。
9. `rename` 原子移动到 `skills/<category>/<name>`（目录逐级防符号链接，文件 `0600`）。
10. 更新 `lock.json`、写 `install.completed` 审计，最后删除 quarantine。

失败时 quarantine 原样保留，错误信息包含其路径；CLI 以退出码 1 报告。审计写失败不会吞掉原始拒绝原因；成功路径要求 `install.completed` 写入成功。

## 4. 扫描与 SSRF

- `SKILL.md` 与所有支持文件都经过 `security.ScanSkill`：提示注入、凭据/私钥、隐藏 Unicode 控制字符。技能正文仍视为不可信数据，不能进入 system prompt 作为指令。
- 默认 HTTP 客户端在拨号前解析域名并拒绝 loopback、RFC1918 私网、link-local（含云元数据地址）、multicast 与 unspecified 地址；重定向每个新主机都会重新经过拨号检查，DNS rebinding 不能绕过。测试可用 `AllowPrivateHosts` 关闭，CLI 不暴露该选项。
- 重定向最多 5 次，只允许 http/https。URL userinfo 被拒绝；审计/lock 中保存的来源会去掉 query、fragment 与 userinfo，并脱敏。

## 5. lock.json

```json
{
  "version": 1,
  "updated_at": "2026-12-02T10:00:00Z",
  "skills": [
    {
      "name": "deploy-k8s",
      "path": "devops/deploy-k8s",
      "source": "github:acme/skills/skills/deploy-k8s@v1",
      "kind": "github",
      "sha256": "<tree hash>",
      "files": [
        {"path": "SKILL.md", "sha256": "<file hash>", "size": 1234},
        {"path": "references/checklist.md", "sha256": "<file hash>", "size": 456}
      ],
      "scanner": {"version": "shelton-skill-scan-1", "clean": true},
      "installed_at": "2026-12-02T10:00:00Z"
    }
  ]
}
```

- tree hash = `sha256` over sorted `path + "\n" + file-sha256 + "\n"` pairs；`installed_at`/`updated_at` 不参与哈希，因此同一内容在不同时间安装得到相同 hash。
- 更新通过 `<lock>.lock` 的 flock（Unix）/独占句柄（Windows）/独占创建（其他平台）串行化；写入使用同目录临时文件 + `fsync` + `rename`，`0600`。
- `shelton skills verify` 重新计算每个文件与 tree hash，同时检查 missing/extra/modified；不一致退出码为 1。verify 不修改任何文件。

## 6. Bundles

`skill-bundles/<slug>.yaml`：

```yaml
name: Backend Dev
description: Backend implementation and review
skills:
  - deploy-k8s
  - api-review
instruction: Focus on production safety and rollback plans.
```

- `name` 缺省为文件名 stem；slug 由名称小写化得到（`Backend Dev` → `backend-dev`），文件名为 `<slug>.yaml`。
- 限制：单文件 64 KiB、最多 128 个 bundle、每 bundle 最多 32 个技能、instruction 8000 rune、description 500 rune；未知 YAML 字段、多文档、控制字符、路径分隔符均拒绝。
- bundle 是**别名**，不安装/复制技能。`/bundle-name [args]` 在斜杠命令解析时展开为一条 user 消息：bundle 指令 + 每个已安装/可用技能的正文 + 缺失技能提示 + 用户参数。
- bundle slug 与技能同名时 **bundle 优先**；缺失或条件不满足的技能跳过并在消息末尾列出。
- 展开只改 user 消息，system prompt 字节不变；系统 prompt 的 L0 索引也不包含 bundle。因此 bundle 调用不会破坏 prompt cache。
- bundle 文件不进入技能索引，也不允许通过 `skill_manage` 删除/修改。

## 7. CLI

```bash
shelton skills list [--json]
shelton skills install <source> [--ref REF] [--category NAME] [--force] [--json]
shelton skills lock [--json]
shelton skills verify [--json]
shelton skills bundle list [--json]
shelton skills bundle show <name> [--json]
shelton skills bundle create <name> --skill NAME [--skill NAME ...] \
  [--description TEXT] [--instruction TEXT] [--force]
shelton skills bundle delete <name>
```

公共 flags：`--home DIR`、`--profile NAME`、`--config FILE`。CLI 不需要也不获取 profile 锁；Hub 自身用文件锁串行化 lock 更新。`verify` 在漂移时退出 1。

示例：

```bash
shelton skills install official/skill-authoring
shelton skills install github:acme/skills/skills/deploy-k8s@v1
shelton skills install https://example.com/skills/review/SKILL.md --category review
shelton skills verify
shelton skills bundle create backend --skill deploy-k8s --skill api-review \
  --instruction "Prefer small, reversible changes."
```

## 8. 审计

`skills/.hub/audit.log` 为 JSONL（`0600`），事件：

- `install.started`：source（已净化）、kind；
- `install.completed`：name、path、source、kind、tree sha256；
- `install.rejected`：code、脱敏原因、扫描发现项、quarantine 路径。

不记录文件内容、密钥或 URL query。

## 9. 限制

- URL 导入只支持单个 `SKILL.md`，不解析 HTML 页面或 Git 仓库网页。
- GitHub 只支持 codeload tar.gz；不支持私有仓库认证、Git LFS、submodule。
- 只复制正文中显式出现的支持文件引用；动态拼接的路径不会被发现。
- 官方目录当前只内嵌 `skill-authoring` 一个 starter skill。
- 不自动更新/升级已安装技能；重新安装需 `--force`。
- Bundle 只在 standalone chat、attach、gateway 的斜杠命令路径生效；它们是 user 消息，不改变 L0 索引或工具集。
- 没有 Hub 搜索/评分/远程 registry 客户端；没有签名元数据校验（依赖 HTTPS）。
