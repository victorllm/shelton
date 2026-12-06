# 快速开始

> 目标：在一台 Linux 或 macOS 机器上，用约 5 分钟完成安装、配置一个模型并开始第一次对话。
> 完整配置项见 [configuration.md](./configuration.md)，模型供应商细节见
> [providers.md](./providers.md)，服务器常驻部署见 [deploy.md](./deploy.md)。

## 1. 安装

### 1.1 从 release 安装（推荐）

```bash
curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version latest
```

脚本会：

1. 识别 `linux|darwin` 与 `amd64|arm64`；
2. 下载 `shelton_<version>_<os>_<arch>.tar.gz` 和 `SHA256SUMS`；
3. 校验 SHA-256，并只解包 `shelton`、`config.example.yaml`、`.env.example`；
4. 安装到 `~/.local/bin/shelton`；
5. 创建 `~/.shelton/`（`0700`）与 `config.yaml`、`.env`（`0600`）；
6. 运行 `shelton version`、`config check` 和首次 `doctor`。

脚本不会覆盖已有的 `config.yaml`/`.env`，也不会安装后台服务。若提示
`add ... to PATH`，把 `~/.local/bin` 加入 `PATH` 后重新打开 shell：

```bash
export PATH="$HOME/.local/bin:$PATH"
shelton version
```

### 1.2 从源码构建

要求 Go 1.25+：

```bash
git clone https://github.com/victorllm/shelton.git
cd shelton
make build
./bin/shelton version
```

也可以用 `bash install.sh` 让安装脚本构建并安装。

### 1.3 使用自定义目录

```bash
bash install.sh --home /srv/shelton --bin-dir /usr/local/bin
```

后续所有命令通过 `--home /srv/shelton` 或 `SHELTON_HOME=/srv/shelton` 使用同一
profile。默认目录：Linux/macOS 为 `~/.shelton`，Windows 为
`%LOCALAPPDATA%\shelton`。

## 2. 配置 provider

Shelton 本身不带模型，需要至少一个可用的模型端点。下面三选一。

### 2.1 OpenAI-compatible（OpenRouter、OpenAI、vLLM、LM Studio 等）

编辑 `~/.shelton/config.yaml`：

```yaml
config_version: 1
model:
  default: openrouter/anthropic/claude-sonnet-4.6
  max_output_tokens: 8192
providers:
  openrouter:
    type: openai_chat
    base_url: https://openrouter.ai/api/v1
    api_key_env: OPENROUTER_API_KEY
```

在 `~/.shelton/.env` 写入密钥：

```bash
OPENROUTER_API_KEY=你的密钥
```

```bash
chmod 600 ~/.shelton/.env
```

模型名格式是 `<provider>/<model>`，其中 `openrouter` 是 `providers` 下的键。
`openai_chat` 会在 `base_url` 后追加 `/chat/completions`；如果服务要求 `/v1`
前缀，请把 `base_url` 写成 `https://host/v1`。`base_url` 留空时使用
`https://api.openai.com/v1`。

### 2.2 Anthropic 原生 Messages API

```yaml
config_version: 1
model:
  default: anthropic/claude-sonnet-5-5
  max_output_tokens: 8192
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
```

```bash
ANTHROPIC_API_KEY=你的密钥
```

`base_url` 支持 `https://api.anthropic.com`、以 `/v1` 结尾的代理地址，或完整的
`/v1/messages` 端点。支持 SSE、工具调用、thinking 签名重放和显式 prompt cache
断点（`cache_ttl`：`5m` 默认或 `1h`）。

### 2.3 OpenAI Responses API

```yaml
config_version: 1
model:
  default: openai/gpt-5.1
  max_output_tokens: 8192
providers:
  openai:
    type: openai_responses
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
```

Responses adapter 保留 message/function_call item id，并在后续轮次回放；支持
SSE 与 JSON 降级。多个 key 可写成列表：

```yaml
    api_key_env: [OPENAI_API_KEY, OPENAI_API_KEY_BACKUP]
```

401/403/429 会轮换 key 并冷却 60 秒；5xx/超时交给 fallback 链。

### 2.4 检查配置

```bash
shelton config check
shelton doctor
```

`config check` 退出码：`0` 无错误（警告不失败）、`1` 配置错误、`2` 参数错误。
填入密钥后可以再运行一次最小连通性检查（会产生一次真实模型调用）：

```bash
shelton doctor --connectivity
```

## 3. 第一次对话

在任意项目目录运行：

```bash
cd ~/projects/example
shelton chat
```

启动后会显示 profile、home、model 和 session id：

```text
Shelton dev (standalone)
profile: default
home:    /home/you/.shelton
model:   openrouter/anthropic/claude-sonnet-4.6
session: sess-...
Type /help for commands, /exit to quit.
> 你好，请用三句话介绍你自己。
```

直接输入问题即可。assistant 文本实时流式输出；工具进度和错误写到 stderr。

