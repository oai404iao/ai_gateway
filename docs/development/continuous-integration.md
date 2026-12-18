# 持续集成与安全扫描

> 状态：当前。

[CI](../../.github/workflows/ci.yml) 在 PR 和 `main` push 上调用[质量检查](../../.github/workflows/reusable-quality.yml)。`ci-gate` 汇总结果。不要依据旧版的 Rust 路径筛选规则跳过 Go 或 Console 检查。

## 检查内容

| 本地入口 | 验证范围 |
| --- | --- |
| `make check-fast` | 文档、外部 Action 固定版本、Go 格式与 vet、Console 类型、格式和 lint |
| `make verify-go` | 禁用 cgo 的单测与独立的 race 测试 |
| `make verify-console` | Console 静态检查、Vitest 和生产构建 |
| `make build` | 带 Console 的 Linux 可执行文件 |
| `make verify-parity` | 隔离 PostgreSQL、SQLite 和回环上游的黑盒测试 |
| `pnpm --dir web/console e2e` | Chromium 中的 SPA，使用模拟管理 API |
| `scripts/test-release-automation.sh` | 模拟 CI 状态、版本、打包和许可证检查 |

需要的数据库、浏览器和可选连接器见[开发环境](getting-started.md)。未提供 `GATEWAY_TEST_CONNECTOR` 时，Go 测试通过不能证明与真实子进程兼容。

## 安全与排障

[安全工作流](../../.github/workflows/security.yml) 包括秘密扫描、Go 漏洞检查和 CodeQL。漏洞检查不能证明许可证合规。第三方许可证随[发行包](releasing.md)另行校验。检查失败时先核对触发事件、工具版本、锁文件和日志，不要关闭扫描或放宽依赖审查。PR 不应写入共享构建缓存。外部 Action 固定到完整提交 SHA。
