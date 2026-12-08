# 持续集成与安全扫描

> 状态：当前。

每个 PR 和 `main` push 都运行 [CI](../../.github/workflows/ci.yml)。[`ci-changed-areas.sh`](../../scripts/ci-changed-areas.sh) 按实际改动选择 docs、Rust、Console 和 image 检查；未知路径选择全部检查。`ci-gate` 汇总所选任务，是分支保护要求的检查名。

## 检查内容

| 门禁 | 验证什么 |
| --- | --- |
| 文档 | 在 `changes` 任务中验证 Markdown 链接、结构、元数据以及 diff 格式 |
| Rust | 固定工具链上的 fmt、`sqlite-backend` workspace Clippy（`main` push 另含默认 Clippy），以及 `cargo-nextest` 并行全量测试（覆盖 PostgreSQL 与 SQLite，加载并缓存[真实插件](connector-plugins.md#验收边界)） |
| Console | OpenAPI 类型漂移、格式、lint、满核组件测试、生产构建（含 `tsc -b`）及并行 Playwright 浏览器测试 |
| 系统 | [真实 Gateway、浏览器和 CLI](system-e2e.md)，单次构建后同机并行验证临时 SQLite 与 PostgreSQL |
| 镜像 | PR 仅在镜像/工具链/部署配方变更时构建并校验 `--version`；`main` 的镜像、Rust 或 Console 改动由异步预热工作流更新 AMD64/ARM64 缓存 |

[可复用质量工作流](../../.github/workflows/reusable-quality.yml) 运行代码与系统检查。PR 可恢复依赖、Playwright 与插件缓存但不写缓存。同一 PR 的新提交取消旧运行；`main` 按提交保留结果。AMD64 与 ARM64 镜像缓存由[镜像预热工作流](../../.github/workflows/release-image-cache.yml)在 `main` 上异步写入。Tag 发布复用对应 `main` SHA 的成功 `ci-gate`，不再重复跑验证任务，直接构建发布镜像与资产（见[发布流程](releasing.md)）。

## 安全与排障

PR 的 dependency review 仅在锁文件变更时检查新引入的易受攻击依赖；[Security](../../.github/workflows/security.yml) 在 PR 上运行 gitleaks 与按 `Cargo.toml`/`Cargo.lock`/`deny.toml` 门控的 cargo-deny，在每周定时与手动触发时运行 Actions、JavaScript/TypeScript 和 Rust CodeQL。外部 Action 固定到完整提交 SHA。排查时先选对应事件和提交，再打开最早失败的任务；处理具体告警见[安全告警处置](security-alert-triage.md)。

修改分类或发布自动化时，在本地运行 `scripts/test-ci-changed-areas.sh` 和 `scripts/test-release-automation.sh`。后者使用 Docker Compose CLI 与 PyYAML；所需版本见 CI 工作流。
