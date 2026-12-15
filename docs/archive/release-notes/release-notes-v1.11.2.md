# v1.11.2 发布说明：一键自更新

> 状态：已发布（2026-12-12；tag `v1.11.2` → `6664b26`，Release run
> `48948119720`；GitHub Release 7 资产与 GHCR `v1.11.2`/`latest`）。零迁移，
> schema 保持 v6。

## 新增

- `shelton update --check`：查询 GitHub 最新 Release；
- `shelton update --yes`：下载、校验 SHA256、原子替换二进制；
- `shelton update --yes --restart`：停止 systemd 用户服务、备份 profile、
  安装、启动并做健康检查；
- 旧二进制保存为 `<binary>.prev`，失败自动回滚；
- `--version`、`--base-url`、`--json`、`--bin`、`--home`、`--profile`。

## 安全

- 默认只从 HTTPS GitHub Releases 下载；
- 强制校验 `SHA256SUMS`；
- 只提取 `shelton` 单文件；
- 不修改 `config.yaml`/`.env`；
- 不自动更新插件/技能。

## 平台

- Linux systemd user：支持 `--restart`；
- macOS：更新二进制，launchd 需手动重启；
- Windows：暂不支持运行中 exe 替换，使用 zip + 停止服务；
- Docker：使用 `docker pull ghcr.io/victorllm/shelton:<tag>`。

## 升级

```bash
shelton update --check
shelton update --yes --restart
```
