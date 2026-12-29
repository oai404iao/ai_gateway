# 查看日志、负载与用量

> 状态：当前。

用请求日志定位一次调用，用系统负载判断当前实例是否堵塞，用花费报表核对已计价的请求。三者更新节奏不同，日志可见不代表已经结算。

## 先选择视图

| 想查什么 | Console 入口与范围 |
| --- | --- |
| 当前实例 CPU、连接池或 spool 压力 | 管理区 → 系统负载（`/admin/system-load`） |
| 单次调用结果 | 个人请求日志（`/usage/request-logs`）；管理员排查其他用户时用全局请求日志（`/admin/request-logs`） |
| 个人花费、用量和活跃天数 | 个人概览（`/`）或用量报表（`/statistics`）；即使是管理员也只含本人 |
| 按用户或逻辑渠道核对费用 | 管理区 → 全局花费（`/admin/cost-statistics`） |
| 按自然日、周、月比较花费 | 花费排行榜（`/leaderboard`），所有登录用户可见 |

## 观察当前实例

系统负载页每 5 秒读取 `GET /console/v1/system/load`，不是集群汇总。Linux 提供主机与进程 CPU、内存、文件描述符等指标；不支持的字段以及首次采样的 CPU 百分比可为 `null`。

### 定位容量拒绝

遇到 `503 gateway_busy`，对比同一进程前后两次采样。先核对 `started_at`，进程重启后累计值归零。即使采样时已空闲，拒绝次数的增量仍能指出哪个限制曾经触发。`null` 或旧版本缺少的字段表示未知，不等于 0。计数不按 Key、模型或请求 ID 拆分，不能用来推算某个客户的用量。

| 资源 | 当前占用与上限 | 累计拒绝或失败 |
| --- | --- | --- |
| `runtime` 前台请求 | `in_flight_requests` / `max_in_flight_requests`，包含上传与取消后收尾。换路不重复占用。`routing_in_flight_requests` 只看已路由部分，不要相加。 | `rejected_in_flight_total`。满载跳过的定时测试轮次另计 `skipped_probe_rounds_total`。 |
| `runtime` 图片请求 | `in_flight_image_requests` / `max_image_requests`，生成和编辑合计，已包含在前台数中。 | `rejected_images_total` |
| `runtime` 解码输入 | `decoded_input_bytes` / `max_decoded_input_bytes`，HTTP JSON 和下游 WS 持有的逻辑字节。解析对象、缓冲区、转换副本与响应另占内存，实际 RSS 看 `process.resident_memory_bytes`。 | `rejected_input_total` |
| `websocket` 下游连接 | `active_downstream_sessions` / `max_downstream_sessions`，包括握手。`pool_capacity` 只限制空闲上游连接。 | `rejected_downstream_sessions_total` |
| `image_body_spool` 图片暂存 | 原件与转换件的已写 `active_bytes` 加待写 `reserved_bytes`，与 `capacity_bytes` 比较。文件系统的 `available_bytes` 尚未扣除 `min_free_bytes`。 | `storage_failures_total` 包括总量、余量和本地 I/O 失败。对应 `503 image_body_spool_unavailable`。 |

