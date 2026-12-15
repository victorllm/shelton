# v1.11.3 发布说明：Dashboard 单页导航

> 状态：已发布（2026-12-12；tag `v1.11.3` → `ddac72e`，Release run
> `48955661843`；GitHub Release 7 资产与 GHCR `v1.11.3`/`latest`）。零迁移，
> schema 保持 v6。

## 修复

- 修复 Dashboard 所有 panel 同时显示、内容纵向堆叠的问题。

## 改进

- 顶部菜单使用 hash 路由切换页面；
- 刷新、浏览器前进/后退、直接打开 hash 均可恢复页面；
- 页面整体固定，只有当前内容区按需滚动；
- Overview 使用两栏布局；
- Sessions 使用左侧列表、右侧详情；
- Chat 输入区固定，仅消息区滚动；
- Cron job 与运行记录分栏；
- 移动端分栏折叠为单列；
- 键盘方向键/Home/End 可切换菜单。

## 验证

- `make check`；
- `make m3-gate`；
- `TestDashboardSinglePageBrowserSmoke`；
- `TestWebChatBrowserSmoke`。
