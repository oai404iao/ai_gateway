# 网关架构

> 状态：当前。

`ai-gateway` 是一个 Go 进程，可选用独立的 Rust 传输服务。公共监听器用 API Key 接受 LLM 请求，Console 监听器用 JWT 管理账户、路由和凭证。二者通过不可变配置快照衔接：控制面发布配置，转发路径在内存中鉴权和选路。

同一数据库只允许一个 Gateway 实例运行。PostgreSQL 用[专用连接持有会话级运行锁](../../cmd/gateway/postgres.go)，[失锁时停止派发](../../cmd/gateway/startup.go)。Linux 上的 [SQLite](sqlite-backend.md) 独占数据库目录和文件。

## 配置与授权

[TOML](../../config.example.toml) 指定监听器、数据库、传输套接字路径和本地存储。模型、路由、渠道、授权和动态运行策略存入数据库。Console SPA 可随二进制嵌入，只在 Console 监听器提供，见[前端架构](console-ui.md)。

| 对象 | 决定什么 |
| --- | --- |
| 上游接入 | 供应商、目标 URL 和超时 |
| 凭证 | 上游身份、传输方式、出站代理、可用目标范围和生命周期 |
| 逻辑渠道 | 绑定接入与凭证，是 Key 授权的单位 |
| 操作能力 | 该渠道可处理的操作、上游模型和请求策略 |
| 客户端模型 | 客户端请求中的模型名及其价格 |
| 模型的操作规则 | 按优先级排列的层；每层显式列出能力、上游模型和权重 |

Key 可直接选择渠道，也可选择组，由快照展开为该组的当前成员。成员变化影响授权，但不会向模型规则添加候选。`/v1/models` 显示此 Key 可达且有匹配上游模型的客户端模型。计费使用客户端模型的价格规则和最终候选的倍率。

Console 提交配置后，网关读取数据库并发布完整的 `routing.Snapshot`。周期重载也只刷新当前进程的快照。RPM、并发、被动健康、Session 亲和和 WebSocket 连接池保存在进程内。详见[上游实体与路由](upstream-identity-capabilities.md)及[控制面提交与发布](database-architecture.md#控制面提交与发布)。

[协议适配层](../../internal/protocol/)维护操作与格式的对应关系、模型发现分页、探测报文和流式事件选择器。凭证认证和出站请求由供应商实现，原始响应用量由[响应观测器](usage-normalization.md)提取。

## 从请求到上游

一次逻辑请求可以包含多次上游尝试。请求固定计价规则和候选范围，但一次尝试的派发许可不能用于下一次。

1. **入口准入。** [HTTP 入口](../../internal/relay/forward.go)验证 Key，检查 RPM、并发、软额度和输入预算，再读取正文。Responses HTTP 支持有界 zstd 解压。[图片编辑](openai-images.md)对 multipart 单独限额，超过内存阈值时写入匿名临时文件。
2. **冻结请求计划。** 按[公共白名单](../reference/request-allowlists.json)筛选字段后，HTTP 入口重新取得当前快照，用 `Resolve` 复核 Key 身份。[请求准备](../../internal/relay/prepare.go)查找获授权的操作和模型规则。对支持服务档位的操作，先按模型 `service_tiers` 校验档位，再记录请求和计价。不支持的档位返回 `400 unsupported_service_tier`。网关按优先级、健康、亲和和权重选择候选，保留这版路由、候选和计价规则。实际金额还取决于最终尝试和上游用量。
3. **财务准入。** 网关向数据库提交 `request_intents`。无法确认写入时返回 `503 accounting_unavailable`，不派发。自动重试共用原请求 UUID 和意图。
4. **逐次授权。** 每次尝试准备好出站请求后，[转发器](../../internal/relay/permit.go)按当前有效快照核对身份、额度、模型规则、档位、渠道权限、目标和凭证，并检查财务准入状态。[Runtime.Confirm](../../internal/routing/permit.go) 确认快照仍是当前版本，且 Key、令牌和候选的有效期未过。检查期间如有切换，重新核对。获得许可的尝试可按冻结的计划完成，后续改价或撤权不追溯这次许可。
5. **重试。** [换路前](../../internal/relay/retry.go)按当前配置重新授权，从原计划中排除已尝试或不再获准的候选。新尝试仍须取得自己的派发许可。能否换路及响应处理顺序见[转发边界](relay-boundaries.md)。

## WebSocket

[WS 入口](../../internal/relay/websocket.go)在握手时鉴权。每条 `response.create` 都重新验证身份与握手主体一致，独立准入、选路、申请派发许可和计量。连接复用不会延长授权。

每次请求独占一个上游 socket；只有干净终态才能归还连接池。`previous_response_id` 依赖连接本地状态，未精确命中返回 `404 previous_response_not_found`，由客户端提供完整上下文重试。`426 websocket_unavailable` 提示传输不可用，不会让网关自动重放已发送的请求。详见[WS 状态与恢复](../user/websocket.md)。

## 日志与结算

网关按最终尝试记录上游结果、下游交付和用量。可信终态进入财务事务，查询日志在事务外尽力写入。缺少日志不能证明未结算，只有意图也不能证明上游已执行。见[计量、结算与故障恢复](independent-metering.md)。