- `/exit` 或 Ctrl-C 退出；
- `/new` 开始新会话；
- `/help` 查看命令；
- `/stop` 停止当前 turn；
- `/queue <msg>` 在当前 turn 结束后再处理一条消息。

记下 session id，之后可以恢复：

```bash
shelton chat --resume sess-...
```

单轮脚本模式：

```bash
printf '用一句话解释 goroutine。\n' | shelton chat -q
```

`-q` 模式下回复写到 stdout，session id/usage 写到 stderr。

### 3.1 第一次让它改文件

`chat` 的 workspace 默认为当前目录（`agent.workspace: "."`）。例如：

```text
> 读一下 README.md，指出三个可以改进的地方，不要修改文件。
```

工具调用前会按审批策略询问。安全命令（如 `ls`、`cat`、`git status`）直接执行；
需要审批的命令会显示风险原因，输入 `/approve` 或 `/deny`。在管道/`-q` 模式下没有
审批前端，需要审批的命令会 fail-closed，不会执行。

## 4. 添加第一条记忆

对话中直接说“记住……”通常会让模型调用 `memory` 工具。也可以手动编辑：

```bash
ls ~/.shelton/memories/
cat ~/.shelton/memories/MEMORY.md
```

格式是若干条独立段落，条目之间用单独一行 `§` 分隔：

```markdown
用户偏好简洁的中文回答。
§
项目使用 Go 1.25 和 `make check` 作为质量门禁。
```

`MEMORY.md` 保存 Agent 自己的长期笔记，`USER.md` 保存用户画像；默认上限分别为
2200 和 1375 个 rune。记忆在会话开始时冻结：写入后要新会话（`/new`）才会进入
system prompt。详细规则见 [memory.md](./memory.md)。

## 5. 添加第一个技能

在 `~/.shelton/skills/<category>/<name>/SKILL.md` 创建：

```bash
mkdir -p ~/.shelton/skills/review/check
cat > ~/.shelton/skills/review/check/SKILL.md <<'EOF'
---
name: check
description: Review a change for correctness and minimal scope
metadata:
  shelton:
    category: review
---
# Check

## When to Use

Use when reviewing a diff.

## Procedure

1. Read the diff.
2. Run the tests.
3. Report correctness issues before style issues.
EOF
chmod 600 ~/.shelton/skills/review/check/SKILL.md
```

新会话会在 system prompt 的技能索引中看到 `check`，也可以直接调用：

```bash
printf '/check auth changes\n' | shelton chat -q
```

技能正文作为 user 消息进入对话，system prompt 字节不变。完整格式、条件过滤、
Hub 导入和 bundles 见 [skills.md](./skills.md)。

## 6. 常驻运行时与 attach

`chat` 是 standalone：进程退出后没有后台运行时。需要常驻、供多个客户端或
gateway 使用时：

```bash
# 终端 1
shelton serve
```

```bash
# 终端 2
shelton attach
```

`serve` 默认使用 `<profile>/run/shelton.sock`；同一 profile 只能有一个运行时。
`attach` 退出不会结束 `serve`，再次 attach 会回到同一会话；也可以
`shelton attach --resume <session-id>` 按 session id 恢复（resolve 端点只读，
会自动跟随压缩后的 active 子段）。需要浏览器 Dashboard 或其他本地进程访问
时使用回环 TCP：

```bash
shelton serve --listen tcp://127.0.0.1:7788
shelton attach --server http://127.0.0.1:7788
```

浏览器打开 `http://127.0.0.1:7788/dashboard/`，粘贴
`<profile>/run/api.token` 的内容。token 只在当前标签页的 `sessionStorage` 中。

常驻部署（systemd/launchd/Docker Compose）、崩溃恢复、升级、备份和恢复见
[deploy.md](./deploy.md) 与 [m2-serve-attach.md](./m2-serve-attach.md)。

## 7. 可选：Telegram 与 Webhook

Telegram：在 `~/.shelton/.env` 设置 `TELEGRAM_BOT_TOKEN`，在 `config.yaml` 打开
`gateway.enabled` 和 `gateway.telegram.enabled`，再运行 `shelton serve`。私聊未知
用户会收到配对码，用 `shelton pairing approve telegram <code>` 批准。

Webhook：设置至少 16 字节的 `WEBHOOK_SECRET`，配置 `gateway.webhook.routes`，
调用方对 `timestamp\nrequest-uri\nbody` 做 HMAC-SHA256。两者默认只监听回环地址，
且默认拒绝未知用户。完整说明见 [gateways.md](./gateways.md)。

## 8. 验收清单

```bash
shelton version
shelton config check
shelton doctor
printf '你好\n' | shelton chat -q
```

全部成功后，你已经有一个可用的本地 Agent。下一步：

- 想调整模型、fallback、多 key：[providers.md](./providers.md)；
- 想限制工具、审批与执行环境：[tools.md](./tools.md) 和 [security.md](./security.md)；
- 想定时执行任务：[automation.md](./automation.md)；
- 遇到错误：[troubleshooting.md](./troubleshooting.md)；
- 从其他 Agent 迁移：[migration.md](./migration.md)。
