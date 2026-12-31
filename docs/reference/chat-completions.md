# Chat Completions 参考

> 类型：外部参考与网关兼容边界。
>
> 最近核对：2026-12-31。
>
> 权威来源：[DeepSeek Chat Completions](https://api-docs.deepseek.com/zh-cn/api/create-chat-completion/)、[思考模式](https://api-docs.deepseek.com/zh-cn/guides/thinking_mode/)、[联网工具](https://api-docs.deepseek.com/zh-cn/guides/web_tools/)、[OpenAI Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create)。

客户端向 `POST /v1/chat/completions` 发送 `model` 和 `messages`。需要 DeepSeek 联网、回填网页签名或使用 Beta 前缀续写时，选用原生 `chat_completion` 路由。只有管理员[显式绑定其他协议](../user/cross-protocol-and-scripts.md#chat-与其他协议互转)时，网关才转换请求和响应。

## 最小请求

`GATEWAY_BASE_URL` 不含 `/v1`。将 `your-client-model` 换成已获授权的客户端模型名。请求会调用上游并可能产生费用。

```bash
curl "$GATEWAY_BASE_URL/v1/chat/completions" \
	-H "Authorization: Bearer $GATEWAY_API_KEY" \
	-H 'Content-Type: application/json' \
	-d '{"model":"your-client-model","messages":[{"role":"user","content":"Reply with OK."}]}'
```

网关按[白名单](request-allowlists.md)删除未知顶层字段，不递归过滤 `messages` 和 `tools`。模型别名只改顶层 `model`。原生路由没有字段过滤、改名、变换或适配时，保留请求体原始字节。响应默认保留上游状态码和业务内容。HTTP 压缩独立协商，未配置 SSE 变换时转发解压后的事件字节。

## DeepSeek 原生请求

将上例的 `-d` 内容替换为以下请求体，选择接入 `deepseek-flash` 的客户端模型。`safety_check`、`title` 和 `user_id` 放在顶层。联网工具类型和 `latest_reminder` 写在已有数组内。

```json
{
	"model": "your-client-model",
	"messages": [
		{"role": "latest_reminder", "content": "2026-12-31,星期四,上海,Web,中文"},
		{"role": "user", "content": "阅读 https://api-docs.deepseek.com/zh-cn/updates/ 并查找最近的模型更新。"}
	],
	"tools": [{"type": "deepseek_web_search"}, {"type": "deepseek_read_url"}],
	"thinking": {"type": "enabled"},
	"reasoning_effort": "high",
	"safety_check": {"level": "high"},
	"title": {"enabled": true},
	"user_id": "demo-1",
	"stream": true,
	"stream_options": {"include_usage": true}
}
```

以下是 DeepSeek 的约定。其他兼容服务可有不同的默认值、模型能力和参数限制。

- `thinking.type` 的 `enabled` 或 `disabled` 优先于 `reasoning_effort`。未指定开关时，`none` 关闭思考，`low`、`high`、`max` 指定强度。两项都省略时，DeepSeek 默认开启 `high`。思考模式下 `temperature` 不生效。
- 限制输出用 `max_tokens`。需要 JSON 时设置 `response_format` 为 `{"type":"json_object"}`，并在提示中明确要求 JSON。
- `safety_check.level` 默认为 `low`，`high` 加强审核。标题可能出现在 `message.title` 或末帧 `delta.title`。`user_id` 用于用户隔离，与 OpenAI 的 `user` 分开传递。[用户元信息](https://api-docs.deepseek.com/zh-cn/guides/latest_reminder/) `latest_reminder` 紧挨在对应的 `user` 消息之前。
- [图片](https://api-docs.deepseek.com/zh-cn/guides/vision/)可放在用户消息或工具结果的 `content` 数组中。用 `image_url.url` 传网址或图片 data URL。`type:"file"` 块直接填写 `file_data` 或 `file_id`，二选一。`file_data` 须为图片的 base64 data URL。[文档](https://api-docs.deepseek.com/zh-cn/guides/document_parsing/)须先通过上游 [Files API](https://api-docs.deepseek.com/zh-cn/guides/files_api/) 上传，再引用 `file_id`。网关不提供该上传接口。
- [前缀续写](https://api-docs.deepseek.com/zh-cn/guides/chat_prefix_completion/)和[严格函数模式](https://api-docs.deepseek.com/zh-cn/guides/tool_calls/)需要[配置 Beta 端点](../user/upstream-credentials.md#限定允许的目标地址)。续写时将最后一条消息设为 `assistant` 并加 `"prefix":true`，返回内容只含续写段。已使用联网工具的回答不能续写。严格模式要求所有函数设置 `function.strict:true`，对象的全部属性列入 `required`，并设置 `additionalProperties:false`。

## 多轮工具调用

客户端函数和服务端联网工具的回填方式不同。非流式看 `choices[].message`，流式先按 `choices[].index` 分组，分别拼接 `delta.reasoning_content` 和 `delta.content`。

### 客户端函数

按 `delta.tool_calls[].index` 保留各调用的 `id` 和函数名，拼接 `function.arguments` 字符串。收到 `finish_reason:"tool_calls"` 后，校验完整参数再执行。把原 `assistant` 消息追加到历史，紧接着为每个调用追加一条 `role:"tool"` 结果，用 `tool_call_id` 匹配调用 `id`。并行调用要回填齐全，中间不要插入其他消息。

DeepSeek 思考模式下，请求带有 `tools` 时要回传所有历史 `assistant` 的 `reasoning_content`，包括没有调用工具的轮次。漏传可能返回 `400`。未带 `tools` 时可省略。不要把思考拼入正文。需要用 `tool_choice` 强制调用客户端函数时，先关闭思考。

与普通 Messages、Responses 互转时，`reasoning_content` 对应 `thinking` 块和 `reasoning` 项中的 `reasoning_text`。Messages 思考块的签名不写入 Chat。详见[历史转换与损失](../user/cross-protocol-and-scripts.md#哪些历史可以转换)。

下例沿用首轮的模型、工具声明、输出上限和用户问题，只在 `messages` 末尾新增 `assistant` 与 `tool`。实际使用时换成首轮返回的消息和对应的执行结果。

```json
{
	"model": "your-client-model",
	"max_tokens": 2048,
	"tools": [{"type": "function", "function": {"name": "get_time", "parameters": {"type": "object", "properties": {}}}}],
	"messages": [
		{"role": "user", "content": "现在几点？"},
		{"role": "assistant", "content": null, "reasoning_content": "查询当前时间。",
			"tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "get_time", "arguments": "{}"}}]},
		{"role": "tool", "tool_call_id": "call_1", "content": "14:30 UTC"}
	]
}
```

### 服务端联网工具

声明 `deepseek_web_search` 或 `deepseek_read_url` 时，DeepSeek 只支持文本输出，不能搭配 `web_search_options`、`logprobs` 或 `top_logprobs`。此时 [DeepSeek 忽略 `n`，`max_tokens` 只限制每一步的输出](https://api-docs.deepseek.com/zh-cn/guides/build_a_chatbot/#ignored-parameters)。原生转发时，即使 `n` 大于 1，网关也保留原值，按一个 choice 判断是否结束。

不要执行 `server_tool_calls`，也不要补 `tool` 结果。流式的 `server_tool_event` 与 `delta` 同级。每次 `step_reasoning_done` 将已收到但尚未归属的思考划给该步，只有剩余部分属于最终的 `message.reasoning_content`。

回填时把末帧 `delta.server_tool_calls` 原样放入 `assistant` 消息的 `server_tool_calls`，保留完整步骤和签名。`call_completed` 事件不带签名，不能代替末帧，否则下一轮可能读不到之前的网页。末帧 `delta.annotations` 中的 `url_citation` 按正文的 Unicode 码点标注位置。

## SSE 结束与用量

`stream:true` 开启 SSE。Chat 的 `stream:null` 按非流式处理。向 DeepSeek 发送非空 `stream_options` 时须同时开启 SSE。等待期间可收到 `: keep-alive`。

- DeepSeek 正常结束时，最后一个 JSON 块同时含 `finish_reason` 和总 `usage`，随后是 `data: [DONE]`。`include_usage:true` 只让中间块带 `usage:null`。网关跨协议生成 Chat 流时也采用这种格式，前提是上游提供了用量。
- OpenAI 兼容流还可能在 `[DONE]` 前单发 `choices:[]` 的用量块。不要在首个 `finish_reason` 处停止读取，也不要累加多个汇总。`prompt_tokens` 已含缓存命中，`completion_tokens` 已含思考和审核用量。详见[用量规范化](../development/usage-normalization.md#包含与拆分)。
- `length` 表示截断，`content_filter` 表示审核拦截。`aborted`、`insufficient_system_resource` 表示生成失败。联网生成失败也可能以 HTTP `200` 返回 `error` 和 `usage`，流式错误块可带 `choices:[]` 且没有 `[DONE]`。先检查 `error`，有用量不代表生成成功。

## SDK 注意事项

OpenAI Python 的 `extra_body` 是调用参数。直接发 JSON 时，把 `thinking` 等扩展放在顶层。排查第二轮请求时，检查 SDK 实际发出的 `messages`，不要只看首轮显示。

本地模拟流分两次发送思考 `A` 和 `B`，[openai-python](https://github.com/openai/openai-python/blob/main/src/openai/lib/streaming/chat/_completions.py) 2.53.0 的 `get_final_completion()` 得到 `AB`，[openai-node](https://github.com/openai/openai-node/blob/main/src/lib/ChatCompletionStream.ts) 7.59.0 的 `finalChatCompletion()` 只保留 `B`。Node 可用 `create({stream:true})` 读取原始增量，按上面的规则自行拼接。

其他操作及网关错误见[兼容性总览](openai-compatibility.md)。
