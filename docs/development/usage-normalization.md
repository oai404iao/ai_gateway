# 上游响应观测与 usage 规范化

> 状态：当前。命令协议 4。

每次上游尝试只用一个观测器。SDK 或插件解释原始响应中的模型、服务档位、用量、错误、终态和 WebSocket 控制信号。宿主负责校验、转发、重试、连接复用、计费和持久化。观测器不修改响应，也不决定价格。

例如以下两种原始计数都表示总输入 5、缓存命中 3：

```text
OpenAI:   input=5, cached=3
Anthropic: input=2, cache_read=3
规范结果: input_tokens=5, cached_input_tokens=3
```

选择解析器必须知道实际上游接口，不能只看客户端格式或 URL。本文说明宿主契约；
供应商语义的外部链接与核对日期保留在[包含与拆分](#包含与拆分)。

## 本页内容

- [查看统一计数与 unknown](#统一计数)
- [选择通用或原生观测器](#连接器与实际上游接口)
- [理解缓存与累计计数](#包含与拆分)
- [了解响应侧 service_tier 观测](#响应侧-service_tier-观测)
- [保护终态和结算边界](#宿主边界)
- [选择验证](#验证)

## 统一计数

请求日志、计量事实与结算继续使用 `RequestUsage` 的五个字段：

| 字段 | 规范含义 |
| --- | --- |
| `input_tokens` | 完整输入总量，包含缓存读取与缓存写入部分 |
| `cached_input_tokens` | 输入总量中命中缓存的部分 |
| `cache_write_tokens` | 输入总量中写入缓存的部分 |
| `output_tokens` | 完整输出总量，包含 reasoning 部分 |
| `reasoning_tokens` | 输出总量中的 reasoning 部分 |

计数必须是非负 `i64`，规范化结果满足缓存子项不超过输入总量、reasoning 不超过输出总量。
子项超过对应总量时，通用解析器将该子项限制为总量，并在快照中标记 `usage_clamped: true`。
usage 或必要总量缺失、已知字段损坏、负值或溢出时为 unknown，不能伪造全零或估算计数。
通用 OpenAI 解析对缺失的可选缓存/reasoning 明细保留既有零值缺省。
切换解析配置只影响使用新代际的请求，不迁移、重算或重新结算已有事实。

## 连接器与实际上游接口

公共客户端 `ApiFormat` 决定入口策略和路由格式，不一定决定 usage 字段语义。
例如 Codex Images 内部消费 Responses 的 usage，因此声明的是
`open_ai_responses`，而不是由客户端 Images 格式推断。

`attempt.describe/v2` 必须为每个操作返回 `observation`。它和 `protocols` 同级，适用于该操作的全部传输。缺失、`null` 或不受支持的声明会导致预检失败，宿主不会从客户端格式或域名猜测插件的上游协议。

```json
{"observation":{"parser":"general","format":"open_ai_responses"}}
```

`general` 在宿主进程中直接调用 SDK 的 `GeneralObserver`，不逐块跨插件边界。支持 `open_ai_chat_completions`、`open_ai_responses`、`open_ai_images` 和 `anthropic_messages`。

```json
{"observation":{"parser":"native","interface":"codex.responses/v1"}}
```

`native` 需要插件额外导出 `ai_gateway_connector_observer_v1`。插件可以直接实现 `ResponseObserver`，也可以像 Codex 一样复用 `GeneralObserver`，只定制事件分类、超大帧保留字段和 WebSocket 控制信号。Codex 的 `responses` 和 `responses-ws` 使用上述原生接口，搜索和图片操作使用通用 `open_ai_responses`。五个操作均声明 `passthrough`。

原生接口的 `open` 接收操作、接口标识、实际响应载体、状态码和诊断开关。`push` 借用 HTTP 字节块或一条完整的 WebSocket 消息。原生插件能读取响应内容，必须按诊断开关和大小上限处理取证字段，不得写入凭证。`close` 只释放会话，不生成终态。详细结构和所有权见 [SDK 观测契约](../../crates/connector-sdk/docs/commands.md#response-observation)。

## 包含与拆分

OpenAI 通用解析保留输入总量，不再加一次缓存命中数。
DeepSeek 的 `prompt_cache_hit_tokens` 优先于标准嵌套缓存明细；
`prompt_cache_miss_tokens` 不额外累加到 `prompt_tokens`。
Anthropic 通用解析则使用 checked arithmetic：

```text
规范 input_tokens = 原始 input_tokens
                  + cache_read_input_tokens
                  + cache_creation_input_tokens
```

因此开头的两个示例得到相同规范计数，不会遗漏或重复计算缓存部分。
上述供应商语义于 2026-10-10 核对：
[OpenAI 缓存](https://developers.openai.com/api/docs/guides/prompt-caching)、
[DeepSeek usage](https://api-docs.deepseek.com/api/create-chat-completion/)、
[Anthropic 缓存](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)。

Anthropic SSE 的初始输入/缓存计数与后续累计输出计数，由 SDK 的 `GeneralUsageObserver` 按尝试合并；
不是把每个 `message_delta` 的输出计数相加。
完整 usage 被拒绝后会丢弃旧的部分快照，不能用后续输出更新恢复过时输入。
该累计语义也于上述日期核对
[Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)。
自定义观测器自行合并供应商的增量计数，返回完整 `Observation` 快照。宿主替换快照，不累加快照。

## 响应侧 `service_tier` 观测

通用观测器依次检查事件中的 `/service_tier`、`/response/service_tier`、`/usage/service_tier` 和 `/message/usage/service_tier`。非流式 JSON 由 `GeneralJsonScanner` 扫描顶层档位，缺失时可从 `usage.service_tier` 补充。创建或进度事件可以先提供档位，终态事件的明确值可以覆盖它。

`normalize_observed_service_tier` 去除首尾空白、转为 ASCII 小写，并忽略 `auto`、空值和无效标识。宿主优先采用有效响应档位，否则沿用最终出站请求档位。响应中的模型用于日志，不会更换请求的价格快照。

## 宿主边界

HTTP、WebSocket 和计划探测按实际载体启动观测。重试或替换路由时重新绑定插件代际和观测器，不继承上次尝试的计数。`successful_response_is_sse` 只对成功响应生效，错误响应仍可按 JSON 处理。

- **JSON**：逐块提取字段，不为观测额外缓存完整响应。通用扫描器捕获的 usage 对象上限为 2 MiB。超过上限时计数未知，不回退到先前计数。
- **SSE**：原始块可以拆开一个字段，也可以包含多个事件。通用观测器对超过 8 MiB 的帧切换到增量投影。Responses 和 Anthropic 保留选定的终态及计量字段。Chat 超大帧默认只投影模型；显式注册分类器后，按声明投影字段并调用分类器。投影范围不等于完整 JSON，定制分类器所需的额外字段要用 `with_projection_keys` 声明。正常 EOF 才处理未以空行结束的尾帧。成功的 Responses 和 Anthropic SSE 缺少必需终态时按失败处理。
- **WebSocket**：一条消息对应一次观测。无更新表示一条新的普通已解析消息，不重放上一条控制信号，也不改变计数或活动响应身份。创建、终止、中断确认和状态错误等事件要显式报告。宿主核对响应 ID，决定是否接受中断、保留连接或关闭会话。迟到的控制消息不产生新的费用。

观测使用改写前的上游输入。`response.json/v1` 和 `response.event/v1` 只负责[同格式改写](connector-response-adapters.md)。改写结果、响应事件补丁和 Responses 客户端输出中的 `usage.attribution` 清理都不是计量来源。观测不提供跨格式协议转换。

缺失用量和明确返回零不同。计数损坏时返回 `usage: null` 和 `usage_invalid: true`，不能复用旧计数。纯计量异常不截断仍能安全转发的响应。原生调用失败、快照非法或无法确认流的必需终态时，不猜测另一套语义。超时、取消或断连不是正常 EOF，宿主不补造成功事件。原始 usage 和终帧仅在开启诊断时采集，通用观测器分别限制为 64 KiB，超限则省略。

计费公式：

```text
((input - cached) × input_price
 + cached × cached_price
 + cache_write × cache_write_price
 + output × output_price) / price_unit_tokens
```

缓存写入价格仍是既有额外项，没有改成扣除写入后的另一套规则。
失败/取消请求继续零收费；成功 unknown usage 依现有结算策略处理，
不清除不确定财务状态。

Codex 的 HTTP Responses 只声明 SSE；无其他可用普通渠道时，
non-stream 请求在派发前返回 `503 no_healthy_channel`，不破坏已建立的 SSE affinity。

支持 Anthropic usage 方言不等于增加 Anthropic 数据面路由、请求转换或跨格式桥接。
系统 E2E 使用 OpenAI 兼容响应包络模拟不同 usage 方言，不宣称原生 Anthropic 转发。

## 验证

按[本地联调步骤](connector-plugins.md#验收边界)准备插件，核对每个操作的描述符和实际导出。
解析成功不能替代账本持久化和一次结算证据。

- SDK：验证 `crates/connector-sdk/src/observation.rs` 的分块、累计计数、超大帧、缺终态和错误摘要。
- 宿主：验证 `src/application/usage.rs` 的代际绑定、原始响应隔离和无效快照处理。检查原生会话在正常 EOF、取消和失败后只释放一次。
- [系统 E2E](system-e2e.md)：双后端验证相同规范计数、原始响应逐字节透传、
  独立 API Key/余额基线和一次持久结算。
- [插件职责](connector-plugins.md)、[响应适配](connector-response-adapters.md)
  与 [独立计量](independent-metering.md) 保持不同边界。
