# v1.7 发布说明：多模态输入与附件工作流

> 状态：已发布（2026-12-07；tag `v1.7.0` → `2f5f8ee`，Release run
> `47847170939`；GitHub Release 7 资产与 GHCR `v1.7.0`/`latest`）。
> 零迁移，schema 仍为 v5；新增 `attachments.*` 配置与 `<home>/attachments/`。

## 亮点

- **统一附件入口**：CLI `--image/--file` 与 `/attach`、Telegram 图片/文件、
  Web chat 上传、ACP image content block 都进入同一个 user message。
- **内容寻址附件库**：`att_<sha256>` 去重、0600/0700、原子写、MIME/尺寸/
  大小限制；纳入备份、`doctor capacity` 与 `attachments stats/prune`。
- **模型能力 fail-closed**：`supports_vision=false` 拒绝新图片；历史图片降级
  为占位文本；压缩摘要不携带图片/文件二进制。
- **PDF 文本层**：P1 引入 `github.com/ledongthuc/pdf`（BSD，纯 Go）；提取
  可选中文本并作为文本附件，扫描件/图片型 PDF 明确报错，不接 OCR。
- **安全审计**：不记录附件内容/原始路径；文本附件以不可信内容包装；SVG/
  HTML/二进制/超限类型拒绝。
- **零迁移**：消息 content JSON 只存 `ref`，不新增表/列/索引。

## 配置

```yaml
attachments:
  enabled: true
  max_per_message: 4
  max_image_bytes: 10485760
  max_file_bytes: 1048576
  max_total_bytes: 2147483648
  allowed_image_types: [image/png, image/jpeg, image/gif]
```

详见 [attachments.md](./attachments.md)。

## 升级与回滚

- 数据库 schema 仍为 v5；可原地升级，建议先 `shelton backup`。
- 回滚到 v1.6 前删除 `attachments.*` 配置键；附件目录可保留但 v1.6 会忽略。
  含 image `ref` 的消息在 v1.6 严格消息校验下可能不可读，回滚前应导出历史。
- 附件库包含在 v1.7 备份中；使用 v1.7 恢复以保留 `attachments/`。

## 已知限制

- 图片支持 PNG/JPEG/GIF；文本支持 UTF-8；PDF 提取可选中文本层（P1），
  不接 OCR；音频/视频、SVG/HTML、远程 URL 未实现。
- 自动 retention 会删除超过 `attachments.retention_days` 的未引用 blob；
  JPEG/PNG 入库前默认重编码以剥离 EXIF/GPS（可能改变压缩质量）。手动
  `shelton attachments stats/prune` 仍可用。
- 真实视觉 Provider、Telegram、ACP 编辑器与浏览器上传仍需发布前手工验收。

## 验证

- `make check`（fmt/vet/test/全量 `-race`/build）通过。
- `make m11-gate`：附件/网关/Local API/ACP 组件测试 + 真实 CLI 图片 +
  v1.6 互开通过。
- 15s soak：6 turns / 0 失败 / WAL 0；Markdown 链接/围栏检查通过。
