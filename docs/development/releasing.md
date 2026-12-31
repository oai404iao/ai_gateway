# 版本发布流程

> 状态：当前。

发布以 `main` 上的 annotated `v<version>` tag 为入口。版本准备提交须通过本地验证和 `main` 上的 `ci-gate`，再由 tag 构建验证发行产物。

## 准备版本

Go 网关首次正式发行须选用未使用的新版本号。`v0.15.3` 已指向旧 Rust 网关，不能移动或复用。版本检查通过只说明文件一致，不代表该版本可发布。

在分支上更新 `cmd/gateway/main.go` 的 `const version`、`web/console/package.json`、`docker-compose.prd.yaml` 的镜像和构建版本、`docker-compose.sqlite.yaml` 的镜像标签、`deploy/compose/env.example` 以及 `CHANGELOG.md` 的带日期条目。同步更新两份 README 和部署指南的候选版说明。

先按[测试准备步骤](getting-started.md)导出 `AI_GATEWAY_LEDGER_TEST_POSTGRES`。本地需要 Docker 与 Compose、匹配的 Go 和 Console 工具链。

```sh
VERSION="$(./scripts/gateway-version.sh)"

./scripts/check-release-version.sh "$VERSION"
./scripts/verify-release.sh "$VERSION"
```

[验证脚本](../../scripts/verify-release.sh)检查 Go 和 Console、嵌入式 UI、Compose、容器版本与随附许可证。转发变更还需按[真实上游 smoke](real-upstream-smoke.md)验证。通过后按[交付流程](getting-started.md#提交与交付)将版本准备提交推送到 `main`。

## 创建 tag

确认工作树干净、`main` 已包含版本准备提交且与 `origin/main` 一致，并用已认证的 GitHub CLI 核对 `main` 当前 SHA 的检查。获准发布后执行：

```sh
./scripts/release.sh "$VERSION" --push
```

脚本检查该 SHA 在 `main` push 上的 `ci-gate`，创建 annotated tag，并原子推送分支和 tag。不加 `--push` 只创建本地 tag。不要移动已发布的 tag；修订产物需新版本。

## 产物与检查

[Release workflow](../../.github/workflows/release.yml) 校验 tag、版本和已通过门禁的提交，再构建嵌入 Console 的发行镜像。AMD64 与 ARM64 原生 runner 分别构建并推送平台 digest。AMD64 镜像提供 Linux 归档所用二进制和第三方许可。平台构建和验证完成后，workflow 合成多架构镜像并发布 GitHub Release。公开仓库还会为镜像生成 attestation。

Linux 归档保留配置、`deploy/` 下的运行模板、用户指南和协议参考。`./ai-gateway` 与指南中的 `./bin/ai-gateway` 是同一程序。包内 Compose 只用预构建镜像。开发文档、Dockerfile 和 Makefile 留在源码仓库，归档中的源码链接指向打包提交。`SHA256SUMS` 是独立附件。[发布脚本](../../scripts/publish-github-release.sh)通过 `--notes-file` 将发布说明写入 GitHub Release 正文。

本地验证归档不创建 tag，也不上传文件。许可证生成器使用 `GOTOOLCHAIN=local`，须在 `PATH` 中优先使用构建该程序的 Go 工具链。安装 Console 依赖后，在仓库根目录运行：

```sh
make build
PATH="$(go env GOROOT)/bin:$PATH" ./scripts/package-release.sh "$(./scripts/gateway-version.sh)"
(cd target/release-package && sha256sum -c SHA256SUMS)
```

稳定版镜像标记精确版本、`major.minor`、`major` 和 `latest`；预发布版本仅标记精确版本。发布后检查 tag 和实际镜像，再在隔离环境按[生产部署](../user/production-deployment.md)验证服务启动、Console 和日志投影：

```sh
git ls-remote --tags origin "refs/tags/v${VERSION}"
docker run --rm --pull=always "ghcr.io/oai404iao/ai_gateway:${VERSION}" --version
```
