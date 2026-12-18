# 上游响应观测与 usage 规范化

> 状态：当前。response-observer-v4。

每次上游尝试只用一个观测器。Go 通用观测器或 Rust 子进程解释原始响应中的模型、服务档位、用量、错误、终态和 WebSocket 控制信号。宿主负责校验、转发、重试、连接复用、计费和持久化。观测器不修改响应，也不决定价格。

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
- [选择通用或子进程观测器](#连接器与实际上游接口)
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

计数必须是非负 `int64`，规范化结果满足缓存子项不超过输入总量、reasoning 不超过输出总量。
子项超过对应总量时，通用解析器将该子项限制为总量，并在快照中标记 `usage_clamped: true`。
usage 或必要总量缺失、已知字段损坏、负值或溢出时为 unknown，不能伪造全零或估算计数。
通用 OpenAI 解析对缺失的可选缓存/reasoning 明细保留既有零值缺省。
切换解析配置只影响使用新代际的请求，不迁移、重算或重新结算已有事实。

## 连接器与实际上游接口

`general` 使用 [Go 观测器](../../internal/upstream/observer.go)。Codex 使用连接器仓库的 Rust SDK 和供应商事件分类器。二者报告规范化事实，不能用改写后的客户端响应反推价格。Codex 图片操作的上游计数可以采用 Responses 语义，不应按客户端操作名选择另一套解析器。

HTTP 的 `Observation` 先于对应的数据块到达。WS 另用消息结束帧划分事件。[SocketObservation](../../internal/connector/socket.go) 保存该条消息的身份、控制信号和累计事实。没有变化时不能将上一条控制信号重新解释为新事件。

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

Anthropic SSE 的初始输入/缓存计数与后续累计输出计数，由 通用观测器 按尝试合并；
不是把每个 `message_delta` 的输出计数相加。
完整 usage 被拒绝后会丢弃旧的部分快照，不能用后续输出更新恢复过时输入。
该累计语义也于上述日期核对
[Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)。
自定义观测器自行合并供应商的增量计数，返回完整 `Observation` 快照。宿主替换快照，不累加快照。

## 响应侧 `service_tier` 观测

通用观测器依次检查事件中的 `/service_tier`、`/response/service_tier`、`/usage/service_tier` 和 `/message/usage/service_tier`。非流式 JSON 由 Go 观测器 扫描顶层档位，缺失时可从 `usage.service_tier` 补充。创建或进度事件可以先提供档位，终态事件的明确值可以覆盖它。

观测器 去除首尾空白、转为 ASCII 小写，并忽略 `auto`、空值和无效标识。宿主优先采用有效响应档位，否则沿用通过入口校验的请求档位。响应中的模型用于日志，不会更换请求的价格快照。

## 宿主边界

通用 HTTP 按实际载体解析 JSON 或 SSE。每个候选使用独立观察状态，不累计上次尝试的计数。拆帧与合帧不能改变结果。成功的 Responses SSE 缺少必需终态时按失败处理。超时、取消或断连不是正常 EOF，宿主不补造成功事件。

WS 每条消息只观察一次。Rust 子进程报告 Codex 终态与中断语义，Go 检查响应身份、是否可续接和是否可以归还连接。迟到的控制消息不产生新费用。客户端的[显示变换](connector-response-adapters.md)和去除 `usage.attribution` 不改变计量来源。缺失用量不同于明确为零，不能用旧计数填补无效快照。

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

Codex 的 HTTP Responses 使用 SSE。支持 Anthropic 计数语义不代表新增原生 Anthropic 路由或跨格式协议桥接。

## 验证

运行 `go test ./internal/upstream ./internal/ws ./internal/connector ./internal/ledger`。另按[本地联调](connector-plugins.md#验收边界)验证真实子进程和[双库对照](system-e2e.md)。解析成功不能替代持久入账和唯一回执证据。
