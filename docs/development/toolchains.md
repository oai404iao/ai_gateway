# 网关、Console 与可选传输的工具链

> 状态：当前。

网关的 Go 版本见 [go.mod](../../go.mod)。Linux 发行构建使用 `CGO_ENABLED=0`，同一程序支持 PostgreSQL 和 SQLite。`go test -race` 需要 C 编译环境。Console 构建需要 Node.js 和 pnpm，版本见[开发环境](getting-started.md#准备工具)。运行时不需要常驻 Node 进程。

## 核对本地环境

```sh
go version
go env GOTOOLCHAIN GOOS GOARCH
go mod verify
make check-go
```

编译 Go 网关不需要 Rust 或本机的原生 SQLite 库。构建[可选传输服务](connector-plugins.md)需要 rustup 和 C 编译器。`make build-transport` 在 `transport/` 中运行 Cargo，使用[固定工具链](../../transport/rust-toolchain.toml)和[锁文件](../../transport/Cargo.lock)。

## 升级时同步

1. 核对 `go.mod`、`go.sum`、[Dockerfile](../../Dockerfile) 和[工作流](../../.github/workflows/)中的版本。检查 `GOTOOLCHAIN` 是否让本地编译器自动切换。
2. 按[开发环境](getting-started.md)验证禁用 cgo 的构建、race 测试、双库和 Console。依赖变更时核对发行包的许可证清单。
3. 更新 Rust 传输工具链时，核对 `transport/rust-toolchain.toml` 和 `transport/Cargo.lock`。修改本地传输协议后，配对验证 HTTP、WS、取消和断连行为，见[传输验收](connector-plugins.md#验收边界)。
