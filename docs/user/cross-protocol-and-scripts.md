# 配置跨协议路由、脚本与增量续接

> 状态：当前。

你可以在模型规则中把客户端请求显式路由到不同协议的上游能力，用 QuickJS 脚本改写请求与响应，并为 Codex OAuth 的 `responses` 能力开启增量续接。

## 显式跨协议路由

网关只在模型操作规则中显式绑定目标能力时执行跨协议转换。默认路由仍要求源操作与目标操作一致。

在 Console 的 **Model configuration**（`/admin/routing/operation-rules`）中，为模型规则的候选绑定目标 `capability_id` 和 `upstream_model`。候选的 `target_operation` 取自所选能力的操作类型。当前 `internal/urp` 支持在以下四类生成操作之间互转：

- `chat_completion`
- `responses`
- `anthropic_messages`
- `gemini_generate_content`

如果目标协议无法表达请求中的约束，网关会在发送前尝试改选同一规则内的其他候选。例如，Chat 请求带有 `"stop":"end"` 时，网关可以跳过 Responses 候选，改用原生 Chat 并保留 `stop`。只有找不到能保留这些约束的可用候选时，网关才返回 `400 unsupported_conversion`。请求脚本执行失败不会触发改选。

请求日志记录入站 `api_operation`、实际 `target_operation` 和派发方式 `dispatch`。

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

1. **编辑草稿并离线预览**：调用 `POST /console/v1/transforms/script-previews`（或点击页面预览），传入示例请求、可选的 `events`、`next_request`、`client` 与 `config`。预览只读取配置、模板和倍率，不发起上游联网、不消耗真实令牌也不产生计费。
2. **发布草稿**：向 `POST /console/v1/transforms/scripts/{id}/versions` 提交 `{}`。发布成功后，新版本不可修改且自动生效，无需再激活。
3. **绑定能力**：在能力详情页按执行顺序绑定脚本并配置参数（`PUT /console/v1/routing/capabilities/{id}/scripts`）。只想停用某一处绑定时，将该绑定的 `enabled` 设为 `false`。
4. **回滚或全局停用**：向 `PUT /console/v1/transforms/scripts/{id}/active-version` 提交 `{"version":1}` 可切回第 1 版，提交 `{"version":null}` 可停用脚本并保留绑定。该接口的响应和脚本详情用 `active_version` 表示当前生效版本。

直接调用 API 时，发布和切换版本要用脚本详情的最新 `ETag` 作为 `If-Match`；更新绑定则用该能力绑定列表的最新 `ETag`。

如果流式响应中的 `text` Hook 抛出异常或返回非字符串，网关会回退交付原始文本并禁用本轮续接。

## 开启 Responses 增量续接

对于走 HTTP 入口（`POST /v1/responses` 或跨协议 `POST /v1/chat/completions`）的流式请求，网关支持将 Codex OAuth 的 `responses` 上游能力接入 WebSocket 增量续接。该功能仅在同时满足以下条件时生效：

- 供应商为 `codex`、认证方式为 `oauth` 且能力 `target_operation` 为 `responses`。
- 请求为流式（`stream: true`）、未携带 `previous_response_id`、入站与准备后均为合法 JSON 且无客户端冲突。

在能力配置中设置 `settings.responses_continuation`：

- `off`：关闭续接与旁路学习，保持普通 HTTP 全量转发。
- `observe`：继续走 HTTP 全量转发，但运行历史摘要比对与完成证明，用于观测命中率与失配原因。
- `auto`：在历史证明唯一匹配空闲上游连接时复用连接并仅发送增量后缀（`ws_delta`），冷启动或失配时发送完整请求（`ws_full`）或回退 HTTP。

### 发送前决策与重试边界

网关在向上游发送请求前（`createStarted` 之前）完成协议与可用性判断、续接模式选择及历史证明比对。只要历史证明匹配且连接可用，网关就使用增量发送；历史消息被修改、缺项、连接过期、脚本 `text` 触发回退或使用非支持的历史形态时，自动退回全量发送或 HTTP 转发。

一旦开始向 WebSocket 写入数据，本轮不会中途重发或换路；用量与结算仍按原有响应观测和财务流程处理。
