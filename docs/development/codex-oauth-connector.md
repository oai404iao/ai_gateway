# Codex OAuth Connector

> 状态：当前。描述 `connector_kind = codex` 的已实现架构与扩展约束；凭证子类型仍为 `codex_oauth`。

Go 管理凭证和账本。Rust 子进程执行 OAuth、额度和模型请求，负责 Codex 上游连接与响应观察。

## 本页内容

- [区分客户端格式与上游连接器](#格式与连接器)
- [跟踪一次上游尝试](#运行时边界)
- [管理凭证身份与维护](#持久化模型)
- [判断 quota 与粘性行为](#quota-与-session-粘性)
- [检查各操作的协议和重试限制](#请求与重试边界)
- [保护敏感数据](#安全边界)

## 格式与连接器

客户端协议决定校验、授权和选路，不决定凭证类型。Codex 能力属于 Responses HTTP（SSE）、Responses WS、独立搜索、Images generation 或 Images edit；网关不把其他客户端协议转成 Codex 格式。上游协议计划由已启用的 `codex` 插件生成，插件不可用时不能借用内置 `general` 代替。

## 运行时边界

[Go 转发器](../../internal/relay/)从路由快照取得凭证、接入、代理和设置。校验目标范围后，将本次尝试交给[连接器子进程](connector-plugins.md)。Token、代理密码和 IPC 原始帧不得进入日志。

## 持久化模型

`upstream_credentials` 是公共凭证身份，`codex_oauth_credentials` 是同 UUID 的 OAuth 扩展。
扩展表保留历史主键名称 `channel_id`，其含义是凭证 UUID，不再要求等于任一逻辑渠道 UUID。
凭证拥有 Token、quota、维护代理和账号模型目录，没有组/pool 归属。
未绑定任何渠道的凭证也能导入、刷新、查询或删除。

`routing_groups → upstream_channels → credential_id` 是所有连接器共用的组织关系。
逻辑渠道另行引用 `upstream_accesses`，后者决定 Connector、目标和转发代理；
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
身份匹配全局进行，不以渠道组为范围；历史重复身份保留，匹配不唯一时拒绝导入，不静默合并金融身份。

删除前必须解除所有活动渠道引用，且不能存在未完成维护操作。
删除在一个事务内关闭凭证、清除三个 OAuth Token、释放维护 proxy、记录墓碑；
不删除接入、渠道、能力或金融历史。凭证与渠道改绑均通过完整快照验证及原子发布。

OAuth PKCE 临时状态单独保存在 `codex_oauth_flows`，按 actor、过期时间和
`completed_at` 限定。数据库只保存 `state` 的 SHA-256；`code_verifier` 在一次性 flow
完成或清理前保存。

## 凭证快照与维护

[维护器](../../internal/oauth/refresh.go)每分钟检查一次启用的凭证。距 access token 过期不足五分钟，或未知过期时间且上次刷新已过去八天时，尝试轮换。未查过额度或上次查询已过去十五分钟时，尝试更新额度。

调用前按凭证 ID 排斥并发维护并核对目标范围。刷新前持久写入不确定标记。成功响应须通过身份与 generation 核对才能更新令牌。无法确认是否轮换时，不能自动重发旧令牌。详见[外部副作用](persistence-interfaces.md#codex-外部副作用)和[SQLite 恢复](sqlite-codex.md)。

## Quota 与 Session 粘性

额度窗口内的 USD 费用按请求时的凭证归属汇总，不随渠道改绑转移。重叠窗口不能相加，见[统计口径](statistics.md#凭证窗口费用)。额度重置使用关联 ID，响应丢失时先核对提供方结果。

Session 亲和不能绕过权限、凭证状态或候选检查。WS 续接还要求原连接可用，不能仅凭相同账号、路由或响应 ID 将会话改派到另一条连接。

## 请求与重试边界

Responses HTTP 使用 SSE，WS 按每条 `response.create` 单独准入。搜索和图片使用非流式 HTTP。图片编辑由 Go 传递 multipart，Rust 转为供应商要求的 JSON。详见[图片实现](openai-images.md#codex-images)。

已派发的请求不能因 `401`、响应头超时或连接丢失而重发。供应商身份和隐私处理在管理员变换之后执行。Go 根据子进程的[观察结果](usage-normalization.md)执行计费，不在本地复制供应商分类规则。

## 安全边界

- 普通 Console 凭证视图只返回 Token 元数据。管理员显式调用凭证导出 API 时会得到敏感
  ID/access/refresh token Bundle；它不是普通详情响应，也不能写入日志或浏览器持久化。
- reset-credit 操作只返回结果、窗口数和 correlation ID，不返回 credit 或 OAuth secret。
- credential `Debug`、audit before/after 和错误摘要必须脱敏。
- 删除必须在提交前清除持久化 OAuth Token；tombstone 不得继续引用 proxy 或出现在凭证列表/导出。
- callback URL、authorization code 和导入 token 不进入日志或浏览器持久化状态。
- Codex 客户端原始 installation ID、本地 workspace 路径、Git remote、commit 和 dirty 状态不
  发往订阅后端。安装 ID 按逻辑凭证稳定，workspace 使用插件配置的合成工作区；其他
  `client_metadata`、turn metadata 和 W3C trace/baggage 不在本功能中改写。
- Token 和普通上游 Key 持久化于数据库，保护数据库文件、备份、主机和 Console 管理权限；避免把秘密写入日志或放进测试报告。
- OAuth 外部语义不是网关保证；见
  [Codex OAuth 与订阅后端接入参考](../reference/codex-oauth-connect.md)。

本地协议和信任边界见[连接器说明](connector-plugins.md)。旧版设计见[历史 OAuth 文档](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/codex-oauth-connector.md)。
