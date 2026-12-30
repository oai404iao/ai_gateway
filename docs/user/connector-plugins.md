# 选择供应商和传输方式

> 状态：当前。

在「上游接入」选择供应商。OpenAI 兼容服务用 `general`，[Codex 账号](codex.md)用 `codex`。两者都内置在 Go 网关，默认不需要额外进程。凭证的 `provider_kind` 必须与接入一致。

## 选择 Go 或 Rust

在「系统设置 → 上游传输与超时」选择默认传输 `upstream.default_transport`，新库使用 `go`。无凭证渠道和选择「系统默认」的凭证随它切换。在凭证上明确选择 `go` 或 `rust` 后，更改系统默认值不会影响这份凭证。

同一凭证上的 HTTP、SSE、WebSocket 转发、定时探测、渠道模型发现、令牌刷新和额度查询或重置使用相同的传输实现。接入仍指定目标和超时。传输选择不改变出站代理，也不影响外部价格目录同步。

例如，系统默认为 Go，账号 A 选择 Rust，账号 B 选择系统默认。即使两个账号绑定同一接入，A 的转发和维护都用 Rust，B 都用 Go。切换默认传输后，B 和无凭证渠道一起切换。传输变化可能使已有 [WebSocket 续接](websocket.md#继续上下文或恢复连接)失效。

创建凭证时省略 `transport_kind` 或传 `null` 表示继承。编辑凭证时省略保留原值，传 `null` 恢复继承。重新授权和导入时还未匹配到账号，见 [Codex 连接规则](codex.md#识别凭证状态)。从旧版升级前，请先[检查混用的传输方式](upgrades.md#升级前检查传输方式)。

## Codex 设置

Codex 接入始终使用这里的 User-Agent，不使用[逻辑渠道的上游 User-Agent](session-routing.md#固定上游-user-agent)。未保存过 Codex 设置时使用内置默认值。保存 Codex 设置时，User-Agent 不能为空。

在 Console 的 **System → Codex identity** 编辑客户端版本、`originator`、User-Agent、合成工作区路径和 Git 远端地址。保存时按提示重新验证管理员密码。若其他管理员已保存更改，请重新加载后再编辑。若收到 `settings_committed_reload_failed`，设置已保存但未在当前实例生效。先核对已保存的版本和重载错误，不要直接重复提交。

## 可选的 Rust 传输

网关发行包和镜像不含传输程序。在 Linux 上安装 rustup 和 C 编译器，从与网关同版本的源码根目录运行 `make build-transport`，将 `bin/gateway-transport` 单独安装到目标主机。

1. 在网关所在主机准备专用运行目录，只允许受信任的服务账户写入。传输服务能看到上游凭证、代理认证和请求内容。限制套接字访问，不要记录原始流量。
2. 单独运行与网关配套的 `gateway-transport /run/ai-gateway/transport.sock`。网关不启动或重启它。使用其他路径时，在网关 TOML 指定绝对路径并重启网关：

   ```toml
   [transport]
   socket = "/run/gateway-transport/transport.sock"
   ```

3. 使用 Compose 时，让宿主机服务监听 `$AI_GATEWAY_TRANSPORT_DIR/transport.sock`。在 Compose env 文件中设置 `AI_GATEWAY_TRANSPORT_DIR` 为专用目录的绝对路径。容器使用上面的 TOML 示例。在 `-f docker-compose.prd.yaml` 或 `-f docker-compose.sqlite.yaml` 后追加 `-f docker-compose.transport.yaml`。该覆盖文件只读挂载目录，不包含服务。确认容器内网关用户能进入目录并连接套接字。
4. 先用隔离的模拟上游验证连接，再为凭证或系统默认传输选择 `rust`。连不上时，网关不会把该凭证切回 Go。请核对服务状态、路径和权限。断开连接不能证明请求未送达，尤其不要直接重复刷新令牌或重置额度。

停用服务前，先把系统默认传输和明确指定 Rust 的凭证切回 `go`，等待在途请求和 WebSocket 会话结束。
