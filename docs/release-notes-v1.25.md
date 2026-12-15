# v1.25.0 发布说明：兼容逻辑边界收口

## Changed

- 文档化 canonical core 与兼容边界；
- 核心 skill 增加“不暴露 Hermes/Claude 兼容字段”回归测试；
- ACP 新旧 session ID 解析矩阵测试；
- Local API constructor contract adapter 回归测试；
- gate 增加 `scripts/check-boundaries.sh` 边界守卫；
- 确认 gateway/config/client 兼容逻辑位于 adapter/config/loader 边界。

## Limits

- 本版本以边界验证、文档和测试收敛为主，不改变外部协议；
- 旧兼容路径继续保留并只在边界层转换。

## Verification

```text
make check
make gate
```
