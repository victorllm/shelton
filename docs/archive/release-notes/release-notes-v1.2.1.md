# Shelton v1.2.1 发布说明

> 状态：2026-12-03。v1.2.0 的补丁版本，修复 Windows 启动失败。功能、配置、
> 数据库 schema 与 v1.2.0 完全一致；后续 [v1.2.2](./release-notes-v1.2.2.md)
> 加入 ACP per-session workspace 与 `session/load`。发布检查清单见
> [v1.2-release-checklist.md](./v1.2-release-checklist.md)。

## 修复

v1.2.0 的 windows/amd64 归档在打开 SQLite 数据库时失败：

```text
error: store.open: store_error: SQL logic error: invalid uri authority: C: (1)
```

原因是 DSN 由 `net/url` 直接渲染 Windows 绝对路径：`C:/Users/...` 变成
`file:C:/Users/...`，SQLite 把 `C:` 当作 URI authority。现在统一经
`fileURI` 构造，盘符路径前置 `/`，生成 `file:///C:/Users/...`；读写打开与
`OpenReadOnly` 使用同一规则。新增 URI 形状与 DSN 前缀回归测试。

发布 workflow 也同步收紧：`publish` 与 Docker 镜像现在依赖 Linux
`make check` **和** `windows-latest` 的 `TestReleaseSmoke`，避免再次发布
无法启动的 Windows 构件。

## 升级

功能与 schema 无变化，替换二进制并重启 `serve` 即可：

```bash
shelton backup --out ~/shelton-pre-v1.2.1.tar.gz
bash install.sh --version v1.2.1
shelton doctor
```

- 从 v1.2.0、v1.1.x 或更早版本升级均不需要数据库迁移，schema 保持 v5。
- 现有 `config.yaml`、`.env`、记忆、SQLite、cron 与 gateway 队列原样保留。
- Windows 用户从 v1.2.0 升级时只需替换二进制；损坏的是 v1.2.0 的 DSN
  构造，不是 profile 数据。

## 回滚

v1.2.1 与 v1.2.0 的数据和配置完全兼容；需要回滚时安装 v1.2.0 归档即可。
但 v1.2.0 的 Windows 二进制无法启动，Windows 上不建议回滚到该版本。

## 验证

- `internal/store/sqlite` 新增 `TestFileURIEscapesWindowsDrivePaths` 与
  `TestDataSourceNameKeepsDrivePathOutOfAuthority`。
- `go test ./internal/store/sqlite -count=1`、`go test -race
  ./internal/store/sqlite -count=1`、`GOOS=windows GOARCH=amd64 go build ./...`
  与 `make check` 通过。
- `UPGRADE_SMOKE_NEW_VERSION=v1.2.1 make upgrade-smoke` PASS
  （v0.9.0-upgrade-smoke → v1.2.1，配置/`.env`/记忆保留）与
  `DEPLOY_SMOKE_VERSION=v1.2.1 make deploy-smoke` PASS（安装、systemd
  SIGKILL 后重启、备份/恢复）。
- v1.2.1 发布 workflow 在发布前于 `windows-latest` 运行
  `TestReleaseSmoke`；run 47130479558 的 verify、verify-windows、publish
  与 Docker 全部成功。
