# 内置供应商与可选传输

> 状态：当前。

Go 网关在编译时注册 `general` 和 `codex`。供应商决定如何表达请求和解释结果，传输决定如何连接上游。[两项配置](../user/connector-plugins.md)相互独立。两种供应商都能使用进程内的 Go 传输或独立的 Rust 传输服务。网关不启动、重启或监管 Rust 服务。

转发时，供应商准备协议消息，不自行发送请求。这样网关能在发送前统一检查目标、请求头和派发许可，并根据传输结果判断能否安全换路。

## 注册一个供应商

在 `internal/provider/` 下实现供应商接口。`Descriptor` 声明 ID、显示名和每个操作的凭证类型、匿名权限、流式要求、重试和会话策略。ID 匹配 `^[a-z][a-z0-9_-]{0,63}$`。在 `internal/provider/builtin` 静态注册一次。未注册的供应商保留配置和凭证，但不参与调度，也不会转为 `general`。

按需实现 OAuth、额度读取、额度重置、模型发现、凭证导入或设置校验接口。注册表从接口推导维护能力。供应商声明固定维护目标，网关校验并注入限定目标的发送器。OAuth 凭证的 `provider_data` 由供应商解析为快照内的私有数据。示例见 [providertest](../../internal/provider/providertest/)。

## 一次尝试

1. 网关按[请求计划](architecture.md#从请求到上游)选择候选，把渠道、凭证和代理信息交给转发器。转发器应用管理员配置的变换。
2. `Provider.Prepare(ctx, input)` 生成最终的 `*http.Request`，包含目标、协议头和认证。网关复核目标和请求头，为本次尝试取得派发许可后再调用传输。供应商不读库、不选路，也不创建自己的网络客户端。
3. 网关解码响应，供应商解析原始响应或 SSE 事件。[计量](usage-normalization.md)使用显示变换前的事实。网关决定重试、熔断、连接复用和结算。

WebSocket 通过 `Dialer.Dial` 建连。传输读写消息，供应商解释事件与控制信号，网关管理连接池、续接和每条请求的准入。

## 维护与设置

网关调度令牌刷新、额度操作和模型发现，向供应商注入 `http.RoundTripper`。供应商准备请求并解析结果。并发控制、凭证存储和[轮换结果不确定时的处理](sqlite-codex.md)留在网关。

转发、探测和维护通过 `forwarding.Settings.TransportKind` 选择传输。优先使用凭证的 `transport_kind`，未设置或无凭证时读取 `upstream.default_transport`。后台任务不查找关联接入。首次授权或导入按本次提交的选项解析。连接池仍按用途隔离。探测版本和连接身份包含实际传输方式，切换系统默认值不会使显式指定传输的渠道失效。

仅切换 Go/Rust 不改变凭证的认证材料或额度归属，因此不更新额度快照依赖的凭证 revision。模型发现用同一条查询读取令牌、代理绑定和传输选项。领取令牌刷新或额度重置任务时，网关在写事务内核对代理绑定和实际传输方式；准备好的发送器已过期时不派发。

管理员通过 `GET /console/v1/system/providers` 查看供应商、操作限制和维护能力。读取 `/console/v1/providers/{provider}/settings` 时保留 ETag。保存前向 `/console/v1/providers/reauth` POST 管理员密码，再向设置地址 PUT 完整设置，携带 `If-Match` 和 `X-Provider-Authorization`。授权绑定当前会话，五分钟内仅可用一次。设置存入 `provider_settings`。请求格式见 [Console OpenAPI](../openapi/console-v1.yaml)。

## 传输失败

Rust 服务通过 Unix 套接字接收方法、URL、头、数据流、代理、超时和池范围。它不解释供应商 JSON，不注入认证，不跟随重定向，也不执行应用层重试。流式传输须传递背压和取消。

`PrepareFailed` 不消耗发送预算。默认 `NoReplay` 禁止重放，`StrictAffinity` 禁止放弃已有绑定。即使操作允许提交前重试，网关仍须核对请求体、会话、提交状态、发送预算和候选。

`NotSent` 表示确认未发送，是否换路仍由网关决定。`Uncertain` 表示无法确认是否发送，不能当作未发送。`Responded` 表示已收到响应，不等于业务成功或计量完整。流中断不能合成成功终态。

## 验收边界

```sh
go test -race ./internal/provider/... ./internal/transport ./internal/relay ./internal/ws ./internal/provideradmin
```

运行 `make verify-transport` 可构建 `bin/gateway-transport`，检查 Rust 格式、Clippy 和测试，再用该程序跑 Go 的传输契约和 `TestSubscription`。测试自行启动临时套接字，不需要常驻服务。

单独调试时，设置 `GATEWAY_TRANSPORT_BIN` 为本地 Rust 可执行文件绝对路径，运行 `go test -count=1 -v ./internal/console -run ^TestSubscription$`，可用临时 SQLite 和本地上游检查注册、OAuth 登录、双传输转发和结算。未设置时只测 Go。按[系统测试](system-e2e.md)准备模拟上游，用 `--transport-socket` 指定已启动的测试服务。不要使用生产套接字或真实凭证。
