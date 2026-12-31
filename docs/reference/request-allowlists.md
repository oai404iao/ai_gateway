# 请求字段与 Header 白名单

> 类型：公共请求策略与外部协议参考。
>
> 最近核对：Chat Completions、Responses HTTP 和 Messages 的 DeepSeek 扩展 2026-12-31，其他字段 2026-11-20。
>
> 权威来源：[DeepSeek Chat Completions](https://api-docs.deepseek.com/zh-cn/api/create-chat-completion/)、[DeepSeek Messages](https://api-docs.deepseek.com/zh-cn/api/create-message/)、[DeepSeek Responses](https://api-docs.deepseek.com/zh-cn/api/create-response/)、
> [openai-node 请求类型](https://github.com/openai/openai-node/tree/854892a0580980449ce1ed04aa5e3831d3330383)、[Codex 请求构造](https://github.com/openai/codex/blob/a0a30c40e8dbcc44af52e2df64dcce64368d4422/codex-rs/core/src/client.rs)、[百炼深度思考](https://help.aliyun.com/zh/model-studio/deep-thinking)。

要判断某个字段是否会到达上游，先在[机器契约](request-allowlists.json)查 `client_headers` 或操作的 `client_body`，再看模型 `service_tiers` 校验、管理员变换和所选供应商。`allow` 表示网关接收这个字段，其嵌套结构和模型支持范围仍取决于供应商或上游。

## 查找操作

| 机器契约键 | 公共入口 | 路由操作 |
| --- | --- | --- |
| `chat_completions` | `POST /v1/chat/completions` | `chat_completion` |
| `anthropic_messages` | `POST /v1/messages` | `anthropic_messages` |
| `gemini_generate_content` | `POST /v1beta/models/{model}:generateContent` 或 `:streamGenerateContent`，也支持 `/v1` | `gemini_generate_content` |
| `responses_http` | `POST /v1/responses` | `responses` |
| `responses_websocket` | WebSocket `response.create` | `responses-ws` |
| `standalone_web_search` | `POST /v1/alpha/search` | `web_search` |
| `images_generation` | `POST /v1/images/generations` | `images_generation` |
| `images_edit` | multipart `POST /v1/images/edits` | `images_edit` |

## Body 字段

| 分类 | 行为 |
| --- | --- |
| `allow` | 保留顶层字段，不递归过滤。例如 Chat 的 `thinking` 和 `enable_thinking` 保留原值。 |
| `ignore` | 删除字段或 multipart part；若指定 `accepted_values`，仅在值等价时删除。edit 的 `moderation=auto` 会删除，`moderation=low` 返回 `400 request_body_field_value_unsupported`。 |
| `reject` | 直接返回 `400 request_body_field_unsupported`。 |
| 未列出 | 删除后继续。WebSocket 的字段表只适用于 create；`response.interrupt` 另有严格帧格式。 |

[Chat Completions](chat-completions.md)、[Responses HTTP](responses.md) 和 Messages 入口都保留顶层 `safety_check` 和 `title`。这三种普通 HTTP 操作[互转](../user/cross-protocol-and-scripts.md#chat-与其他协议互转)时也保留这两个设置。`stream:null` 按非流式处理。原生路由仍受供应商出站策略约束。

Responses WS 的 `response.create` 不保留 `safety_check` 和 `title`。`max_tool_calls` 只在 WS 白名单中，HTTP 入口会删除它。

Chat 还允许顶层 `user_id`，它与 `user` 不互相替换。`reasoning_content`、`server_tool_calls` 和 `prefix` 属于 `messages` 中的 `assistant` 消息，写到顶层会被删除。

Responses HTTP 和 WS 忽略客户端的 `request_country` 与 `access_programs`。`max_output_tokens` 可通过公共入口，但 Codex Responses 的出站策略会删除它。独立 Search 的 `literature_search_query` 属于 `commands` 内部，不是顶层字段。数据类型见 [Search](https://github.com/openai/codex/blob/a0a30c40e8dbcc44af52e2df64dcce64368d4422/codex-rs/codex-api/src/search.rs) 和 [Images](https://github.com/openai/codex/blob/a0a30c40e8dbcc44af52e2df64dcce64368d4422/codex-rs/codex-api/src/images.rs)。

Gemini 在 URL 路径中替换模型别名，其他接口改写 `model`。各阶段都无需修改时，保留原始请求字节；改写 body 时会清理对应的摘要、ETag 等失效元数据。

## Header 与出站鉴权

所有操作共用 `client_headers` 的名称和前缀。网关可在过滤前读取[应用和会话信号](../user/session-routing.md#核对客户端和会话来源)，例如只在本地使用的 `X-Gateway-Client`。识别不会把这些头加入转发白名单。显式忽略的转发元数据（如 `Forwarded`、`X-Forwarded-For`）在变换和鉴权后也不能出站。`Authorization` 用于 Gateway 鉴权；`Host`、`Content-Length` 和 `Accept-Encoding` 等由传输层处理。Session affinity 只能从白名单允许的 Header 提取会话标识，例如 `session-id`。当 OpenAI Chat 或 Responses 请求 JSON 顶层未提供 `service_tier` 时，网关会回退读取允许的 `openai-service-tier` Header 作为客户端请求的 `service_tier` 参与档位校验与计费。

选定渠道后，网关按该渠道的[元数据过滤设置](../user/session-routing.md#过滤客户端元数据)和供应商规则选择客户端请求头，再应用模板默认值和能力覆盖。正文过滤在渠道变换之后。网关随后执行供应商协议适配，清理 hop-by-hop 和显式忽略的 Header，然后复核目标、认证和最终请求头。若配置了[上游会话头](../user/session-routing.md#配置上游会话头)，网关在发送 HTTP 或计算 WS 连接指纹前替换同名值。模型发现和定时探测也受出站检查约束。[内置 Codex 模块](../development/connector-plugins.md)维护服务商字段规则；公共字段兼容性不等于向每个上游透传。

只有 HTTP Responses 接受客户端 `Content-Encoding: zstd`。网关先在大小限制内解码，再处理字段；该能力的出站压缩另行配置。multipart 编辑用专用限制并按需流式重建，见[图片请求](openai-images.md)。


## Anthropic Messages (`POST /v1/messages`)

- Allowed headers (in addition to common headers): `anthropic-beta`, `anthropic-user-profile-id`, `anthropic-version`, `anthropic-workspace-id`, `x-stainless-*` (prefix). `x-api-key` is authenticated at the gateway edge and stripped before forwarding.
- Allowed body fields: `cache_control`, `container`, `context_management`, `diagnostics`, `inference_geo`, `max_tokens`, `mcp_servers`, `messages`, `metadata`, `model`, `output_config`, `safety_check`, `service_tier`, `speed`, `stop_sequences`, `stream`, `system`, `temperature`, `thinking`, `title`, `tool_choice`, `tools`, `top_k`, `top_p`.

## Gemini GenerateContent (`POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent`, `/v1/models/{model}:...`)

- Allowed headers (in addition to common headers): `x-goog-api-client`, `api-revision`. `x-goog-api-key` and the `?key=` query parameter are authenticated at the gateway edge and stripped before forwarding.
- Allowed body fields (camelCase and snake_case): `cachedContent`, `cached_content`, `contents`, `generationConfig`, `generation_config`, `labels`, `model`, `safetySettings`, `safety_settings`, `serviceTier`, `service_tier`, `systemInstruction`, `system_instruction`, `toolConfig`, `tool_config`, `tools`.
