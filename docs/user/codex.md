# 接入 Codex 账号

> 状态：当前。

要让客户端通过网关使用 ChatGPT 订阅，使用内置 `codex` 连接账号、配置路由和授权。客户端始终使用 Gateway API Key，不需要拿到订阅 Token。

## 连接账号

1. 在「上游凭证 → Codex」选择 **Connect account**，完成浏览器授权，将以 `http://localhost:1455/auth/callback` 开头的完整回调地址粘回 Console。已有凭证可选择 **Import tokens**；原生 Bundle、CLIProxyAPI 和 Sub2API 文件使用 **Advanced import**，见[导入格式](../reference/codex-credential-portability.md)。
2. 创建 `codex` 上游接入，在渠道组内创建逻辑渠道并绑定这份凭证。凭证的出站代理和[传输方式](connector-plugins.md#选择-go-或-rust)同时用于维护请求和业务转发。修改它们会影响所有共用该凭证的渠道。
3. 在渠道详情添加所需操作能力和模型目录，然后[配置模型候选和 Key 授权](routing.md)。Responses HTTP、Responses WebSocket、独立搜索、图片生成和编辑各用自己的规则。凭证导入或模型发现不会替你发布路由。
4. 将客户端 provider 的 Base URL 指向 Gateway `/v1`，用已获渠道授权的有效 Key 发起请求。Codex 客户端请求 `GET /v1/models` 时若带 `client_version` 查询参数或 `originator: codex*` Header，网关会返回 Codex `models[]` 元数据并支持 `ETag` / `304`；可在 Console 模型编辑页通过 `client_capabilities` 与 `service_tiers` 覆盖对应能力声明和可用服务档位。需要独立搜索时，客户端还须打开 `supports_standalone_web_search`。

## 识别凭证状态

管理员开关决定是否启用凭证。认证状态另看 `auth_status`：`reauth_required` 需要重新授权，`uncertain` 表示上次令牌轮换结果不明，`expired` 表示令牌已过期，`valid` 表示未发现认证问题。刷新令牌不会重置额度。网络故障、限速与订阅耗尽分别处理。

达到额度阈值后不接新会话。已有亲和记录的请求仍须通过额度和权限检查。能否使用额外 Credits 取决于[渠道设置](routing.md#订阅额度和额外-credits)。

重新授权或导入同一 workspace/member（个人账号为无 workspace 的同一 user ID）会更新原凭证，保留渠道和路由。多个凭证匹配同一身份时不能自动合并。

换取令牌或导入核验时，网关还不知道是否已有这个账号。未指定传输时使用系统默认，未指定代理时直连。匹配已有账号后，未指定或为 `null` 的选项保留原设置。若这次核验也必须走特定传输或代理，请在连接或导入时明确指定。要恢复继承或解除代理绑定，请编辑已保存的凭证。

## 导入、导出与删除

在凭证列表选择账号可批量启用、停用、导出或删除。**Export credentials 导出的是秘密**：原生 Bundle 默认使用 v4，兼容 Codex v3。两种格式都包含原始 ID/access/refresh Token、账号身份与 enable/quota 设置，还可包含所选代理及其认证信息。它不包含路由权重或渠道归属。管理员确认后才可下载，请按未加密的密钥备份保管。常规列表和详情不能读取 Token。

删除凭证前，先解绑全部引用渠道（包括停用渠道）。删除会擦除已存 Token、解除代理绑定并保留历史请求引用；如需让外部 Token 失效，还要在账号侧撤销授权。删除代理则须先解除凭证和未清理 OAuth 流的引用。

## 刷新 Token 与查看额度

后台每分钟检查凭证，在 access token 接近过期时刷新；默认每 15 分钟查一次额度。管理员也可在凭证页手动刷新。SQLite 上未确认结果的 refresh/reset 不会自动重试，按[未知结果处理](sqlite.md#升级与未知结果)保留证据。

凭证详情显示最近一次观测、各模型的额度窗口、余额、消费上限和权益。不同凭证的观测互不覆盖，即使供应商实际共用余额。快照失效后需重新查询，余额到期后不能再用。查看历史时按资源和周期核对，不用余额差推断某次扣费。

Reset Credits 是重置权益，不是备用余额。仅管理员可选择有效权益并确认兑换。网关先记录操作 ID，再发起兑换、保存结果并重新查询。若结果为 `unknown`，请保留关联 ID，先查询上游确认，切勿直接重试。网关不会自动兑换、购买或充值。

普通用户的[额度查看权](console.md#查看-codex-额度)由用户组授予。

## 按操作调用

| 操作 | 客户端需要注意 |
| --- | --- |
| Responses HTTP | `POST /v1/responses` 需要 `stream: true`，不能带非空 `previous_response_id`。网关将 `store` 设为 `false`，删除 `max_output_tokens`，因此该值不限制订阅账号的输出。成功响应为 SSE。 |
| Responses WebSocket | 配置并开启 `responses-ws` 能力及路由（见[使用 WebSocket](websocket.md)）。顺序发送 `response.create`；可用 `previous_response_id` 在原上游连接续写。与 HTTP 一样不保留 `max_output_tokens`。 |
| 独立搜索 | `POST /v1/alpha/search` 返回非流式 JSON。不复用 Responses 路由；没有可识别 usage 时不估算费用。 |
| 图片 | generation 使用 JSON，edit 使用 multipart；Codex edit 最多 5 张输入图且不接受 mask。支持的字段和值见 [Images 兼容范围](../reference/openai-images.md#codex-供应商)。两者均不使用 Session 亲和。 |

需要压缩 HTTP Responses 时，在对应能力开启 `zstd`；该设置不影响 WebSocket、搜索或图片。请求一旦发往 Codex 就不自动重试。若想让同一会话的搜索和 Responses 使用同一账号，应为各操作明确选择绑定同一凭证的能力：亲和按模型规则隔离，不跨操作选账号。已命中亲和的凭证不可用时，不会为继续该会话而改用另一账号。

## 会话身份与秘密保护

Codex 接入始终自动适配上游会话，不需要填写「上游会话 Header」，也不受[过滤客户端元数据](session-routing.md#过滤客户端元数据)开关影响。网关先按[入站信号](session-routing.md#核对客户端和会话来源)识别客户端和真实会话，再为选中的渠道准备协议字段。

| 客户端 | Codex 上游收到的身份 |
| --- | --- |
| 明确识别为 Codex 且信号无冲突 | 保留合法的 Session、Thread、Window、Turn、缓存键和专属元数据，缺项按协议补齐。正文根会话、子线程和缓存标识可以不同。 |
| 其他客户端，有真实会话 ID | 同一 API Key、逻辑渠道和真实会话对应稳定的 Session 和 Thread。换模型、操作、HTTP 或 WS、重启或跨过七天边界都不变。换 Key、渠道或真实会话则改变。 |
| 其他客户端，无真实会话 ID | 同一 Key 和逻辑渠道下的客户端共用一个周期身份。按 UTC 从 Unix 纪元起每 604800 秒轮换，不从首次请求计时。 |

非原生客户端的 `prompt_cache_key`、Thread 和请求 ID 不能代替真实会话。网关按派生身份填写协议字段，每个逻辑请求使用新的轮次 ID。周期身份不建立真实绑定或账号亲和，不能进入要求真实 ID 的锁定渠道，也不能授权续接。跨窗口的 [WS 精确续接](websocket.md#继续上下文或恢复连接)沿用原连接的身份，独立请求使用新窗口。

开启过滤后，Codex 去掉 `Traceparent`、`Baggage`、调试标签等无关信息，保留适用的协议身份、轮内状态和 Lite 标记。关闭过滤也不会恢复供应商原本就删除的字段，例如 Responses 的 `metadata`、`user` 和 `safety_identifier`。网关用凭证对应的安装 ID 和合成工作区替换客户端本地安装信息、路径和 Git 元数据。`originator`、客户端版本、User-Agent 和合成工作区均在[供应商设置](connector-plugins.md#codex-设置)中维护。

数据库、导出包及其备份需按[秘密保护要求](security.md)管控。出站字段、版本差异及订阅后端行为见 [Codex 接入参考](../reference/codex-oauth-connect.md)。
