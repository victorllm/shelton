# 图片与文本附件

> 状态：当前功能文档（自 v1.7/M11 引入；当前版本 v1.30.0，schema v8，附件引入
> 本身零迁移）。附件只保存在本机 profile 的 `<home>/attachments/`，只有用户
> 显式附加时才发送给模型。

## 1. 支持范围

P0：

- 图片：PNG、JPEG、GIF；默认单图 10 MiB、单条消息最多 4 个；
- UTF-8 文本文件：默认 1 MiB；以不可信文本块进入 user message；
- CLI `chat`、Telegram、Web chat、ACP。

P1：

- 可选中文本层的 PDF：提取为有界 UTF-8 文本附件；图片型 PDF 明确报错，
  不做 OCR。

不支持：OCR、音频/视频、SVG/HTML、远程 URL 附件、图片生成/编辑、附件
向量化。未知或超限类型会返回结构化错误。

## 2. 配置

```yaml
attachments:
  enabled: true
  max_per_message: 4
  max_image_bytes: 10485760
  max_file_bytes: 1048576
  max_total_bytes: 2147483648
  allowed_image_types: [image/png, image/jpeg, image/gif]
```

零值取默认；`enabled=false` 时拒绝所有新附件，历史消息仍可读取。
`max_total_bytes` 是附件库容量上限，超出时拒绝导入，不会隐式删除旧附件。

## 3. 入口

### CLI

```bash
# 单轮
shelton chat -q --image shot.png --file notes.md < prompt.txt

# 交互：先附加，下一条消息携带
/attach screenshot.png
请描述这个界面
```

`--image`/`--file` 可重复；路径只读取一次并复制进附件库，不保存绝对路径。

### Telegram

图片/文档经既有下载管线导入附件库；成功图片生成 image part，文本文件转为
文本 part。超限、下载失败或类型不支持会回退为明确的文本说明。

### Web chat

Chat 面板支持文件选择；浏览器先上传到
`POST /local/sessions/{key}/attachments`（Bearer），再把返回的 `ref` 随消息提交。
附件只在当前会话页面内暂存，提交后清空。

### ACP

`initialize` 广告 `promptCapabilities.image=true`；编辑器可用 image content
block（base64）发送图片。`session/load` 只重放文本，不重放图片。

## 4. 模型能力

- 目标模型 `supports_vision=true`：图片解析为 base64 image part 发送。
- `supports_vision=false`：新图片在模型调用前拒绝；历史图片替换为
  `[image omitted: model does not support vision]`，不破坏消息序列。
- 压缩摘要从不携带图片/文件二进制；只保留占位文本。
- 未知能力按不支持视觉处理，可用 `model.metadata` 显式开启。

## 5. 存储与备份

- `attachments/att_<sha256>` 保存原始字节；同内容去重；
- 目录 `0700`，文件/侧车 JSON `0600`；
- 侧车只记录 MIME、原名称、大小、来源类别与创建时间，不含内容；
- `shelton backup` 包含 `attachments/`；恢复后引用仍可解析；
- `doctor` 的 `capacity` 报告包含附件占用；不会自动删除历史附件。
- 手动清理：`shelton attachments stats` 与
  `shelton attachments prune --dry-run`/`--yes`；只删除未被持久化 messages
  引用的 blob。prune 需要停止 `shelton serve` 以取得 profile 锁。
  `attachments.retention_days` 在 serve/chat 启动时对超过窗口的未引用 blob
  做同样的清理；0 关闭。JPEG/PNG 默认在入库前重编码以剥离 EXIF/GPS/文本块
  （`strip_image_metadata`）。

## 6. 安全

- 不接受远程 URL 作为附件来源；CLI/Web/Telegram/ACP 都必须先落本机附件库。
- 只接受允许的图片 MIME；使用 `image.DecodeConfig` 限制尺寸（≤8192×8192），
  不执行 SVG/HTML。
- 文本附件必须是 UTF-8，按不可信数据包装，不进入 system prompt。
- 日志/审计只记录 hash、MIME、大小、来源与错误码；不记录正文或原始路径。
- 附件不是审批绕过：工具仍按原有审批/黑名单/路径规则执行。

## 7. 回滚

当前数据库 schema 为 v8；附件库是文件目录，不新增表/列。回滚到 v1.6 前：

- 删除 `attachments.*` 配置键；
- 附件目录可保留，v1.6 会忽略；含 image `ref` 的消息在 v1.6 的严格消息
  校验下可能不可读，回滚前应先导出需要保留的附件/历史；
- 备份恢复使用 v1.7 二进制，确保 `attachments/` 被恢复到 profile。
