# Gateway 与连接器的工具链

> 状态：当前。沿用旧文档路径，便于原有链接跳转。

Gateway 的 Go 版本见 [go.mod](../../go.mod)。Linux 构建使用 `CGO_ENABLED=0`，同一程序支持 PostgreSQL 和 SQLite。`go test -race` 需要单独的 C 编译环境。Console 构建需要 Node 和 pnpm，运行时不需要常驻 Node 进程。

## 核对本地环境

```sh
go version
go env GOTOOLCHAIN GOOS GOARCH
go mod verify
make check-go
```

编译 Go 网关不需要 Rust、连接器源码或本机的原生 SQLite 库。Codex 使用[预编译子进程](connector-plugins.md)。只有修改连接器时，才在独立仓库按其工具链文件准备 Rust。

## 升级时同步

1. 核对 `go.mod`、`go.sum`、[Dockerfile](../../Dockerfile) 和[工作流](../../.github/workflows/)中的版本。检查 `GOTOOLCHAIN` 是否让本地编译器自动切换。
2. 按[开发环境](getting-started.md)验证禁用 cgo 的构建、race 测试、双库和 Console。依赖变更时核对发行包的许可证清单。
3. 如有跨进程协议变化，固定对应的连接器构建，重新验证握手、观测和断连恢复。Gateway 与连接器无需采用相同的工具链升级周期。

[旧版工具链记录](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/rust-toolchain-policy.md)仅适用于历史构建。
