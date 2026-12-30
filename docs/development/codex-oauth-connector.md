# Codex OAuth Provider

> 状态：当前。描述 `provider_kind = codex` 的已实现架构与扩展约束；凭证类型为 `oauth`。

网关管理凭证、账本和网络。内置 `codex` 准备 OAuth、额度和模型请求，解析上游响应。

## 本页内容

- [区分客户端格式与上游供应商](#格式与供应商)
- [跟踪一次上游尝试](#运行时边界)
- [管理凭证身份与维护](#持久化模型)
- [判断 quota 与粘性行为](#quota-与-session-粘性)
- [检查各操作的协议和重试限制](#请求与重试边界)
- [保护敏感数据](#安全边界)

## 格式与供应商

客户端协议决定校验、授权和选路，不决定凭证类型。Codex 能力属于 Responses HTTP（SSE）、Responses WS、独立搜索、Images generation 或 Images edit；网关不把其他客户端协议转成 Codex 格式。上游协议计划由内置 `codex` 生成，不能借用内置 `general` 代替。

## 运行时边界

[Go 转发器](../../internal/relay/)从路由快照取得凭证、接入、代理和设置。校验供应商准备的最终请求后，通过[凭证指定或继承的传输](connector-plugins.md)发送。Token、代理密码和 IPC 原始帧不得进入日志。

## 持久化模型

`upstream_credentials` 是公共凭证身份，`oauth_credentials` 是同 UUID 的 OAuth 扩展。
扩展表以 `credential_id` 引用公共凭证。启用状态和额度阈值保存在公共凭证上。
凭证拥有 Token、quota、传输方式、出站代理和账号模型目录，没有组/pool 归属。
未绑定任何渠道的凭证也能导入、刷新、查询或删除。

`routing_groups → upstream_channels → credential_id` 是所有供应商共用的组织关系。
逻辑渠道另行引用 `upstream_accesses`，后者决定供应商、目标和超时；
各 `channel_capabilities` 显式声明操作、启用状态、模型目录、变换及健康配置。
同一凭证可由多个兼容渠道复用，但不共享授权、连接池、路由赋值或能力开关。
通用渠道和能力 CRUD 同样管理 Codex，不存在 provider-managed 渠道写入例外。

导入账号只创建或更新凭证，绝不隐式创建接入、渠道、能力、授权或路由。
权重、priority、selection strategy 和上游 wire model 属于客户端计价模型下的操作规则 candidate。
管理员需要显式配置 Images 能力及其操作路由；凭证恢复不打开已关闭的能力。

凭证的持久身份不是单独的 workspace account ID，而是
`(account_id?, user_id)`，并要求 account ID 与 user ID 至少存在一个。
`user_id` 优先来自 `chatgpt_user_id`，兼容同 namespace 的 `user_id` 和 JWT 顶层 `sub`
fallback。这样同一 Business workspace 中的多个成员可以分别成为凭证，而没有 workspace
account ID 的个人凭证按 user ID 独立保存。缺少 user claim 的 workspace Token 仍按
account/email 回退匹配。
身份匹配在同一供应商内进行，不以渠道组为范围。有效凭证的身份不能重复。

删除前必须解除所有活动渠道引用，且不能存在未完成维护操作。
删除在一个事务内关闭凭证、清除三个 OAuth Token、释放维护 proxy、记录墓碑；
不删除接入、渠道、能力或金融历史。凭证与渠道改绑先验证完整候选，提交后再[发布快照](database-architecture.md#控制面提交与发布)。

OAuth PKCE 临时状态单独保存在 `oauth_flows`，按发起时的 `provider_kind`、actor、过期时间和
`completed_at` 限定。可选的 `transport_kind` 随授权流程保存，回调换取令牌和发现模型时生效。数据库只保存 `state` 的 SHA-256；`code_verifier` 在一次性 flow
完成或清理前保存。

## 凭证快照与维护

[维护器](../../internal/oauth/refresh.go)每分钟检查一次启用的凭证。距 access token 过期不足五分钟，或未知过期时间且上次刷新已过去八天时，尝试轮换。未查过额度或上次查询已过去十五分钟时，尝试更新额度。

调用前按凭证 ID 排斥并发维护并核对目标范围。刷新前先提交不确定标记，调用供应商时不持有写事务。成功响应须通过身份与 generation 核对才能更新令牌。超时不能证明供应商没有轮换令牌或重置额度。结果未知时不自动重发，见[未知结果的恢复边界](sqlite-codex.md#未知结果的恢复边界)。

## Quota 与 Session 粘性

`credential_quota_snapshots` 保存单份凭证的最新观测。`observed_at` 是采样时间，`fresh_until` 是路由可参考的截止时间，`expires_at` 属于具体余额或权益。`credential_quota_history` 按资源保留历史。令牌轮换不重置额度。

网关按实际模型和操作检查同一来源的全部适用限制。订阅耗尽时，只有 `upstream_channels.allow_extra_credits` 开启的渠道才可使用可用的 Credits 作为路由依据。网关不指定供应商的实际扣费来源。`quota_reset_events` 记录管理员选定的权益、操作 ID 和兑换结果。未知结果不自动重试。

Session 亲和不能绕过权限、凭证状态或候选检查。WS 续接还要求原连接可用，不能仅凭相同账号、路由或响应 ID 将会话改派到另一条连接。

## 请求与重试边界

Responses HTTP 使用 SSE，WS 按每条 `response.create` 单独准入。搜索和图片使用非流式 HTTP。图片编辑由内置 `codex` 将 multipart 转为供应商要求的 JSON。详见[图片实现](openai-images.md#codex-images)。

已派发的请求不能因 `401`、响应头超时或连接丢失而重发。供应商身份和隐私处理在管理员变换之后执行。网关根据供应商的[观察结果](usage-normalization.md)执行计费，不在本地复制供应商分类规则。

## 安全边界

- 普通 Console 凭证视图只返回 Token 元数据。管理员显式调用凭证导出 API 时会得到敏感
  ID/access/refresh token Bundle；它不是普通详情响应，也不能写入日志或浏览器持久化。
- reset-credit 操作只返回结果、窗口数和 correlation ID，不返回 credit 或 OAuth secret。
- credential `Debug`、audit before/after 和错误摘要必须脱敏。
- 删除必须在提交前清除持久化 OAuth Token；tombstone 不得继续引用 proxy 或出现在凭证列表/导出。
- callback URL、authorization code 和导入 token 不进入日志或浏览器持久化状态。
- Codex 客户端原始 installation ID、本地 workspace 路径、Git remote、commit 和 dirty 状态不
  发往订阅后端。安装 ID 按逻辑凭证稳定，workspace 使用供应商配置的合成工作区；其他
  `client_metadata`、turn metadata 和 W3C trace/baggage 不在本功能中改写。
- Token 和普通上游 Key 持久化于数据库，保护数据库文件、备份、主机和 Console 管理权限；避免把秘密写入日志或放进测试报告。
- OAuth 外部语义不是网关保证；见
  [Codex OAuth 与订阅后端接入参考](../reference/codex-oauth-connect.md)。

本地协议和信任边界见[供应商说明](connector-plugins.md)。
