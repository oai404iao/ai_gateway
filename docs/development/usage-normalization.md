# 上游响应观测与 usage 规范化

> 状态：当前。response-observer-v4。

每次上游尝试只用一个观测器。Go 中的供应商观测器解释原始响应中的模型、服务档位、用量、错误、终态和 WebSocket 控制信号。宿主负责校验、转发、重试、连接复用、计费和持久化。观测器不修改响应，也不决定价格。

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
- [选择供应商观测器](#供应商与实际上游接口)
- [理解缓存与累计计数](#包含与拆分)
- [了解响应侧 service_tier 观测](#响应侧-service_tier-观测)
- [保护终态和结算边界](#宿主边界)
- [选择验证](#验证)

## 统一计数

请求日志、计量事实与结算继续使用 `ledger.Usage` 的五个字段：

| 字段 | 规范含义 |
| --- | --- |
| `input_tokens` | 完整输入总量，包含缓存读取与缓存写入部分 |
| `cached_input_tokens` | 输入总量中命中缓存的部分 |
| `cache_write_tokens` | 输入总量中写入缓存的部分 |
| `output_tokens` | 完整输出总量，包含 reasoning 部分 |
| `reasoning_tokens` | 输出总量中的 reasoning 部分 |

计数必须是非负 `int64`，缓存读取与写入之和不得超过输入总量，reasoning 不得超过输出总量。
缓存超限时，解析器先限制读取量，再把写入量限制在剩余输入量内，并标记 `usage_clamped: true`。
计费字段被截限、必要总量缺失、负值或溢出时，保留可用计数并标为 `partial`，无法提取时记 `missing` 或 `invalid`。部分计数的零占位仅供展示，成功请求金额未知，不扣费。仅展示的 reasoning 子项截限不改变计价。
通用 OpenAI 解析对缺失的可选缓存/reasoning 明细保留既有零值缺省。
切换解析配置只影响使用新代际的请求，不迁移、重算或重新结算已有事实。

## 供应商与实际上游接口

`general` 使用 [Go 观测器](../../internal/upstream/observer.go)。Codex 使用内置的供应商事件分类器。二者报告规范化事实，不能用改写后的客户端响应反推价格。Codex 图片操作的上游计数可以采用 Responses 语义，不应按客户端操作名选择另一套解析器。

HTTP 按上游响应流增量观察。WS 按消息区分身份、控制信号和累计事实，不能将上一条控制信号重新解释为新事件。

## 包含与拆分

OpenAI 通用解析保留输入总量，不再加一次缓存命中数。Chat 按 `prompt_tokens` 和 `completion_tokens` 记录总输入和总输出。缓存命中优先读 `prompt_cache_hit_tokens`，其次读 `prompt_tokens_details.cached_tokens`。两者都缺省时，计量按零命中处理，不从未命中数反推。

上游提供的 `prompt_cache_miss_tokens` 不能超过 `prompt_tokens`。如果还提供了命中数，网关采用的命中数与未命中数之和必须等于 `prompt_tokens`。总量完整但缓存明细违反上述条件时，网关仍交付响应，将用量标为 `partial`，不按这份用量计价。

转给 Messages 客户端时，网关可以用总输入减去未命中数来展示缺省的命中数。若上述缓存明细矛盾，转换后的用量会省略 `input_tokens` 和 `cache_read_input_tokens`。这些展示值不参与计价。

[DeepSeek Chat](https://api-docs.deepseek.com/zh-cn/api/create-chat-completion/) 的 `reasoning_tokens` 和 `safety_tokens` 是输出明细，[联网工具](https://api-docs.deepseek.com/zh-cn/guides/web_tools/)的 `server_tool_use` 是调用次数，都不另加到总量。正常 SSE 的用量与 `finish_reason` 同帧，观测器也接受 OpenAI 风格的 `choices:[]` 汇总。多份最终汇总以后到的为准，不累加。以上 Chat 语义核对于 2026-12-31。

HTTP `200` 中的 `error`、Chat 的 `finish_reason: aborted` 或 `insufficient_system_resource` 都表示生成失败。即使观测到最终用量，或随后收到 `[DONE]`，也不会改判为成功。

Anthropic 通用解析则使用 checked arithmetic：

```text
规范 input_tokens = 原始 input_tokens
                  + cache_read_input_tokens
                  + cache_creation_input_tokens
```

因此开头的两个示例得到相同规范计数，不会遗漏或重复计算缓存部分。
上述供应商语义见：
[OpenAI 缓存](https://developers.openai.com/api/docs/guides/prompt-caching)、
[Anthropic 缓存](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)。

Anthropic SSE 的初始输入/缓存计数与后续累计输出计数，由通用观测器按尝试合并；
不是把每个 `message_delta` 的输出计数相加。
完整 usage 被拒绝后会丢弃旧的部分快照，不能用后续输出更新恢复过时输入。
参见 [Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)。
自定义观测器自行合并供应商的增量计数，返回完整 `Observation` 快照。宿主替换快照，不累加快照。

## 图片与流式结束

以下口径核对于 2026-12-30。观测器只读取原始响应，按协议识别结果，不按请求的 `n`、输入图片数或图片 Token 数估算张数。大响应逐个处理输出项，不保留整张图片。

- [OpenAI Images](https://developers.openai.com/api/reference/resources/images/methods/generate/) 和[编辑接口](https://developers.openai.com/api/reference/resources/images/methods/edit/)按 `data[]` 中带 `b64_json` 或 `url` 的结果计数，同一项只算一次。[OpenRouter](https://openrouter.ai/docs/guides/overview/multimodal/image-generation) 的兼容接口也可用 `prompt_tokens` 和 `completion_tokens` 报告用量。上游使用 SSE 时，只计生成或编辑的完成事件，不计预览。公共 Images 入口仍不接受 `stream: true`。
- [Responses 图片工具](https://developers.openai.com/api/docs/guides/tools-image-generation)只计最终 `output[]` 中带 `result` 的 `image_generation_call`，不重复统计中间事件。
- [Gemini GenerateContent](https://aistudio.google.com/api-reference/generate-content/stream-generate-content)按 `candidates[].content.parts[]` 中含数据且 MIME 为 `image/*` 的 `inlineData` 计数。[思考过程](https://aistudio.google.com/docs/image-generation#thinking-process)中标有 `thought: true` 的中间图片不计。

Gemini 输入为 `promptTokenCount + toolUsePromptTokenCount`，缓存已包含在 prompt 中。输出为 `candidatesTokenCount + thoughtsTokenCount`。上游提供 `totalTokenCount` 时，须与输入和输出之和一致。没有生成内容的拦截响应可以省略零计数。

[Google SDK](https://github.com/googleapis/python-genai/blob/main/google/genai/_extra_utils.py)按累计快照处理流式用量。无内容的结束标记不清除已有计数。网关在看到结束原因或拦截结果并正常读到 EOF 后，才确认最新快照。若快照后还有新内容，或输入、输出、缓存命中数发生回退，须等完整快照才能计价。网关仍交付上游响应。

## 响应侧 `service_tier` 观测

观测器检查事件、`response`、`message` 及其 `usage` 中的 `service_tier`。去除首尾空白后先校验 ASCII 标识，再转为小写。未提供明确档位时沿用已观测的档位，否则回退到请求档位。响应中的模型只用于日志，不会更换请求的价格快照。

Codex 同帧档位冲突或标识无效时，不能据此计价。后续帧给出明确且一致的档位才能解除该状态，缺失、`null` 或 `auto` 不算覆盖。多份用量的输入、输出、缓存读取和缓存写入必须一致；仅 reasoning 明细不同不影响计价。

## 宿主边界

通用 HTTP 按实际载体解析 JSON 或 SSE。每个候选使用独立观察状态，不累计上次尝试的计数。拆帧与合帧不能改变结果。成功的 Responses SSE 缺少必需终态时按失败处理。超时、取消或断连不是正常 EOF，宿主不补造成功事件。

WS 每条消息只观察一次。Codex 观测器报告 Codex 终态与中断语义，Go 检查响应身份、是否可续接和是否可以归还连接。迟到的控制消息不产生新费用。客户端的[显示变换](relay-boundaries.md#响应处理顺序)和去除 `usage.attribution` 不改变计量来源。缺失用量不同于明确为零，不能用旧计数填补无效快照。

普通输入、缓存读取和缓存写入分别按各自的完整单价计费。计费公式、金额未知与策略零费用的区别见[终态和金额](independent-metering.md#终态和金额)。

Codex 的 HTTP Responses 使用 SSE。使用[跨协议路由](../user/cross-protocol-and-scripts.md#显式跨协议路由)时，观测器按实际的上游协议计量，不读取转换后交付给客户端的用量。

## 验证

运行 `go test ./internal/upstream ./internal/ws ./internal/provider/... ./internal/ledger`。另按[本地联调](connector-plugins.md#验收边界)验证可选传输和[双库对照](system-e2e.md)。解析成功不能替代持久入账和唯一回执证据。
