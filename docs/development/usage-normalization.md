# 上游 usage 规范化

> 状态：当前。按连接器代际和实际上游接口选择解析器；不改变历史事实、存储字段或计费公式。

usage 规范化把原始上游计数转成统一 token 分量，不改响应、不决定价格，也不接受响应适配器
生成的财务来源。例如以下两种原始计数都表示总输入 5、缓存命中 3：

```text
OpenAI:   input=5, cached=3
Anthropic: input=2, cache_read=3
规范结果: input_tokens=5, cached_input_tokens=3
```

选择解析器必须知道实际上游接口，不能只看客户端格式或 URL。本文说明宿主契约；
供应商语义的外部链接与核对日期保留在[包含与拆分](#包含与拆分)。

## 本页内容

- [查看统一计数与 unknown](#统一计数)
- [声明 general 或 plugin 解析器](#连接器与实际上游接口)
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
通用解析器遇到上游回报的子项计数超过对应总量时，会将其钳制（clamp）到父总量并标记 `was_clamped = true`（用于诊断观测），不再因轻微超界丢弃整条 usage。
usage 或必要总量缺失、已知字段损坏、负值或溢出时为 unknown，不能伪造全零或估算计数。
通用 OpenAI 解析对缺失的可选缓存/reasoning 明细保留既有零值缺省。
切换解析配置只影响使用新代际的请求，不迁移、重算或重新结算已有事实。

## 连接器与实际上游接口

公共客户端 `ApiFormat` 决定入口策略和路由格式，不一定决定 usage 字段语义。
例如 Codex Images 内部消费 Responses 的 usage，因此声明的是
`open_ai_responses`，而不是由客户端 Images 格式推断。

协议 3 的 `attempt.describe/v1` 可声明：

```json
{"usage":{"parser":"general","format":"open_ai_responses"}}
```

通用解析器支持 `open_ai_chat_completions`、`open_ai_responses`、
`open_ai_images` 和 `anthropic_messages`。连接器复用它时无需实现解析命令。
选择是显式的，不按 URL、供应商域名或 `cached > input` 猜测语义。
未声明 `usage` 时，宿主按该操作的 API 格式选择通用解析器。

需要专有字段解析时，插件可声明：

```json
{"usage":{"parser":"plugin","interface":"provider.interface/v1"}}
```

宿主为内置通用解析捕获至多 2 MiB（`MAX_USAGE_OBJECT_BYTES`）的原始 usage JSON 对象；使用自定义插件解析时，宿主验证插件声明了 `usage.parse/v1`，并按 ABI 上限传入至多 2 MiB（`MAX_USAGE_BYTES`）的原始 usage JSON
对象，而不是完整响应、图片、对话内容、凭证或价格。插件返回五项规范计数或
`usage:null`；输出 body 必须为空，不允许附带金额、结算或其他字段。
错误、无效计数和超限输出成为 unknown，不能回退另一种解析器。
详细类型与命令见 [SDK 契约](../../crates/connector-sdk/docs/commands.md)。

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

Anthropic SSE 的初始输入/缓存计数与后续累计输出计数，由宿主按请求合并；
不是把每个 `message_delta` 的输出计数相加。
完整 usage 被拒绝后会丢弃旧的部分快照，不能用后续输出更新恢复过时输入。
该累计语义也于上述日期核对
[Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)。
自定义解析命令接收未合并的原始 usage 对象，不承诺任意供应商的增量合并规则。

## 响应侧 `service_tier` 观测

除 token 计数外，宿主在原始响应观测阶段同步提取 `observed_service_tier` 用于最终服务档位判定：

- **提取路径**：按顺序检查 `/service_tier`、`/response/service_tier`、`/usage/service_tier` 与 `/message/usage/service_tier`（兼容 OpenAI 与 Anthropic 风格响应）。在超长 Responses SSE 帧的流式提取中，`"usage"` 选择器同样保留 `"service_tier"` 字段；非流式 JSON 经 `TopLevelUsageScanner` 扫描时，若未观测到顶层 `service_tier`，也会在捕获到的 `usage` 对象中回退读取 `usage.service_tier`。
- **非终态帧观测**：对于 Codex OAuth SSE 与 Responses WebSocket，宿主会对 `response.created` 与 `response.in_progress` 轻量提取 `observed_service_tier`；仅当返回明确档位时更新，若后续终态帧（如 `response.completed`）再次携带明确档位则覆盖，终态判定规则不变。
- **响应侧归一化**：响应侧统一经 `normalize_observed_service_tier` 处理（`trim` + 小写校验），将 `"auto"`、空值或非法值归一化为 `None`，避免覆盖实际发往上游的请求档位；仅当上游明确返回具体档位（如 `default`、`priority`、`fast`、`flex`、`ultrafast`）时才覆盖请求档位。

## 宿主边界

HTTP JSON/SSE、Responses WebSocket 与计划探测都固定所选代际和 usage 配置。
响应模式切换保留解析器，但重置请求级状态；重试或替换路由后重新选择解析器。
普通 JSON 增量扫描 usage，不为图片或其他大响应缓冲整个 body。
Responses SSE 直通时，即使完成事件超过单帧观察缓冲区，仍逐段检查 JSON，只保留有界的终态字段和 usage；大型文本或图片输出不落盘，不影响后面出现的终态或计数。超限 usage 本身仍为 unknown。
无效终态 usage 不能沿用之前的有效计数；真实终态之后不再接收新的计量摘要。

在 HTTP SSE、Responses WebSocket 与响应适配路径中，原始响应观测（`observe_usage` 与 `observed_service_tier` 提取）均在应用 `sse_event_patches` **之前**于原始上游帧上执行，确保管理员配置的响应变换不影响计费观测。规范化本身不调用响应适配命令；作为显式例外，Responses 的非流式 JSON、SSE 和 WebSocket 事件在转发给下游前会剔除 `usage.attribution`（或 `response.usage.attribution`），其余响应内容保持透传。响应适配输出仍不参与计量，且 `ResponseAdapter` 将 `service_tier` 列入受保护字段（`SseResponseAdapter` 同时校验适配前后 `observed_service_tier` 一致），防止插件篡改计费档位；
usage 解析只解释原始上游计数，不能决定路由、响应成败、价格或收费政策。
当前既有计费公式仍为：

```text
((input - cached) × input_price
 + cached × cached_price
 + cache_write × cache_write_price
 + output × output_price) / price_unit_tokens
```

缓存写入价格仍是既有额外项，没有改成扣除写入后的另一套规则。
失败/取消请求继续零收费；成功 unknown usage 依现有结算策略处理，
不清除不确定财务状态。

Codex 插件的响应模式为 `passthrough`，usage 复用
`general/open_ai_responses`。HTTP Responses 只声明 SSE；无其他可用普通渠道时，
non-stream 请求在派发前返回 `503 no_healthy_channel`，不破坏已建立的 SSE affinity。

支持 Anthropic usage 方言不等于增加 Anthropic 数据面路由、请求转换或跨格式桥接。
系统 E2E 使用 OpenAI 兼容响应包络模拟不同 usage 方言，不宣称原生 Anthropic 转发。

## 验证

先对照 `src/application/usage.rs`、SDK 描述符和插件 manifest，再检查以下层次。
解析成功不能替代账本持久化和一次结算证据。

- SDK：包含/拆分格式、数值边界、兼容默认、专有命令协商。
- 宿主：JSON/SSE/WS 原始 usage 隔离、unknown、不回退、累计状态与终态优先级。
- [系统 E2E](system-e2e.md)：双后端验证相同规范计数、原始响应逐字节透传、
  独立 API Key/余额基线和一次持久结算。
- [插件职责](connector-plugins.md)、[响应适配](connector-response-adapters.md)
  与 [独立计量](independent-metering.md) 保持不同边界。
