# v1.0.0 发布检查清单

> 执行日期：2026-12-02。本清单区分“本机已完成”和“发布日/特定平台人工门禁”。
> 只有全部本地门禁通过且维护者确认剩余平台门禁后，才创建 tag。

## 1. 版本与发布材料

- [x] 版本号：`v1.0.0`（由 tag/`scripts/release.sh --version` 注入）
- [x] [CHANGELOG.md](../CHANGELOG.md)：1.0.0 条目
- [x] [SECURITY.md](../SECURITY.md)：支持版本、私密报告、范围与默认值
- [x] [release-notes-v1.0.0.md](./archive/release-notes/release-notes-v1.0.0.md)：发布说明与已知限制
- [x] [limitations.md](./limitations.md)：P1/已知限制记录
- [x] LICENSE：**不添加**（用户 2026-12-02 明确确认；保留所有权利）
- [x] README 状态、安装/升级说明与许可证章节

## 2. 缺陷状态

- [x] P0：0 个已知未关闭问题。
- [x] P1：已记录在 [limitations.md](./limitations.md)，包括 session actor 无
  LRU、预算不硬停止、Windows 限制、真实 Docker/Telegram/72h soak 门禁等。
- [x] Go 代码无遗留 `TODO`/`FIXME` 标记（`XXX` 仅为 `mktemp` 模板）。

## 3. 本机验证

| 检查 | 命令 | 结果 |
|---|---|---|
| 质量门禁 | `make check` | 通过 |
| 性能/故障演练 | `make m4-gate` | PASS |
| 发布归档 | `make release VERSION=v1.0.0` | 五平台归档 + `SHA256SUMS` |
| 归档校验 | `sha256sum -c dist/SHA256SUMS` | PASS |
| 发布冒烟 | `make release-smoke` | PASS |
| 干净 profile 安装 | `DEPLOY_SMOKE_VERSION=v1.0.0 make deploy-smoke` | PASS |
| 升级保留配置/记忆 | `UPGRADE_SMOKE_NEW_VERSION=v1.0.0 make upgrade-smoke` | PASS |
| 备份/恢复 | `deploy-smoke` / `upgrade-smoke` / M4 演练 | PASS |
| 文档链接/围栏 | Markdown 检查 | 0 错误 |

## 4. 发布日步骤（维护者执行）

```bash
# 1. 确认工作区干净且本地门禁全部通过
git status --short
make check
make m4-gate

# 2. 创建并推送 tag；release workflow 会重新运行 make check，
#    构建五平台归档与 SHA256SUMS，创建 GitHub Release 并推送 GHCR 镜像
git tag -a v1.0.0 -m "Shelton v1.0.0"
git push origin v1.0.0
```

- [ ] tag `v1.0.0` 已创建并推送。
- [ ] GitHub Release 包含五个归档、`SHA256SUMS` 与 `install.sh`。
- [ ] GitHub Actions `make check` 通过。
- [ ] 下载 Release 资源后用 `sha256sum -c` 验证。
- [ ] 需要时用 GPG 签名 `SHA256SUMS.asc` 并验证。
- [ ] GHCR 镜像可 `docker run ... version` 并完成一次 `chat -q`。
- [ ] 在 macOS/Windows/WSL 至少各完成一次版本与最小对话。
- [ ] 真实 Docker：无网络、只读根、cap-drop、宿主文件不可读。
- [ ] 真实 SSH：连接/认证/主机密钥/远端 workspace/文件工具。
- [ ] 真实 Telegram 端到端：配对、命令、审批、媒体、重试。
- [ ] 干净 VM/容器 `install.sh` + systemd/launchd/Compose。
- [ ] 真实 systemd reboot 自动重启。
- [ ] 72h soak。
- [ ] 备份恢复演练与离机加密。

## 5. 回滚

- 应用回滚：重新安装上一版本归档；`install.sh` 保留配置与数据，数据库
  schema 在 v1.0.0 未变更。
- 数据回滚：使用发布前 `shelton backup` 归档，按
  [deploy.md](./deploy.md) 执行 `restore --from <archive> --yes`。
- 发布回撤：GitHub Release 标记为 pre-release 或删除 tag/资产，并发布公告；
  GHCR 镜像可保留旧 tag 供回滚。
