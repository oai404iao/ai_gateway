# Responses API 参考

> 类型：外部参考与网关兼容边界。
>
> 最近核对：DeepSeek 2026-12-31，OpenAI 2026-08-04。
>
> 权威来源：[Create a model response](https://developers.openai.com/api/reference/resources/responses/methods/create)、
> [Streaming API responses](https://developers.openai.com/api/docs/guides/streaming-responses)、
> [WebSocket mode](https://developers.openai.com/api/docs/guides/websocket-mode)、
> [DeepSeek Responses API](https://api-docs.deepseek.com/zh-cn/api/create-response/)、[DeepSeek Responses 指南](https://api-docs.deepseek.com/zh-cn/guides/responses_api/)。

## 选择传输

| 需要 | 客户端入口 | 网关操作 |
| --- | --- | --- |
| 一次 JSON 或 SSE 调用 | `POST /v1/responses` | `responses` |
| 顺序交互和连接级增量上下文 | `GET /v1/responses` Upgrade | `responses-ws` |

两者都属于 `open_ai_responses`，要分别配置操作能力与模型路由。普通 HTTP 支持非流式请求；[Codex 订阅后端](codex-oauth-connect.md)要求 SSE。

## 最小请求

```bash
curl "$GATEWAY_BASE_URL/v1/responses" \
  -H "Authorization: Bearer $GATEWAY_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"your-client-model","input":"Reply with OK."}'
```

`GATEWAY_BASE_URL` 不含 `/v1`。增加 `"stream":true` 可请求 SSE；请求会产生正常调用费用。
WebSocket 在握手中使用同一 Gateway Bearer Key，连接后发送：

```json
{"type":"response.create","model":"your-client-model","input":[{"role":"user","content":"Reply with OK."}]}
```

等本轮终态到达后再发送下一条 create。

## 外部接口关键语义

Responses 以 `model`、`input` 为核心，instructions、tools 和结构化输出依模型能力而定。
非流式返回 Response 对象；SSE 返回有类型的事件，不能把每个 `data:` 当文本 delta。
核对时成功流通常包含 `response.completed`，失败可能包含 `response.failed`。

OpenAI WebSocket 模式发送 `response.create` 并接收 Responses 事件对象，一次只能有一个
Response 在途。`previous_response_id` 的增量缓存属于具体连接，断线后不可假定仍存在；
核对时官方连接最长 60 分钟。其他上游须单独确认这些约束。

### DeepSeek 多轮对话

DeepSeek 的 [HTTP Responses 接入](../user/cross-protocol-and-scripts.md#接入-deepseek-并回填历史)是无状态的。`input` 和 `instructions` 至少提供一个。多轮对话用数组保存 `input`，每轮依次追加 `output` 中的所有项，再追加函数结果或新问题。不要用 `previous_response_id` 代替历史。

- 明文思考在 `reasoning` 项的 `content` 数组中，块类型为 `reasoning_text`。保留整项，不能只回传 `output_text`。联网时还要原样保留 `web_search_call` 及其 `signature`。
- SSE 分别用 `response.reasoning_text.delta` 和 `response.output_text.delta` 传递思考与正文。读到 `response.completed`、`response.incomplete` 或 `response.failed` 后检查终态和 `response.usage`。若生成了会话标题，从终态事件的 `response.title` 读取。不要等待 `[DONE]`。

## ai-gateway 行为

### HTTP 与事件

- HTTP 请求与 WS `response.create` 分别检查顶层白名单；未知字段在入口静默删除，允许字段内部由上游或供应商解释。`response.interrupt` 控制帧不接受额外字段。
- 默认按原生协议转发。模型别名只改顶层 `model`，请求体无改动时保留原始字节。
- [显式跨协议路由](../user/cross-protocol-and-scripts.md#显式跨协议路由)可在 HTTP Responses 与 Chat、Messages 或 Gemini 之间双向转换请求和 JSON、SSE 响应。例如，转入 Chat 时，`input` 转为 `messages`，明文思考写入 `assistant.reasoning_content`。指定非空 `previous_response_id` 时只走原生 Responses。`responses-ws` 不参与跨协议转换。
- HTTP `Content-Encoding: zstd` 在大小限制内解码后才检查策略；其他 JSON 操作不因此获得 zstd 入口。
- Responses HTTP 操作能力可显式选择出站 zstd：只编码适配后的最终 HTTP Responses JSON，
  不用于 WS、search 或 Images。
- 原生 JSON/SSE 默认逐块转发；若响应包含 `usage.attribution`（或事件中的 `response.usage.attribution`），网关会在发往下游前仅剔除该字段，未出现时保持零改写快路径。Responses SSE 规则按事件类型选择；WS 可使用相同事件选择器和
  JSON patch，但没有 SSE 文本 envelope。
- 内置 Responses usage 支持 `input_tokens`、`output_tokens`、缓存命中/写入和 reasoning
  细分；供应商解析见[usage 规范化](../development/usage-normalization.md)。
- `response.completed` / `response.failed` 可在 EOF 前确定日志终态。2xx SSE 在没有终态时结束，仍按上游响应体错误记日志，不向流中补写成功或失败事件。
- Codex 流的无状态码 `error` 按错误码区分：例如额度耗尽或过载可结束本轮，未知通知和 `response.cancelled` 仍转发，但不终结请求，也不提供计费用量。
  `response.incomplete` 的原因是 `interrupted` 时与 `response.completed` 一样检查完成对象：`id` 必须是字符串，若提供 `end_turn`，其结构也必须有效。usage 或 usage metadata 缺失或损坏只影响计量，不改变合法终态。其他 incomplete 原因不记为成功。客户端的重试建议不授权网关重放请求。

### WebSocket 状态与复用

每条 `response.create` 独立鉴权、准入、选路、记录用量和计费。完整输入按路由选择上游；增量输入只发给同一会话、最近成功响应 ID 匹配且仍符合授权的上游连接。无法命中时返回 `404 previous_response_not_found`，客户端应清除增量状态，发送完整请求。

`websocket_connection_limit_reached` 和 `previous_response_not_found` 是状态恢复信号：原样转发错误，废弃连接，不禁用渠道。消息发出后不自动重试。客户端收到握手 `426` 或升级后的同码错误帧时，是否改用 HTTP 由客户端决定。

启用条件、Header、消息大小、连接池与超时见[使用 WebSocket](../user/websocket.md)。Codex 选择增量、处理中断和回退的条件见[客户端参考](codex-responses-websocket.md)。
