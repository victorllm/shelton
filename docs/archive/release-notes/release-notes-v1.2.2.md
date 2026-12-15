# Shelton v1.2.2 发布说明

> 状态：2026-12-05 发布。v1.2 系列的增量维护版本，加入 ACP 多项目工作区与
> 编辑器重启恢复，并修复 provider 对截断/累计工具调用参数的处理。
> 发布检查清单见 [v1.2.2-release-checklist.md](./v1.2.2-release-checklist.md)。

v1.2.2 不新增数据库迁移：schema 仍为 v5，v1.2.1 的 profile 可直接打开。
本次发布的核心是让一个常驻 `serve` 真正服务多个 ACP 项目，并让编辑器在桥
进程或 `serve` 重启后恢复原会话。

## 亮点

- **ACP per-session workspace**：`session/new` 绑定编辑器传入的 `cwd`，
  workspace 经符号链接解析后保存在 `conversations.metadata`，`/new`、进程
  重启与 `session/load` 都会沿用同一目录。新增
  `agent.workspace_roots` 绝对路径白名单；默认仍只允许 `agent.workspace`，
  子目录与白名单根内的目录可用，越界、相对路径、缺失目录与普通文件被拒绝。
  不同 workspace 的 session 各自拥有执行环境、checkpoint、进程管理器与
  冻结工具栈；默认栈共享，非默认栈在最后一个 session 关闭或 LRU 驱逐时
  释放，MCP 仍为进程级共享。Local API 新增
  `POST /local/sessions/{key}/open` 与加法字段 `SessionStatus.workspace`。
- **ACP `session/load` 与有界历史重放**：`initialize` 广告
  `loadSession: true`。编辑器重启后用同一 `acp_<32 hex>` sessionId 调用
  `session/load`，Shelton 只读校验持久绑定，按时间顺序重放最近 100 条
  user/assistant 展示消息（每条 ≤4 KiB）后返回 `{}`，随后可继续
  `session/prompt`。未知 id 返回 `-32602` 且不创建空会话；旧 `serve` 没有
  只读探测端点时返回 `-32001`。Local API 新增只读
  `GET /local/sessions/{key}/exists` 与 `GET .../messages?max_text_bytes`
  展示截断参数（不修改存储消息）。
- **Provider 工具调用修复**：DeepSeek 思考模式把 reasoning 计入
  `model.max_output_tokens`，较大的工具调用可能在 `finish_reason=length`
  处截断，产生未闭合 JSON。解析错误现在包含 finish reason 与截断提示且
  不回显参数；流式片段拼接失败时，如果最后一段是完整 JSON 对象且此前每段
  都是它的前缀，则采用最后一段，兼容“每次重发完整参数”的端点。模型目录
  新增 `deepseek-flash` 与 `deepseek-v4-pro`（1M 上下文、384K 输出），
  避免 32K 保守元数据压低配置的输出预算。

## 升级

无需数据库迁移，替换二进制并重启 `serve` 即可：

```bash
shelton backup --out ~/shelton-pre-v1.2.2.tar.gz
bash install.sh --version v1.2.2
shelton doctor
```

- 现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
- `agent.workspace_roots` 可省略，默认空表示只有 `agent.workspace` 可用于
  ACP；需要编辑器打开其他项目时再加入绝对路径。
- 已有 ACP 会话的 workspace 仍等于原来的 `agent.workspace`，无需重建；
  新 session 才使用编辑器传入的 `cwd`。
- 升级后 schema 仍为 v5；`doctor` 的 migrations 检查应报告当前版本。

## 回滚

1. 停止 `serve`。
2. 如配置中已加入 `agent.workspace_roots`，先从 `config.yaml` 移除该键。
   v1.2.1 使用严格 YAML 解码，遇到未知字段会拒绝启动。
3. 安装并启动 v1.2.1 二进制。v1.2.2 创建的 profile、会话与消息可直接读取；
   不降级 schema。
4. 如需完全回到升级前状态，使用升级前 `shelton backup` 归档执行
   `restore --from <archive> --yes`。

回滚后 ACP 恢复为单 workspace、无 `session/load`；已有 `acp:local:<hex>`
会话仍可通过 `shelton attach --session <key>` 查看，但编辑器不能再用
`session/load` 重开。其他入口与数据不受影响。

## 已知限制

- ACP 仅文本 prompt（每轮 ≤64 KiB），无 ACP MCP、client `fs/*`/
  `terminal/*`、图片/音频/嵌入上下文与多用户。
- `session/load` 只重放最近 100 条展示消息（每条 ≤4 KiB），不含工具调用/
  审批；更早或已压缩历史需用 `shelton attach --session acp:local:<id>` 或
  `session_search` 查看。
- 每个 ACP session 固定一个 workspace，创建后不支持 session 内切换；
  `session/load` 要求 `cwd` 等于保存的 workspace。`terminal.backend=ssh`
  时 ACP 不可用。
- cron、subagent 与 standalone chat 仍固定在默认 `agent.workspace`，不继承
  ACP session 的目录。
- 不同 workspace 各自持有工具栈，Docker 后端可能同时存在多个容器。
- 发布日人工门禁未执行：真实 Docker/macOS/Windows/WSL、真实
  Telegram/Webhook、72h soak、干净 VM/真实 systemd reboot 与离机加密备份。

## 验证

本地结果见 [v1.2.2-release-checklist.md](./v1.2.2-release-checklist.md)。
发布 workflow 会重新运行 `make check`，并在 `windows-latest` 执行
`TestReleaseSmoke` 后才发布 GitHub Release 与 GHCR 镜像。
