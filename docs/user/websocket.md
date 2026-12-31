# 使用 Responses WebSocket

> 状态：当前。

Responses WebSocket 把一条下游连接中的顺序 `response.create` 当作独立请求。增量状态依赖精确的上游连接，丢失状态时必须由客户端重发完整请求。

若希望普通 HTTP 请求（`POST /v1/responses` 或跨协议 `POST /v1/chat/completions`）在 Codex OAuth `responses` 能力上自动复用上游 WebSocket 增量连接，请在能力配置中设置 `responses_continuation`，见[配置跨协议路由、脚本与增量续接](cross-protocol-and-scripts.md#开启-responses-增量续接)。

## 开启 WebSocket

使用 Gateway API Key 对 `GET /v1/responses` 发起 Upgrade。握手按 Key 和[客户端范围](session-routing.md)检查可用的 WebSocket 路由，不占用请求的 RPM 或并发槽。管理员需开启 `responses-ws` 能力和对应模型路由，并将所属逻辑渠道授权给调用方 Key。握手不要求会话 ID，也不建立绑定。

认证通过的握手和存活的下游连接共用[实例连接名额](production-configuration.md#实例预算)。名额满时，升级前返回 HTTP `503 gateway_busy`。默认等待首轮或下一轮消息 10 分钟后断开，这个计时器不会中止正在生成的响应。调整上游空闲池不能提高下游连接上限。

Key 和客户端范围内没有可用 WS 路由时，握手返回 HTTP `426 websocket_unavailable`。升级后，普通请求的目标模型没有可用 WS 路由时，网关发送同码错误帧并关闭连接；未知或未授权模型返回 `404 model_not_found`。已锁会话另见[会话错误](session-routing.md#处理会话错误)。改走 HTTP 仍须满足绑定和对应操作的路由规则。

下游握手响应 `x-codex-websocket-max-message-bytes` 声明网关的消息上限。网关也按上游握手声明的上限检查准备好的消息。超限或上游在首条文本事件前以 1009 拒绝消息时，下游收到 Close 1009。

## 发送与计量

下游消息与 HTTP JSON 共用解码输入预算。读取消息时就可能因预算不足收到 `503 gateway_busy` 错误帧，此时尚未登记该轮 RPM。小于 8 KiB 的 `response.interrupt` 可使用单独的控制缓冲，不另占请求名额。不要在当前轮次执行期间并发发送下一轮。

每个 `response.create` 都是独立逻辑请求：

- 重新检查 API Key 是否仍有效，执行 RPM、并发和软额度准入；
- 从消息顶层 `model` 完成 Responses 路由、模型别名和请求 JSON 变换；
- 应用渠道请求 Header 变换；若最终缺失则注入
  `OpenAI-Beta: responses_websockets=2026-02-06`，再应用上游认证，然后连接或复用上游
  WebSocket；
- 将上游 Responses JSON 事件逐消息转发，Responses SSE 事件变换规则也用于同类型
  WebSocket 事件；
- 在确认本轮终态后记录 usage、计费和请求日志。普通 Responses 将 `response.cancelled` 和
  `error` 视为终态；Codex 不以 `response.cancelled` 或未知的无状态码 `error` 通知结束本轮，
  具体分类见 [Responses 事件语义](../reference/responses.md#http-与事件)。

Responses Lite 可以仅在每条 create 的 `client_metadata.ws_request_header_x_openai_internal_codex_responses_lite` 中设置字符串 `"true"`，不需要额外的握手 Header。`input` 中的 `additional_tools` 和指令消息按请求内容转发，不转换成顶层 `tools` 或 `instructions`。

收到 `response.created` 后，客户端可针对其中的响应 ID 发送一次 `{"type":"response.interrupt","response_id":"…","mode":"discard_partial_items"}`。它使用本轮已绑定的上游连接，不另行计费。开启[过滤客户端元数据](session-routing.md#过滤客户端元数据)后，中断帧只转发 `type`、`response_id` 和受支持的可选 `mode`。`response.interrupt.failed` 只表示中断未被接受，不替代原请求的终态。普通完成时网关按上游 usage 结算并释放并发槽，不等待迟到的中断确认。Codex 的 `response.incomplete` 且原因是 `interrupted` 也可以是成功终态，但中断尚未确认时仍需等匹配的确认。

若普通完成先于中断确认到达，可继续等待确认，也可用刚完成的响应 ID 发下一条 create。若中断到达网关时，上游连接已释放，网关会对刚完成且 ID 匹配的响应一次性答复 `response.interrupt.failed`。上一轮迟到的确认不会混入下一轮。

## 继续上下文或恢复连接

不带 `previous_response_id` 的完整请求不会仅因复用下游连接而固定上游。每次 `response.create` 都重新检查授权、客户端范围和[会话绑定](session-routing.md#判断能否换渠道)。锁定会话不能换渠道，严格亲和仍需命中原候选。网关选好渠道和模型后才查找可复用的连接，写入本轮消息前确认绑定。同一下游连接同时只执行一个请求。

携带非空 `previous_response_id` 的请求依赖上游保存的上下文。网关只将其交给同一 API Key 和握手身份下、最近一次成功响应 ID 唯一匹配的空闲连接，并再次检查模型、授权、凭证、目标、网络策略和最终 Header。精确续接优先于普通渠道偏好和软亲和，但不能绕过锁定、严格账号限制、额度或熔断。网络路径半开时必须新建连接试探，不能用原连接续接。

本轮未提供真实 ID 时，只有精确续接能继承原连接的会话身份。显式换成另一个 ID 不能续接。无真实 ID 时，精确续接沿用原连接的[七天窗口](session-routing.md#配置上游会话头)，独立请求用当前窗口。即使未配置额外的会话头，这条规则也适用于 [Codex 的周期身份](codex.md#会话身份与秘密保护)。轮换不会延长连接寿命。

收到网关本地的 `429 concurrent_limit_exceeded` 或 `503 gateway_busy` 时，网关没有取走续接连接，也不延长它的寿命。压力解除后可以用同一身份连回同一实例，带原 ID 再试。若等待期间连接过期或授权撤销，仍按当前状态拒绝。只有明确的本地准入拒绝才能这样判断，不能把无响应的断连当作未派发。计数规则见[判断准入拒绝](data-plane.md#判断准入拒绝)。

若找不到唯一匹配（例如空闲连接过期、轮换密钥、进程重启），网关不向新连接派发增量。收到以下错误帧后，客户端需清除增量状态，重新发送完整输入：

```json
{
  "type": "error",
  "status": 404,
  "error": {
    "type": "invalid_request_error",
    "code": "previous_response_not_found",
    "message": "Previous response was not found. Retrying the full request."
  }
}
```

连接池只记每个连接最近成功响应的 ID 摘要，不保存对话内容。一个 Session 内的上游需生成唯一的响应 ID；ID 重用时，客户端无法仅凭该 ID 区分两次响应。

上游返回 `websocket_connection_limit_reached` 或 `previous_response_not_found` 时，网关原样转发，废弃连接，不禁用渠道或清除 Session affinity。没有续接和严格绑定时，发送前候选过期可重选，明确未发送的建连故障可在允许范围内换路。握手被拒、发送结果不明或已发出 `response.create` 均不重试。握手或终帧中的认证、限流和额度拒绝与 HTTP 共用资源冷却规则。

撤销 Key 后，下一轮返回 `invalid_api_key`。已锁渠道无法服务本轮请求时，包括上游拒绝握手且没有有效业务响应，网关返回 `409 session_channel_unavailable`。此时重新连接或重发完整输入不会解锁，见[会话错误](session-routing.md#处理会话错误)。

## 配置反向代理与连接池

由于上游渠道只能在下游 Upgrade 完成并收到首条 `response.create` 后确定，上游 Upgrade 响应 Header
无法回填到已经完成的下游握手；配置的响应 Header 变换因此只适用于 HTTP Responses，WebSocket
事件变换仍正常生效。HTTP、HTTPS、SOCKS4/4a 和 SOCKS5/5h 渠道代理策略均用于上游 WebSocket 建连。
若公共 listener 前有 TLS/负载均衡反向代理，必须允许 WebSocket Upgrade，并把连接空闲和最长时限
设置得足以覆盖模型响应；网关自身仍不终止 TLS。

Codex 客户端会在握手中发送 `session-id`、`thread-id`、`x-client-request-id`、`originator` 和
User-Agent。反向代理应保留这些头，供网关识别客户端和会话。网关按最终上游握手头隔离连接池。
[上游 User-Agent](session-routing.md#固定上游-user-agent) 取决于所选渠道和供应商，不一定与客户端相同。Codex 请求形状与恢复逻辑见
[Codex Responses WebSocket 实现参考](../reference/codex-responses-websocket.md)。

系统设置中的 WebSocket 连接池参数为：

- `max_idle_connections`：进程级最大空闲上游连接数，范围 `0..=4096`，默认 `128`；`0`
  表示保留 WebSocket 转发但不复用空闲连接。
- `idle_timeout_seconds`：空闲连接保留时间，范围 `1..=3600`，默认 `300`。
- `max_connection_age_seconds`：从建连成功起算的总寿命，范围 `1..=3600`，默认 `3300`。

空闲超时和连接寿命独立设置。任一到期，连接池就淘汰空闲连接。寿命到期不会中断在途请求。

## 停机排空

进程收到关闭信号后不再接受新的 WebSocket Upgrade，立即清空空闲上游池并用 `1001` 关闭空闲下游
连接；已经在途的 `response.create` 可在 `shutdown_grace_period_seconds` 内完成，超过时限后会被
强制取消并按客户端取消记录。
