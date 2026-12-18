# Codex 子进程与本地协议

> 状态：当前。仅 Codex 需要独立程序，`general` 随 Go 网关构建。

Go 网关负责客户端认证、凭证范围、选路、计量和数据库写入。Rust 连接器负责供应商协议、OAuth 网络操作、代理连接、TLS、上游 HTTP 和 WebSocket。连接器不接收客户端 API Key，也不计算价格。部署步骤见[安装连接器](../user/connector-plugins.md)。

## 启动与校验

[进程管理器](../../internal/connector/client.go) 打开 `[plugins].executable`，拒绝符号链接、非常规文件、属主不符或允许组和其他用户写入的文件。它将可执行文件的 SHA-256 与 `[plugins].sha256` 比较，再通过已验证的文件描述符启动进程。两个配置项都省略时，网关不启动子进程。

连接器与网关同 UID，能看到上游凭证。独立进程不构成安全沙箱。摘要只证明文件与指定内容一致，不能证明来源可信。不要单独启动服务，也不要通过 Console 安装程序。

## 请求与响应

进程管理器在私有目录创建 Unix 套接字路径，连接双方校验对端身份。握手检查版本和操作列表。每次 HTTP 尝试或控制命令使用独立连接。每条上游 WS 连接对应一个专用的[本地会话](../../internal/connector/socket.go)。

帧以大端 `u32` 表示后续长度，包含一个类型字节。控制帧最多携带 256 KiB，数据块最多 64 KiB。HTTP 先传请求元数据，再传请求体和结束标记。Rust 在相应响应数据之前发送变更的观测快照，WS 另有消息结束标记。帧损坏或派发后丢失连接时，网关不能推断上游未收到请求。保留日志意图待核对，不自动重发。

## 设置与切换

[插件管理 API](../../internal/pluginadmin/) 提供只读进程状态、设置描述和设置编辑。更新时复核管理员身份、一次性再认证和版本。设置由子进程解释和校验，Go 在事务中保存 `plugin_settings` 与脱敏审计，再发布运行快照。更换二进制需要成对更新路径和摘要并重启网关。

## 验收边界

在 [ai-gateway-connectors](https://github.com/oai404iao/ai-gateway-connectors) 仓库运行 `make check` 和 `make verify-child`。该仓库的 `docs/child.md` 记录帧、控制命令和归档验证。Gateway 仓库只需要受信任的预编译程序。

```sh
export GATEWAY_TEST_CONNECTOR=/absolute/path/to/codex-connector
go test -count=1 -race ./internal/connector ./internal/ws ./internal/relay ./internal/pluginadmin
```

未设置环境变量时，依赖真实进程的用例跳过。回环测试覆盖流式响应、续接、中断、子进程中断和设置，不证明供应商账号可用。
