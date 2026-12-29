# 持续集成与安全扫描

> 状态：当前。

[CI](../../.github/workflows/ci.yml) 在 PR 和 `main` push 上调用[质量检查](../../.github/workflows/reusable-quality.yml)。`ci-gate` 汇总结果。不要依据旧版的 Rust 路径筛选规则跳过 Go 或 Console 检查。

## 检查内容

| 本地入口 | 验证范围 |
| --- | --- |
| `make check-docs` | 文档链接、工作流约束和工作树空白检查，包含在 `check-fast` 中 |
| `make check-fast` | `check-docs`、Go 格式与 vet、Console API 类型生成结果、类型、格式和 lint |
| `make verify-go` | 禁用 cgo 的完整测试、Race 和 PostgreSQL 环境下额外的 SQLite 回归 |
| `make verify-transport` | 独立的 `transport` 作业验证 Rust、套接字通信和经 Rust 转发的业务 Race 测试 |
| `make verify-console` | Console 静态检查、Vitest、生产构建和 Go 嵌入资源测试 |
| `make verify-parity` | 隔离 PostgreSQL、SQLite 和回环上游的黑盒测试 |
| `python3 e2e/run.py --backend sqlite --browser` | [系统 E2E](system-e2e.md) 使用真实网关和浏览器，另以 `--backend postgres` 运行 |
| `pnpm --dir web/console e2e` | Chromium 中的 SPA，使用模拟管理 API |
| `scripts/test-release-automation.sh` | 模拟 CI 状态、版本、打包和许可证检查 |

CI 设置 `AI_GATEWAY_LEDGER_TEST_POSTGRES` 指向专用测试库，另以 `OAUTH_TEST_POSTGRES=1` 启用独立容器。`verify-go` 最后取消前者，补测 SQLite 进程生命周期和转发行为。准备步骤见[开发环境](getting-started.md#go-与双后端)。

以下入口供本地使用，不是独立的 CI 作业。具体选择见 [Makefile](../../Makefile)：

- `make test-core` 检查核心算法，`make test-critical` 检查关键业务回归。两者都不能替代 `make verify-go`。
- `make build` 生成嵌入 Console 的 Linux 程序。`make verify-cutover` 还需要 `GATEWAY_TEST_IMAGE` 指向本地镜像，验证临时部署、重启和双库浏览器流程。

## 安全与排障

[安全工作流](../../.github/workflows/security.yml) 包括秘密扫描、Go 漏洞检查和 CodeQL。漏洞检查不能证明许可证合规。第三方许可证随[发行包](releasing.md)另行校验。检查失败时先核对触发事件、工具版本、锁文件和日志，不要关闭扫描或放宽依赖审查。PR 不应写入共享构建缓存。外部 Action 固定到完整提交 SHA。