`runtime.upload_timeouts_total` 统计 HTTP 上传超时，核对 `upload_idle_timeout_seconds`。`websocket.downstream_idle_timeouts_total` 统计等待首轮或下一轮超时，核对 `downstream_idle_timeout_seconds`。两者都不是上游超时。修改上限见[实例预算](production-configuration.md#实例预算)。

### 识别取消后的收尾

客户端断开后，网关可能继续读取已派发的 SSE 或 WS 响应，等待终态或最终用量。此时 `runtime.draining_requests` 仍计入前台在途数，下游连接数却可能已归零。收尾不换路，WS 收尾连接不再回池。默认最多 2 秒、1 MiB 解码数据或 256 个事件，先到即停。原请求截止和强制停机也能提前结束收尾。`[forwarding].cancel_drain_timeout_ms` 可调整时长，设为 0 则不等待。

`runtime.drain_stops_total` 按原因累计停止次数。空对象表示尚无停止记录，对象中缺少的原因计 0。停止原因不能单独证明交付或结算成功。

- `completed`、`failed`、`incomplete`、`interrupted` 表示观察到相应终态，`usage` 表示已得到最终用量。
- `timeout`、`bytes`、`events` 表示触及收尾时长、字节或事件上限。`request_deadline`、`idle`、`shutdown` 分别表示请求截止、上游空闲或停机。
- `upstream_closed` 表示上游连接结束，`malformed` 表示协议数据异常。`interrupt_write_failed` 和 `invalid_interrupt_event` 分别表示中断发送失败和确认事件无效。

### 区分结算与日志

`accounting` 展示未隔离的意图、进程内待重试数、已标记待核对数、结算和失败计数以及准入状态。意图包含在途请求和可能遗留的记录，不等于重试积压。读库失败时意图和待核对数为 `null`。`request_log` 单独展示内存队列深度、容量、写入、丢弃和写失败计数。两个数据库视图共用连接池，不要相加。图片临时空间另计。

## 查询请求日志

个人日志只显示本人的请求，列表和详情都不提供渠道组或渠道的名称和 ID。管理员在全局日志中可以看到用户和渠道，页面不显示渠道组。

模型筛选精确匹配**用户请求的模型**，不是上游别名；例如 `public-a → provider-b` 应按 `public-a` 查。再按操作、传输协议和结果筛选。请求 ID 前缀可过滤当前结果，完整 UUID 可直接打开有权访问的详情。

| 列 | 如何解释 |
| --- | --- |
| 模型 | 第一行显示用户请求的模型，第二行显示网关向上游请求的模型，第三行显示最终尝试中上游返回的 `model`。未观察到响应模型时显示 `—`，不会用其他模型名补齐。响应模型仅用于排障，不参与路由或计费。 |
| 客户端与会话 | `client_kind` 表示识别出的应用，`session_source` 表示会话来源，`session_id` 是本次请求中[通过校验的入站会话 ID](session-routing.md#核对客户端和会话来源)。可查看和复制完整值。 |
| 模型徽章 | 思考等级来自请求白名单筛选后的 `reasoning.effort` 或 `reasoning_effort`；当最终计费的 `service_tier` 存在且不为 `default` 时显示对应 `service_tier` 徽章（如 `priority`、`ultrafast`、`flex`）。若 `requested_service_tier` 与 `service_tier` 不一致（例如上游降级 `priority → default` 或覆写），会在徽章提示与详情中同时展示。 |
| Tokens | 主数字是未缓存输入和输出总量，缓存命中与 reasoning 单列。reasoning 属于输出，不要重复相加。 |
| 耗时 | TTFT 从请求开始计到网关首次观察到文本、工具调用等有效生成增量。心跳和元数据不算输出。普通 JSON 无法单独观测首个增量，TTFT 留空。输出 TPS 为 `output_tokens / ((total_duration_ms - ttft_ms) / 1000)`。证据不足时不显示。 |
| 成本 | 使用请求时价格；`Peak` 表示请求开始时命中的 UTC 时段倍率大于 1。未计价不同于已知零费用。 |

`session_source` 为 `none` 时没有真实会话 ID，为 `ws_resume` 时仅继承了上一轮的会话身份。两种情况都不显示 ID，也不会用发给上游的值补齐。定时测试没有入站客户端，三项都为空。

会话 ID 随请求日志明文保存，不需要开启原始诊断。不要把登录凭据或 API Key 填入会话字段。分享截图、导出文件或数据库备份时注意会话 ID 的可见范围。

详情中的 `Service tier`（以及发生覆写/降级时的 `Requested service tier`）、状态码、错误代码和错误详情用于排障；网关优先记录上游错误码、消息和结构化错误详情。错误码最多 100 字节，摘要最多 16 KiB。缺失的字段才使用网关说明。成功时摘要为空。上游返回的内容不做脱敏，请注意个人请求日志和导出文件的可见范围。

模型不存在或调用方无权访问时，日志记为 `rejected / model_not_found`，不生成结算回执。已匹配规则但无健康渠道时，记为 `failed / no_healthy_channel`，按策略生成零额回执。两者都没有上游用量。

## 原始诊断与异常排查

配置 `[diagnostics].directory` 后，管理员可在全局请求日志详情或 `GET /console/v1/request-logs/{id}/diagnostics` 查看尝试摘要。超过 16 次时只保留前 15 次和最后一次。摘要不含正文或凭据，单独开启的原始诊断不脱敏。进入 Drain 的请求只保存摘要。未配置目录时不保存。

**原始响应 / 诊断** 分别显示客户端入站请求头 `request_headers` 和上游响应头 `upstream_headers`。[渠道元数据过滤](session-routing.md#过滤客户端元数据)不清理本地日志和诊断。看到原始会话或追踪头，不代表上游收到了这些值。入站请求头只排除网关鉴权用的 `Authorization`，其余值不脱敏，同名多值分行显示。旧记录和仅含摘要的记录没有 `request_headers`。下载的 JSON 也包含已采集的请求头，分享前请检查 `Cookie` 等敏感信息。

排查[会话路由](session-routing.md)时，查看诊断 API 的 `lifecycle`：

| 字段 | 如何判断 |
| --- | --- |
| `client_kind` | `other` 表示未识别应用。`conflict` 表示强信号冲突，只能使用不限客户端的渠道。 |
| `session_source` | 记录来源字段名。`none` 表示没有真实 ID，`ws_resume` 表示从 WS 精确续接继承。识别出应用也可能没有 ID。 |
| `binding_decision` | `no_session` 表示无会话，`unconfirmed` 表示本次尚未确认绑定。`bound`、`retained`、`migrated`、`locked` 分别表示新建普通绑定、沿用、迁移或确认锁定。缺少必要 ID、换路竞争、锁定渠道不可用或绑定库故障时记录对应的[会话错误码](session-routing.md#处理会话错误)。 |
| `upstream_session_mode` | 最终尝试的单头配置结果。`not_prepared` 表示未完成准备，`none` 表示未额外注入，不代表 Codex 没有适配会话，`real` 按真实会话生成，`format` 只补格式。准备好不等于已发送。 |

`excluded` 按筛选次数计数。`client_not_allowed` 表示客户端不在允许范围，`session_required` 表示缺少真实 ID，`session_locked` 表示候选不在本次必须使用的渠道内。HTTP 续接也可能限制渠道，不能仅凭排除次数判断存在永久锁。

`lifecycle` 的上述字段不记录原始 User-Agent、会话 ID、摘要或出站值。原始请求头仍可能包含 User-Agent 和会话 ID，请求体也可能含 `client_metadata.session_id`。只向有权查看原文的管理员开放诊断文件及其备份。

详细时序取最后一次尝试。Go HTTP 的 TTFB 从派发计到传输层报告首个响应字节，含响应头。完整响应头到达时间单列。Rust HTTP 只回传完整响应头，TTFB 留空。WebSocket 按本轮 create 发送到首次读取消息载荷计时。TTFE 从请求开始计到首个协议事件。生成耗时从首个有效输出计到上游终态；交付耗时从首次写入客户端正文计到交付结束，不含后续 Drain。断连后仍可能在 Drain 中观察到输出和最终用量。

- `capture_anomalies` 和 `capture_upstream_response` 默认均关闭。前者开启后可保存上游错误、流异常、用量截限或缺失时的未脱敏正文。后者开启后成功请求也会保存。要停止原文采集，请同时关闭两项或重置诊断分节。已有文件仍按保留策略清理，普通用量日志和结算不受影响。`skip_image_operations` 默认跳过图片操作，不保存 multipart 上传文件。
- 已派发请求的 JSON 正文取自渠道变换和元数据过滤后，和[请求倍率](billing.md#在-console-编辑价格)使用同一份内容。供应商还可能改写正文，因此这不是最终上游报文。未生成渠道正文时，诊断可能显示入站正文。响应体取自解压后、展示变换前；WS 帧以换行分隔。`max_response_body_bytes` 分别限制请求体和响应体，默认各 4 MiB。查看字节数、截断标记和编码后再分析原文。
- `stream_tail_bytes` 默认保留最后 64 KiB。终帧和原始用量可能因帧大小或消息上限而缺失。
- `max_total_bytes` 限制磁盘容量，`retention_days` 限制保留时间。记录异步写入，队列满或写入失败不阻断计费。没有诊断记录不代表请求未派发。

## 跟踪请求日志与结算

请求日志用于查询和排查问题，可能因存储故障而缺失。实际消费以结算记录为准。`billed_at` 来自结算回执。出现 `request_log_write_failed` 时检查数据库连接和容量；恢复写入不会补齐丢失的日志。

## 处理财务准入故障

无法登记意图或财务准入暂停时，返回 `503 accounting_unavailable`，不发往上游。WS 返回同码错误帧。检查数据库连接和磁盘，按[故障恢复](../development/independent-metering.md#故障恢复)核对遗留意图。出现 `accounting_reconciliation_required` 时，保留意图和上游证据；缺少完整终态不能据此记零、重试或退款。

## 查询花费

个人概览可选 24 小时或 7 天，从 UTC 趋势时段打开对应日志。概览和花费报表按请求模型及 API 格式分组，不因上游别名不同而拆行。用量报表按时间、API Key 和小时/天粒度查看费用；「个人使用情况」显示截至当前 UTC 日期连续 365 天的请求数与活跃天数，不含系统定时测试。

管理员在全局花费叠加用户、Key 或逻辑渠道筛选。选某渠道会计入它的全部能力，不会包含共用凭证的其他渠道。管理员请求日志分别列出选路依据与供应商明确报告的扣费来源、Credits 用量和单位。空值表示未知，不能用网关的 USD 费用推算。

## 查看花费排行榜

按 `Asia/Shanghai` 的自然日、周（周一开始）或月选择榜单，最多展示 50 名有已计价客户端请求的用户，含 USD 金额、占比、已计价请求数和 Token。后台每 15 分钟刷新快照，不是实时排名。取数基于计量事实，不等待结算，也不包含定时测试。判断榜单新旧时看快照时间，不用个人 UTC 趋势的日期边界推算。
