# 调用公共数据面

> 状态：当前。

将客户端的 Base URL 指向 Gateway `/v1`，用 Gateway API Key 鉴权。先查询当前 Key 可达的模型，再调用目标操作；第一次创建路由与 Key 见[快速开始](quickstart.md)。

```bash
curl --fail-with-body http://127.0.0.1:3000/v1/models \
  -H "Authorization: Bearer $GATEWAY_API_KEY"
```

## 选择接口

`GET /health` 无需认证，返回 `204` 仅表示进程存活。`GET /v1/models` 按有效 Gateway API Key 和[客户端范围](session-routing.md)过滤模型及 WS 能力，不要求会话 ID，也不读写绑定。列表可能包含已停用渠道提供的模型，不反映实时健康状态。每种操作都需要自己的[能力、路由与渠道授权](routing.md)。

默认响应为 OpenAI 风格的 `data[]` 列表。`client_version` 查询参数或 `originator: codex*` 等线索可触发 Codex 展示格式，但不授予 Codex 专用渠道的访问权。该格式保留 `data[]`，附加 `models[]`（含 `client_capabilities` 和已启用的 `service_tiers`），并返回 `ETag` 支持 `If-None-Match` 条件缓存（命中时返回 `304 Not Modified`）。压缩改变响应字节时会移除原 ETag。

| 操作 | 调用方式 | 传输 |
| --- | --- | --- |
| Chat Completions | `POST /v1/chat/completions` | JSON 或 SSE |
| Responses | `POST /v1/responses` | JSON 或 SSE；[Codex](codex.md) 仅 SSE |
| Anthropic Messages | `POST /v1/messages` | JSON 或 SSE |
| Gemini GenerateContent | `POST /v1beta/models/{model}:generateContent` | JSON |
| Gemini 流式生成 | `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` | SSE |
| Responses WebSocket | `GET /v1/responses` + Upgrade | 顺序发送 [`response.create`](websocket.md) |
| 独立搜索 | `POST /v1/alpha/search` | 非流式 JSON，Codex 扩展 |
| 生成图片 | `POST /v1/images/generations` | 非流式 JSON |
| 编辑图片 | `POST /v1/images/edits` | multipart 输入，非流式 JSON 输出 |

Gemini 同时接受 `/v1/models/{model}:…`，模型名写在路径中。除 Bearer 认证外，Messages 接受 `X-Api-Key`，Gemini 接受 `X-Goog-Api-Key`。请填 Gateway API Key，服务商密钥配置在上游凭证中。

## 请求字段与压缩

