# v1.14.0 发布说明：模型、会话、Dashboard 与插件兼容

> 状态：2026-12-14。零迁移，schema 仍 v7；无新增必需配置项。

## Added

- Local API：
  - `GET /local/sessions/{key}/model`
  - `POST /local/sessions/{key}/model`
  - `POST /local/mcp/reload`
- ACP 扩展：
  - `shelton/session/model`（get/set）
  - `shelton/mcp/reload`
- Dashboard：
  - `Show archived` 过滤；
  - archived 详情提示；
  - `Unarchive` 操作；
  - Fork 支持可选 `before_message_id`。
- Hermes / Claude skill 元数据兼容：
  - `metadata.hermes` 别名；
  - 顶层 `tags/category/requires_tools/requires_toolsets/fallback_for_*`；
  - Claude 额外字段被接受但忽略。
- MCP reload：
  - 重新发现 MCP 工具；
  - 刷新空闲 session Runner；
  - 运行中/排队 session 返回 conflict。

## Changed

- ACP 跨入口加载、fork、archive/unarchive 与本地入口语义统一；
- Dashboard 会话列表/详情返回 archived 状态；
- model 在 resume/fork 中保留；
- skill 元数据优先级：`metadata.shelton > metadata.hermes > 顶层兼容字段`。

## Limits

- ACP 生命周期与 model 扩展为 Shelton 私有扩展，不是 ACP 标准方法；
- 尚不支持 Unix + TCP 双 listener；
- MCP reload 在任意 resident session 运行中或排队时拒绝；
- 自定义 `--token-file` 的 TCP 服务仍需显式 token。

## Verification

```text
go test ./...
make check
TestACPMultiEntrySessionLifecycleEndToEnd
TestDashboardSessionLifecycleBrowserSmoke
TestInstallHermesMetadataSkill
TestInstallClaudeStyleSkillWithAllowedTools
TestManagerReloadRefreshesToolSet
TestResumeAndForkPreserveSessionModel
```
