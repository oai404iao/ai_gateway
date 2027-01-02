# 计费、额度与价格

> 状态：当前。

网关以 USD 记录模型价格、请求费用、余额和 API Key 额度。金额取决于请求时的价格与可解析用量，不等同于服务商账单。

## 理解费用与额度

Key 的额度是软上限：只检查已结算金额，不为在途请求预留费用。并发或长请求可以超出上限，余额也可为负。网关不提供充值、退款或货币兑换。

只有成功且可计价的请求按用量扣费。`failed` 和 `cancelled` 的费用固定为 `0`，即使已观察到部分 usage；未知结果、无价格证据或未派发的拒绝不等于「已按零额结算」。成功请求缺少必要用量、缓存计数超过输入总量或计价溢出时，费用未知，不扣费。结算回执独立于可查询日志，删除日志不会撤销费用。核对回执见[日志与结算](observability.md#跟踪请求日志与结算)。

## 在 Console 编辑价格

在「模型配置」选择客户端模型，打开「配置价格」，选择一种计费模式。草稿只与相同计费模式的模型比价，须保存才生效。

| 模式 | 如何填写 USD 单价 |
| --- | --- |
| 按 Token | 填写每 `price_unit_tokens` 个普通输入、缓存命中、缓存写入和输出 Token 的单价。同一个输入 Token 只计一次。 |
| 按张 | 每张最终输出图片的价格。参考图和中间预览不计。 |
| 按秒 | 每秒价格。优先用上游时长，缺少时按请求耗时计，包括等待和传输。 |
| 按次 | 每个成功请求的价格。 |

升级后请检查曾手动配置的缓存写入价。它应为**完整单价**，不是相对输入价的差额。例如每百万普通输入 3 USD、写入 3.75 USD 时，写入 10,000 个 Token 只收 0.0375 USD。历史费用不变。

按需要设置以下规则：

| 规则 | 何时生效 |
| --- | --- |
| 长上下文档位 `advanced_billing.long_context_tiers` | 按严格递增的输入 Token 阈值选择。达到档位后，对**整次请求**使用该档输入、缓存命中、缓存写入价；可另设该档输出价。 |
| 服务档位 `advanced_billing.service_tiers` | 请求指定 `auto` 或未指定档位时按 `default` 校验。`default` 未配置时启用，倍率为 `1`。无效或禁用的档位在派发前返回 `400 unsupported_service_tier`。渠道不能通过 `request_json` 或 `request_headers` 注入或改写档位。上游回报具体档位时按该档位计费；省略、非法或返回 `auto` 时沿用入口校验后的档位。 |
| 请求倍率 `advanced_billing.request_multipliers` | 对渠道变换和元数据过滤后的 JSON 使用 JSON Pointer 精确匹配。供应商后续改写或生成的身份不参与匹配；**所有命中项相乘**。同一指针只能命中一个值，保存时按该指针的最大倍率与 `1` 中的较大值预检，不同指针的上限相乘。不支持 `/service_tier`，服务档位请使用 `advanced_billing.service_tiers`。 |
| 时段倍率 `advanced_billing.time_multipliers` | 按请求开始的 UTC 时间选至多一项。最多 32 个不重叠的周循环窗口；起点包含、终点不含。省略 `weekdays` 表示每天生效，跨午夜时按开始日判断。未命中倍率为 `1`，流式响应或重试跨时段不改价。 |
| 能力倍率 `billing_multiplier` | 按最终选定能力取非负倍率，默认 `1`，不按上游模型名重新选择计价模型。 |

请求倍率按 JSON 类型匹配。数字按精确十进制数值比较，数组和对象里的数字也一样。例如，`1e-7` 和 `0.0000001` 相等，但都不等于字符串 `"1e-7"`。同一指针不能重复配置等值条件。字段缺失不匹配 `null`。

开启[过滤客户端元数据](session-routing.md#过滤客户端元数据)前，请检查依赖被删字段或整个根对象的倍率。例如，General 渠道删除 `metadata` 后，`/metadata/plan` 等于 `gold` 时乘 2 的规则不再命中。即使 Codex 随后生成 `prompt_cache_key`，倍率也不会用新值匹配。

请求体中的 `auto` 仍会发往上游。它不是独立档位，不能在 `service_tiers` 中配置。旧配置中的 `auto` 条目不参与授权、定价或模型发现。编辑时请删除该条目，不要把它的倍率或开关复制到 `default`。禁用 `default` 会同时拒绝 `auto` 和未指定档位的请求。

长上下文档位只参与 Token 计价。服务档位、请求、时段和能力倍率相乘，应用到当前模式的单价。日志保留最终价格快照，之后改价不重算历史。时段倍率大于 `1` 的请求会标记 `Peak`。

使用 [DeepSeek 峰谷预设](../reference/deepseek-peak-pricing.md)时，先填谷价，再核对预设填写的高峰时段和倍率。保存前对照服务商报价。

## 导入目录价格

1. 在模型价格同步页选择 models.dev、Vercel AI Gateway 或 LiteLLM，获取预览。核对计费单位和上下文档位。来源没有提供可用档位时，保留本地档位并换算到每百万 Token。不能精确换算的模型不列入预览。
2. 确认批量应用。API 调用须带回每个条目的 `provider_id`、`model_id` 和 `preview_token`。所选目录项或其预览字段变化，或本地模型在预览后被创建、修改、删除，均返回 `409`，整批不写入。重新预览、核对后再提交。
3. 检查可选服务档位。若目录中 `experimental.modes.*.provider.body.service_tier` 具有合法档位 ID 且对输入、缓存和输出使用统一正倍率，导入会生成 `advanced_billing.service_tiers` 条目。导入会跳过 `auto`，不额外插入未声明的 `default`。无法表达档位时仍可导入基础价格。更新只刷新同名档位的倍率，保留已有档位的启停与说明、其他本地档位、本地请求倍率及管理员设置的 UTC 时段。

同步将 [Vercel 目录](https://ai-gateway.vercel.sh/v1/models)和 LiteLLM 的[阈值](https://github.com/BerriAI/litellm/blob/main/litellm/cost/shared/rate_keys.py)与[分段规则](https://github.com/BerriAI/litellm/blob/main/litellm/cost/shared/tiered_pricing.py)换算成网关的「达到即生效」。LiteLLM 的生成和编辑模型优先取 `output_cost_per_image`，缺少时才取其[按张计价器](https://github.com/BerriAI/litellm/blob/main/litellm/cost/shared/image_pricing.py)也按张数计算的 `input_cost_per_image`。网关不自动叠加分辨率、输入媒体或缓存有效期的附加规则。以上目录口径核对于 2026-12-30。

## 核对结果

在个人或管理员请求日志详情中，按张、按秒和按次的请求会显示计费数量和当次有效单价。`billing_mode` 表示模式，`billable_units` 是数量，`flat_unit_price` 是单价。实际扣款看回执 `charged_amount`，不要用试算代替回执。详见[统计范围与时间口径](observability.md#查询花费)。