网关可用原始请求头[识别客户端和会话来源](session-routing.md#核对客户端和会话来源)。识别不扩大转发范围。通过准入的字段仍可能在[渠道过滤](session-routing.md#过滤客户端元数据)或[供应商适配](codex.md#会话身份与秘密保护)时删除或改写。网关不转发未列出的客户端 Header，删除未列出的顶层 JSON 字段和 multipart part；已列字段可能有明确的值限制。允许字段的嵌套结构仍由对应操作或上游解释。具体动作见[公共请求白名单](../reference/request-allowlists.md)。上游认证来自渠道凭证，不是客户端 `Authorization`。

管理员在 Console「系统设置 → 请求大小限制」调整公共请求上限，保存后对新请求生效。已有 WebSocket 的读取上限沿用握手时的 `websocket_message_bytes`，但每次 `response.create` 准入还会核对当前上限。调大后要重新连接才能读取更大的消息。

只有 `POST /v1/responses` 接受 `Content-Encoding: zstd` 的客户端 JSON。压缩输入和解压后的 JSON 均受 `request_limits.proxy_body_bytes` 限制。其他 JSON 请求使用 identity，图片编辑使用未编码的 multipart。

## 判断准入拒绝

HTTP 认证后，网关先拒绝声明长度已超单次上限的请求，再检查 Key 的已结算软额度、RPM、并发和[实例预算](production-configuration.md#实例预算)。通过后才读取正文。实例容量不足时立即拒绝，不排队，不自动换路或重放，也不把这次拒绝算成上游故障。

| 网关返回 | 客户端处理 |
| --- | --- |
| `429 concurrent_limit_exceeded` | Key 并发已满，等待在途请求结束。此次尝试仍计入 RPM。 |
| `429 rate_limit_exceeded` | Key 的 60 秒窗口已满，按 `Retry-After` 等待。 |
| `429 insufficient_quota` | 核对已结算用量与软额度。 |
| `503 gateway_busy` | 前台、图片、下游 WS 或共享输入预算已满。降低并发或缩小输入，稍后再试。 |
| `413 request_too_large` | 单次大小超限，先缩小请求。WS 消息过大也可能收到关闭码 `1009`。 |
| `408 request_body_timeout` | 上传无进展，检查客户端和代理的上传停顿。已断连时可能收不到错误。 |
| `503 image_body_spool_unavailable` | 图片原件或转换件无法写入本地暂存。请管理员检查目录权限、预算和磁盘余量。 |

RPM 按 Key 的尝试次数计算。实例在入口拒绝不扣 RPM，包括未压缩 JSON 按已知长度预约失败。通过准入后，即使分块上传或解压途中耗尽输入预算、正文格式错误、上传超时或客户端断开，也不退回这次 RPM。网关内部重试和取消后的收尾不重复计数。例如并发为 1、RPM 为 2 时，首个请求正在上传，第二次尝试被并发限制拒绝；即使首个请求已结束，同一窗口内第三次仍会触发 RPM 限制。

正文未读完就拒绝时，HTTP/1.x 客户端要准备重建连接；HTTP/2 只结束当前流。入口拒绝不登记计费意图，也不一定有请求日志。图片转换前若已登记意图，本地写盘失败按未派发收尾，不扣款。计费系统本身不可用时另见[财务准入故障](observability.md#处理财务准入故障)。

## 转发、响应与重试

无需改模型、删除字段或执行变换时，网关保留请求原始字节。

上游和客户端分别协商响应压缩。网关可以流式解码上游 `gzip, deflate, br, zstd`，再按客户端支持的编码返回非 SSE 响应。已知小于 `1 KiB` 的响应不压缩；SSE 下游与 Range 请求上游均使用 identity。不支持的上游编码返回 `502 upstream_content_encoding_unsupported`，读取中发现压缩流损坏则终止响应并记录 `upstream_body_error`。

HTTP 和 WebSocket 共用[故障转移设置](routing.md#管理故障转移自动禁用与定时测试)。准备时明确不可用的候选可以重选，不扣发送重试次数。每次换路都跨层排除已尝试的能力和上游模型组合，按新候选重建请求。明确建连失败还会跳过同一路径，资源拒绝会跳过同一受限资源。最终请求日志和费用只对应一次逻辑请求。

每次重选都要满足当前授权和客户端范围。已锁会话只能在原逻辑渠道内重试。遇到 `409` 时，请先[按错误码区分新开会话和稍后重试](session-routing.md#处理会话错误)。

- 传输断开不代表上游没有收到请求。发送结果不确定时，不要自动重放。
- 普通 HTTP 确认未发送时，可按策略换路。向上游发送请求时停滞或发完后等待响应头超时，网关不自动重发。显式配置按 4xx/5xx 状态码重试时，上游可能重复执行并收费。
- WebSocket 升级成功后，`x-codex-websocket-max-message-bytes` 响应头给出单条消息的字节上限。发送前复核凭证和额度有效期，握手后、发送前发现候选过期也可重选。上游明确拒绝握手、已发送消息或续接已有响应时不换路。
- 已派发的图片、Codex HTTP 请求、绑定原响应的续接、已向客户端交付响应或派发结果不明的请求都不自动重发。

使用 Rust 传输时，请配套更新 Gateway 和 `gateway-transport`。旧版 sidecar 不识别发送截止时间，也不能区分明确建连失败和一般未发送，可能漏掉拨号期间的过期检查或同路径排除。

## 生成或编辑图片

generation JSON 需带 `model`，使用普通 JSON 大小限制。edit 需带 `model`、一个或多个 `image`/`image[]`，可带一个 `mask`；不接受客户端 JSON/data URL 编辑。图片请求设置 `stream: true` 会在派发前返回 `400 image_streaming_unsupported`。

通用 edit 最多 64 个 part、16 张输入图和一个 mask；普通文本字段单项 `64 KiB`、合计 `1 MiB`。总请求与单个 image/mask 的上限分别由系统设置 `image_edit_body_bytes` 和 `image_edit_file_bytes` 控制。内存阈值与临时目录见 [TOML 图片缓存配置](production-configuration.md#监听器与请求体限制)。Codex edit 的限制更严，见[供应商兼容范围](../reference/openai-images.md#codex-供应商)。

无需改模型或删除 part 时通用渠道收到原始 multipart，否则网关流式重建。edit 支持 Header 变换，但若所选能力配置请求 JSON 变换则返回 `400 image_edit_json_transform_unsupported`。图片能力不参加定时测试或 Session 亲和。

## 使用独立搜索

`/v1/alpha/search` 有独立的顶层字段白名单和非流式响应头超时。`output`、`encrypted_output` 和 `results` 按上游结果转发。可以改模型别名或 Header，不能配置请求 JSON 变换，也不会添加 Responses 的 `stream` 或 `store` 字段。

其他接口的支持范围及网关错误码见[协议兼容性参考](../reference/openai-compatibility.md)。
