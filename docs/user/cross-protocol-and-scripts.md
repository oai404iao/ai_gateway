# 配置跨协议路由、脚本与增量续接

> 状态：当前。

你可以在模型规则中把客户端请求显式路由到不同协议的上游能力，用 QuickJS 脚本改写请求与响应，并为 Codex OAuth 的 `responses` 能力开启增量续接。

## 接入 DeepSeek 并回填历史

使用 `general` 时，按目标操作分别建接入。在「上游接入」和[凭证的允许范围](upstream-credentials.md#限定允许的目标地址)中填写相同的 Base URL。客户端仍请求网关的 `/v1` 路径。

| 原生路由 | 客户端入口 | 上游 Base URL | 网关发送到 |
| --- | --- | --- | --- |
| `anthropic_messages` | `POST /v1/messages` | `https://api.deepseek.com/anthropic` | `/anthropic/v1/messages` |
| `responses` | `POST /v1/responses` | `https://api.deepseek.com/responses` | `/responses` |

HTTP Responses 把以 `/responses` 结尾的地址当作完整端点。只填 `https://api.deepseek.com` 会按默认规则请求 `/v1/responses`。完整端点规则不适用于 WebSocket 和模型发现。

两种接口每轮都要发送完整历史。保留工具声明，按客户端协议回填。下面用 Python SDK 的 `reply` 表示完整回复。

- [Messages](https://api-docs.deepseek.com/zh-cn/guides/anthropic_api/)：流式调用先取 `reply = stream.get_final_message()`。用 `messages.append({"role": "assistant", "content": reply.content})` 保留思考、签名、正文和工具调用。把同轮客户端函数的 `tool_result` 放在紧接着的一条 `user` 消息中，`tool_use_id` 填对应的 `tool_use.id`。
- [Responses](../reference/responses.md#deepseek-多轮对话)：流式调用先取 `reply = stream.get_final_response()`。用 `history.extend(reply.output)` 追加全部输出项。为每个 `function_call` 追加一条 `function_call_output`，用 `call_id` 配对，不用条目 `id`。下一轮传 `input=history`。

直接读取 Messages SSE 时，把 `signature_delta` 中的 `signature` 写回对应的思考块。正常结束时，读到 `message_stop` 再回填。不要用空串替换上游返回的签名。

遇到[审核拒答](https://api-docs.deepseek.com/zh-cn/guides/safety/)时，撤下已展示的回答，不要回填本轮输出或执行其中的工具调用。Messages 的 `message_delta.delta.stop_reason` 为 `refusal` 时，流可能不再发送 `message_stop`。拒答说明见 `stop_details.explanation`。Chat 的拒答标志是 `finish_reason: content_filter`，Responses 是 `status: incomplete` 且 `incomplete_details.reason: content_filter`。

## 显式跨协议路由

网关只在模型操作规则中显式绑定目标能力时执行跨协议转换。默认路由仍要求源操作与目标操作一致。

在 Console 的 **Model configuration**（`/admin/routing/operation-rules`）中，为模型规则的候选绑定目标 `capability_id` 和 `upstream_model`。候选的 `target_operation` 取自所选能力的操作类型。网关支持以下四类生成操作互转：

- `chat_completion`
- `responses`
- `anthropic_messages`
- `gemini_generate_content`

如果目标协议无法表达请求中的约束，网关会在发送前尝试改选同一规则内的其他候选。例如，Chat 请求带有 `"stop":"end"` 时，网关可以跳过 Responses 候选，改用原生 Chat 并保留 `stop`。只有找不到能保留这些约束的可用候选时，网关才返回 `400 unsupported_conversion`。请求脚本执行失败不会触发改选。

请求日志记录入站 `api_operation`、实际 `target_operation` 和派发方式 `dispatch`。

### Chat 与其他协议互转

从 [Chat](../reference/chat-completions.md) 转出时，`thinking.type` 优先于 `reasoning_effort`。两项都没设就沿用目标默认值。显式开启却没给强度，或开启同时指定 `none`，网关按 `high` 转换，在预览的 `losses` 中说明。显式关闭则覆盖强度。

| 协议 | 思考控制 | 与 `reasoning_content` 对应的明文 | 输出上限 |
| --- | --- | --- | --- |
| 普通 Responses | `reasoning.effort`，`none` 关闭 | `reasoning` 项的 `content[]` 中的 `reasoning_text` | `max_output_tokens` |
| Messages | 开启用 `thinking.type: adaptive` 和 `output_config.effort`，关闭用 `disabled` | `thinking` 块 | `max_tokens` |
| Gemini | `thinkingConfig.thinkingLevel`，关闭用 `thinkingConfig.thinkingBudget: 0` | `thought:true` 的文本块 | `maxOutputTokens` |

Chat 的 `max_tokens` 与 `max_completion_tokens` 二选一。转入 Chat 时写入 `max_tokens`，转入其他普通上游时按表映射。省略上限时网关不补值。直接调用 DeepSeek Messages HTTP 接口可以省略 `max_tokens`，用 Anthropic SDK 时仍需填写。

Messages 转 Chat 时保留思考开关。转普通 Responses 时，`thinking.type` 为 `enabled` 或 `adaptive` 表示开启，强度缺省或为 `none` 时用 `high`。`disabled` 则覆盖 `output_config.effort`。`thinking.budget_tokens` 无法等价转换时，预览的 `losses` 会列出该字段。DeepSeek Messages 本身忽略这项预算。

QuickJS `request` 通过 `max_output_tokens` 读写上限，已有非空别名时沿用。`wire` 可以同值改名，不能删除、改值或同时写两个上限。脚本可以调节已开启的思考强度，不能在转换后反转开关。

跨协议只支持单个候选输出。Chat 的 `response_format.type: json_object` 对应 Responses 的 `text.format.type: json_object` 和 Gemini 的 `responseMimeType: application/json`，不能转到 Messages。OpenAI 的 `json_schema` 可在 Chat 和 Responses 间转换，使用前仍需确认目标模型支持。

Gemini 的 `thinkingConfig`、`maxOutputTokens` 和 `responseMimeType` 都写在 `generationConfig` 下。Chat 开启 `max` 档思考时，网关跳过 Gemini 候选，不自动降档。

普通 Chat、Messages 和 HTTP Responses 互转时，网关保留 `safety_check`、`title` 设置和上游返回的会话标题。上游不支持这些扩展时可能报错。指定 `safety_check.level: high` 或 `title.enabled: true` 时，网关会跳过 Gemini 和 Codex 转换候选。

Chat 上游在 HTTP `200` 中返回 `aborted`、`insufficient_system_resource` 或顶层 `error` 时，Responses 客户端收到 `status:"failed"` 或 `response.failed` 事件，Messages 和 Gemini 客户端收到错误。反向转换时，Responses 生成失败会转为 Chat `error`，保留已知用量，不补成功的 `[DONE]`。

### 哪些历史可以转换

网关在 JSON、SSE 和回填历史中分别转换明文思考、正文和[客户端函数调用](../reference/chat-completions.md#客户端函数)。无需手动删除 SDK 回填的 `citations:null`、`parsed:null` 或 `parsed_arguments:null`。

- Messages 的 `assistant` 思考块中，`signature` 可缺省、为 `null` 或空串。转出时保留 `thinking` 原文。跨协议不转发非空签名，预览的 `losses` 会列出路径，如 `/messages/1/content/0/signature`。转换生成的 Messages 回复用 `"signature":""` 占位，不代表上游签名。
- Responses 的 `reasoning` 项同时含明文和摘要时，网关使用 `reasoning_text`，在 `losses` 中标出非空摘要。

用户输入和工具结果可带图片。Chat 的 `image_url` 和内联图片 `file_data` 可转为 Responses `input_image`、Messages `image` 或 Gemini `inlineData` / `fileData`。指定非 `auto` 的 `detail` 或在 `system` 中放图时，只有 Responses 候选能保留。工具结果转到 Gemini 时，文字须在图片之前。网关不根据 `file_id` 猜测文件类型，也不会代为上传。

需要保留原签名或摘要时，选原生路由。以下请求也要保留原生候选：

- 请求使用服务端联网工具、网页签名、延迟加载的工具或文件 ID。网页签名携带上下文，不能当作空占位。
- Messages 工具结果带 `is_error:true`，或历史含 `redacted_thinking`。
- Responses 的 `reasoning` 项只有摘要或带非空 `encrypted_content`，或请求依赖 `previous_response_id`。网关不会从摘要或密文构造明文。
- Chat 请求含非空 `user_id`、`latest_reminder` 或 `prefix`，或历史 `assistant` 带 `server_tool_calls` 或非空 `annotations`。

转入 Chat 时，网关把 Responses 的 `user` 和 Messages 的 `metadata.user_id` 当作归因信息，不转发，也不映射为 Chat 的 `user_id`。预览的 `losses` 会标出 `/user` 或 `/metadata`。这些字段不能保证跨供应商的用户隔离。

### Messages 转 Codex Responses

转入 Codex Responses 的请求必须开启流式输出。来源为 Messages 时，网关剔除 `max_tokens`，预览的 `losses` 会列出 `/max_tokens`。字段缺省、为 `null` 或被 `request` 脚本删除时也能转换。网关不会因该字段拒绝请求、改选其他候选或阻止增量续接。

Chat 带 `max_tokens`、`max_completion_tokens` 或 `reasoning_content` 历史时不能转到 Codex。Messages 中的思考块、`temperature` 和 `top_p` 也不能转到 Codex。

### Gemini 函数调用与回填

- 在 `tools[].functionDeclarations` 中用 `parameters` 或 `parametersJsonSchema` 声明参数，二者不能同时使用。转换 `parameters` 时不支持 `propertyOrdering`。
- `toolConfig.functionCallingConfig.mode` 支持 `AUTO`、`ANY` 和 `NONE`。要指定函数，用 `ANY` 并在 `allowedFunctionNames` 中填一个名称。转入 Gemini 时，网关无法保留禁用并行调用的设置。
- `model` 返回 `functionCall` 后，下一条 `user` 消息要用 `functionResponse` 逐一回填，保留函数名和 `id`。若调用和结果都没有 `id`，网关按同轮顺序和名称配对，生成本地 ID，并在预览的 `losses` 中标明对应字段。这类请求只走全量 HTTP 转发。
- Gemini 图文工具结果转入 Chat 时，若 `functionResponse.response` 为 `{"output":"ok"}`，Chat 收到文本 `ok` 和图片。预览的 `losses` 会标出 `response.output`，提示原对象已转成文本。

### 跨协议请求示例

请替换下方模型名，确保两条模型规则分别将 `anthropic_messages` 和 `gemini_generate_content` 路由到 Codex `responses`。网关把默认的 curl 客户端识别为 `other`，用 `session-id` 区分这两段对话。

Messages 声明工具。网关不会按示例中的 `1024` 截断输出：

```bash
curl -N --fail-with-body http://127.0.0.1:3000/v1/messages \
	-H "Authorization: Bearer $GATEWAY_API_KEY" \
	-H "session-id: messages-weather-demo" \
	-H "Content-Type: application/json" \
	-d '{
		"model": "codex-via-messages",
		"max_tokens": 1024,
		"stream": true,
		"tools": [{
			"name": "lookup_weather",
			"input_schema": {"type": "object", "properties": {"city": {"type": "string"}}}
		}],
		"messages": [{"role": "user", "content": "Check Beijing weather."}]
	}'
```

Gemini 回填工具结果。实际调用时用上一轮返回的 `functionCall` 替换示例，并同步更新 `functionResponse`：

```bash
curl -N --fail-with-body "http://127.0.0.1:3000/v1beta/models/responses-via-gemini:streamGenerateContent?alt=sse" \
	-H "Authorization: Bearer $GATEWAY_API_KEY" \
	-H "session-id: gemini-weather-demo" \
	-H "Content-Type: application/json" \
	-d '{
		"tools": [{"functionDeclarations": [{"name": "lookup_weather", "parameters": {"type": "OBJECT", "properties": {"city": {"type": "STRING"}}}}]}],
		"contents": [
			{"role": "user", "parts": [{"text": "Check Beijing weather."}]},
			{"role": "model", "parts": [{"functionCall": {"id": "call_1", "name": "lookup_weather", "args": {"city": "Beijing"}}}]},
			{"role": "user", "parts": [{"functionResponse": {"id": "call_1", "name": "lookup_weather", "response": {"temp": 22}}}]}
		]
	}'
```

## 使用 QuickJS 变换脚本

QuickJS 脚本运行在进程内的 QuickJS-NG WebAssembly 沙箱中，当前仅支持 `sdk_version: 1` 与同步 Hook。请求与响应的固定执行顺序如下：

1. QuickJS `request`：读取或修改源请求语义。
2. URP 请求转换：仅在源操作与目标操作不同时执行。
3. Transform DSL：依次应用模板默认规则与能力覆写规则。
4. QuickJS `wire`：修改目标协议 JSON。
5. 过滤客户端元数据，保留完整渠道请求，供[请求倍率](billing.md) `request_multipliers` 匹配。
6. 映射会话身份、应用供应商专用改写，跨协议时复核转换结果。若命中 WS 增量续接，只发送新增部分。这些步骤不改变倍率匹配的输入。
7. 响应阶段：目标事件 DSL、QuickJS `replace` 与 `text`，再经 URP 转为客户端协议。

### SDK 样例

脚本通过全局 `transform(...)` 注册声明。`ctx` 提供 `config`、`state`、`client`、`source`、`target`、`provider`、`model`、`upstreamModel` 和 `stream`。`request` 按统一字段名读写，例如 `reasoning.effort`；`wire` 用 JSON Pointer 读写目标协议字段，例如 `/store`。

```js
transform({
	configSchema: {
		type: "object",
		properties: {
			effort: { type: "string", enum: ["low", "medium", "high"] }
		}
	},
	replace: {
		"old-token": "new-token"
	},
	request(req, ctx) {
		if (ctx.config.effort) {
			req.set("reasoning.effort", ctx.config.effort);
		}
		for (const node of req.nodes) {
			if (node.type === "text" && node.text.includes("ping")) {
				node.text = node.text.replace("ping", "pong");
			}
		}
	},
	wire(req, ctx) {
		if (ctx.target === "responses" && req.get("/store") === undefined) {
			req.set("/store", false);
		}
	}
});
```

选择原生 Responses 能力预览，将 `config` 设为 `{"effort":"high"}`，`request` 设为 `{"model":"client-model","input":"ping"}`。如果没有其他规则改写这些字段，预览的 `effective` 中会看到 `"reasoning":{"effort":"high"}`、`"input":"pong"` 和 `"store":false`。

### 预览、发布与停用

在 Console 左侧导航 **Templates** 关联的 `/admin/transforms/scripts` 页面管理脚本：

1. **编辑草稿并离线预览**：调用 `POST /console/v1/transforms/script-previews`（或点击页面预览），传入示例请求、可选的 `events`、`next_request`、`client` 与 `config`。预览不调用上游，也不计费。
2. **发布草稿**：向 `POST /console/v1/transforms/scripts/{id}/versions` 提交 `{}`。发布成功后，新版本不可修改且自动生效，无需再激活。
3. **绑定能力**：在能力详情页按执行顺序绑定脚本并配置参数（`PUT /console/v1/routing/capabilities/{id}/scripts`）。只想停用某一处绑定时，将该绑定的 `enabled` 设为 `false`。
4. **回滚或全局停用**：向 `PUT /console/v1/transforms/scripts/{id}/active-version` 提交 `{"version":1}` 可切回第 1 版，提交 `{"version":null}` 可停用脚本并保留绑定。该接口的响应和脚本详情用 `active_version` 表示当前生效版本。

直接调用 API 时，发布和切换版本要用脚本详情的最新 `ETag` 作为 `If-Match`；更新绑定则用该能力绑定列表的最新 `ETag`。

## 开启 Responses 增量续接

客户端通过 HTTP 发送完整历史，网关可通过 WebSocket 只向 Codex OAuth 的 `responses` 上游发送新增内容。支持以下流式入口：

- `POST /v1/responses`、`POST /v1/chat/completions`、`POST /v1/messages`，正文设 `stream: true`。
- `POST /v1beta/models/{model}:streamGenerateContent?alt=sse`，也可用 `/v1/models/` 前缀。Gemini 由路径中的 `streamGenerateContent` 指定流式响应。

同一对话每轮都要带上相同的[真实会话 ID](session-routing.md#核对客户端和会话来源)，不要传 `previous_response_id`。客户端识别不能有冲突，入站和准备后的请求体都须是合法 JSON。Pi 1.12.0 默认向普通网关发送 Messages 和 Gemini 请求时不带可用的会话 ID，开启 `auto` 也无法续接。

在能力配置中设置 `settings.responses_continuation`：

- `off`：只用 HTTP 全量转发。
- `observe`：用 HTTP 全量转发，同时核对历史是否匹配。
- `auto`：历史唯一匹配一条空闲上游连接时，只发送增量（`ws_delta`）。首轮、历史失配或连接过期时，发送全量（`ws_full`）或改用 HTTP。

一旦开始向 WebSocket 写入请求，网关不会中途重发或换路。

### 哪些响应能供下一轮续接

历史失配只影响本次发送。全量 WebSocket 请求正常完成后，若网关能核对上游输出与实际交付内容，仍可为下一轮保留新的续接点。

在请求日志中按 `dispatch` 筛选 `ws_full`。定位目标请求后，清除派发筛选，再对照同一会话的相邻两轮：

- `bridge_reason` 说明本轮为什么这样发送。`cold` 表示没有找到可用的空闲续接点。
- `bridge_finish_reason` 说明本轮结束时为什么没能留下续接点。排查连续 `cold` 时，先查上一轮的这个字段。

同一请求可以同时记下这两个原因。系统负载页的原因计数不能相加当作请求数。

跨协议转入 Codex 时，如果上游返回 `reasoning` 项，网关即使向客户端交付了明文思考，也不为本轮响应保留续接点。下一轮只要符合 [Codex 的转换限制](#messages-转-codex-responses)，仍可全量发送。

如果 `replace` 或 `text` 改写了交付正文，或 `text` 抛出异常、返回非字符串导致网关回退到原文，本轮响应不留续接点。这不会改变已经发出的请求。
