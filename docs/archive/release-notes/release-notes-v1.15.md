# v1.15.0 发布说明：Model 管理体验统一

> 状态：2026-12-14。零迁移，schema 仍 v7；无新增必需配置项。

## Added

- Local API `GET /local/models`：返回配置中可解析模型目录，不包含密钥/headers；
- `GET /local/sessions/{key}/model` 返回 enriched state：
  - model / provider / source；
  - busy / archived；
  - model_info；
  - last_turn requested/actual/fallback；
- ACP `shelton/models/list`；
- ACP `shelton/session/model` 返回 enriched state；
- CLI `shelton model list [--json]`；
- Dashboard Chat 模型选择器：
  - 加载可用模型；
  - busy/archived 禁用切换；
  - fallback 显示实际模型。

## Changed

- `usage_events` 最新记录用于推导最近实际模型；
- Model 切换继续只影响 active segment 的后续 turn；
- 历史消息与 usage 不会被重写。

## Limits

- 模型目录只包含配置中可解析到的模型，不做远程目录查询；
- 不增加自动模型路由/智能选模型；
- fallback 不修改 session model；
- 不返回 provider API key、headers 或 base_url。

## Verification

```text
go test ./...
make check
TestModelCatalogAndSessionState
TestModelsListExtension
TestDashboardModelSelectorBrowserSmoke
```
