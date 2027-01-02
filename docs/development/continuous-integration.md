# 持续集成与安全扫描

> 状态：当前。

本地验证通过后按[交付流程](getting-started.md#提交与交付)直接推送到 GitHub `main`。[CI](../../.github/workflows/ci.yml) 检查推送后的提交。Dependabot 等 PR 仍检查与目标分支合并后的候选。只有本地反馈会按文件缩小范围。

## 本地反馈

在仓库根目录运行。`FILES` 接受用空格分隔的仓库相对路径。不指定时取暂存区、工作树和未跟踪文件的并集，重命名按删除和新增处理。

```bash
make feedback
make feedback FILES="web/console/src/api/errors.test.ts web/console/e2e/smoke.spec.ts"
make verify-local
# 连同目标分支以来的空白问题一起检查，BASE 必须在本机存在
make verify-local BASE=origin/main
```

`feedback` 打印实际命令、测试结果和总耗时。Markdown 走 `check-docs`，Console 测试和有同名测试的功能组件按文件运行，公共组件、路由和 mock 扩到完整 Console 和 SPA。普通 Go 测试按包运行，计费、路由等另跑 `test-critical`。Go Transport 除了跑完整包，还和 Rust 一样跑 `verify-transport`。

涉及请求策略、会话、事务、计费或上游用量的生产改动走完整预检。Console 的 `src/api/`、`src/entities/`、`src/features/**/api.ts` 和 `src/app/providers` 会话恢复入口也要用双库和真实网关验证，不能只靠模拟 API。

Go 测试文件中有跳过条件或直接使用 PostgreSQL 测试助手时也走完整预检，避免其他用例通过掩盖缺少测试环境。共享依赖、数据库、工作流、未知范围或没有改动同样扩大验证。局部成功不代表其余检查已通过。

### 完整预检

`verify-local` 串行执行下表的本机检查。它不借用开发库或已运行的 Vite。准备 Linux、[开发工具](getting-started.md)、uv、本机 Docker Unix socket、Compose、Buildx、Chromium 和系统依赖。留出 `127.0.0.1:5174`。Go、Cargo、pnpm 和 uv 使用本机缓存，须先备好锁定依赖、`PyYAML==6.0.3` 和 [E2E 依赖](../../e2e/requirements.txt)。镜像从源码独立构建，可能需要下载构建依赖。

本地 Docker 必须同时有 [E2E 指定摘要](../../e2e/README.md) 和指向同一镜像的 `postgres:18.4-alpine`。缺失或不符时预检停止，不会改标签。普通和 Race 各启动回环随机端口的临时管理库，另启 OAuth 容器。系统测试和 parity 使用自己的临时资源及回环模拟上游。镜像用唯一临时标签，断网执行 `--version` 后清理。

每次完整预检在 `target/verify-local/<运行>/result.json` 记录提交、差异摘要、各阶段状态和秒数。失败即停，保留未执行项。局部反馈不覆盖这些记录。工作树改变后要重新验证，旧报告只能用来排障。预检不运行平台依赖审查、Security、真实付费上游、性能压测或部署切换。

## main 和 PR 的检查清单

| 独立作业 | 检查内容 |
| --- | --- |
| `changes` | 记录 base、head、实际检出的 SHA、运行号和适用的 PR 编号。对推送前后或 PR 两端检查空白和依赖变化，缺基线按有变化处理 |
| `dependency-review` | 只等待 `changes`。仅在 PR 依赖变化时运行，阻止 high 及以上风险 |
| `static` | `make check-fast`，含文档、工作流约束、Go 格式与 vet、Console API 类型生成、格式、类型与 lint |
| `console-unit` | 分 3 片运行全部 Vitest 测试 |
| `console-browser` | 分 4 片运行全部 SPA spec，使用独立 Vite、Chromium 和模拟管理 API |
| `go-normal` | 禁用 cgo 跑全仓，取消账本 PG 变量后补 SQLite 启停与 Relay 回归 |
| `go-race` | 两个分片各用独立 PostgreSQL。`relay` 只测 `./internal/relay`，`other` 测其余 Go 包 |
| `embedded` | 构建一次 Console，并行检查嵌入资源和构建 Gateway。用同一程序并行运行 SQLite 和 PostgreSQL 的[系统浏览器测试](system-e2e.md)及 parity |
| `scripts` | 门禁、发布自动化、第三方声明、Python E2E 单测和 Node 浏览器辅助测试 |
| `transport` | `make verify-transport`，含 Rust、套接字通信和业务 Race |
| `image` | 构建并加载 linux/amd64 镜像，断网检查版本，不推送 |

[Makefile](../../Makefile) 的 `verify-go`、`verify-console`、`verify-parity` 仍可单独使用。后两者各自重建前端。仅在同一次构建中使用 `check-embedded`、`build-gateway`、`test-parity` 等分步目标。

每台 Runner 按 CPU 配额、亲和性和内存限流。Go 每进程最多 4 个逻辑处理器，包并发、Cargo 和 Vitest 各最多 3，SPA 最多 2 个 worker，单核用 1 个。Go 测试用 `-count=1`。PR 只恢复缓存，成功的 `main` 作业可以保存。Go 按系统、架构、版本、作业和依赖摘要分键。命中缓存仍需冻结安装 Console 依赖并准备 Chromium 系统库。

## 如何判断结果

`main` 每次 push 独立验证。同一 PR 新提交取消旧运行。`ci-gate` 直接检查上表所有作业，只有明确不适用的依赖审查允许跳过。失败、取消或结果缺失都不能算通过。[发布预检](releasing.md) 只认可同一 SHA 在 `main` 的成功 push 运行和成功的 `ci-gate`，CI 不自动发布。

汇总页列出作业状态、等待时间和失败步骤。`embedded` 分别报告 SQLite、PostgreSQL 和 parity 的结果，任一失败则作业失败。`system-*` 附件只收集 `report.json` 和运行器脱敏后的日志尾。SPA 摘要区分首轮通过、重试通过和最终失败。失败时从 `web/console/test-results/` 收集 `spa-*` 附件，包含可用的 trace。两类附件保留 7 天。

[Security](../../.github/workflows/security.yml) 独立运行。按事件与路径另查适用的秘密扫描和 Go 漏洞检查。失败或结果不明时不要报告验证通过。CodeQL 仅定时或手动运行。外部 Action 固定完整提交 SHA。
