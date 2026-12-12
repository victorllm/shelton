# 升级与本地更新

## 推荐方式

安装过 Shelton 后，使用内置更新器：

```bash
shelton update --check
shelton update --yes
shelton update --yes --restart
```

- `--check`：查询 GitHub 最新 Release，不修改文件；
- `--yes`：下载、校验并替换二进制；
- `--restart`：额外停止 `shelton.service`、备份 profile、启动服务并做健康检查；
- `--version vX.Y.Z`：固定目标版本；
- `--json`：机器可读输出。

真正的“一键更新”：

```bash
shelton update --yes --restart
```

更新器只从 HTTPS 下载，校验 `SHA256SUMS`，保存旧二进制为
`<binary>.prev`，安装失败时自动恢复。

## 首次安装

```bash
curl -fsSL \
  https://github.com/victorllm/shelton/releases/latest/download/install.sh \
  | bash -s -- --version latest
```

`install.sh` 不会覆盖已有 `config.yaml`/`.env`，也不会安装后台服务。

## 手动升级

```bash
shelton backup --home ~/.shelton \
  --out ~/.shelton/backups/pre-update-$(date -u +%Y%m%dT%H%M%SZ).tar.gz --json
systemctl --user stop shelton.service
shelton update --yes
systemctl --user start shelton.service
shelton status --home ~/.shelton
```

## 回滚

```bash
systemctl --user stop shelton.service
mv -f ~/.local/bin/shelton.prev ~/.local/bin/shelton
systemctl --user start shelton.service
```

如果新版本已执行数据库迁移，回滚二进制前应先使用新版二进制恢复升级前备份；
不要假设旧二进制能读新 schema。

## 平台说明

- Linux systemd user：支持 `--restart`；
- macOS：可更新二进制，服务需用 launchd 重启；
- Windows：不支持当前 `shelton update` 直接替换运行中的 exe，请下载 zip 并先停止服务；
- Docker：请使用 `docker pull ghcr.io/victorllm/shelton:<tag>` 和 Compose 重建。

## Paseo

Shelton service 更新后，Paseo 中已有的 Shelton Agent 可能仍持有旧 ACP 进程：

```bash
paseo ls --all --json
paseo agent reload <agent-id>
```
