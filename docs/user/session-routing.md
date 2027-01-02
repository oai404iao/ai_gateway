# 配置客户端范围和会话路由

> 状态：当前。

同一把 Gateway API Key 可以供多个客户端使用。要让一条渠道只接收 Codex 请求，限制客户端范围。要让一段对话进入该渠道后不能转出，再开启锁定。上游只要求请求带一个会话头时，单独填写头名即可。

## 配置逻辑渠道

先建好[路由并授权 Key](routing.md#建立第一条路由)。在 Console「渠道配置」打开逻辑渠道详情，修改以下设置，保存后重新打开详情核对。设置对该渠道的所有操作生效。

| 设置 | 新建默认值 | 何时修改 |
| --- | --- | --- |
| 客户端范围 `allowed_clients` | `[]`，不限 | 选「指定客户端」时至少选一项。`["other"]` 只允许未识别的客户端。显式全选仍会排除信号冲突和将来新增的类型。 |
| 进入后锁定渠道 `lock_session` | `false` | 开启后，不接收缺少真实会话 ID 的业务请求。已锁会话不能换渠道，关闭开关也不解锁。 |
| 上游会话 Header `upstream_session_header` | `null`，不额外注入 | 只填一个上游要求的 HTTP 字段名，如 `X-Partner-Session`。清空时提交 `null`。 |
| 过滤客户端元数据 `filter_client_metadata` | `false` | 要减少发往本渠道的客户端标识和追踪信息时开启。不会改变网关的会话绑定或关闭 [Codex 会话适配](codex.md#会话身份与秘密保护)。 |
| 上游 User-Agent `upstream_user_agent` | `""`，沿用原有规则 | 要为 General 渠道[固定上游 User-Agent](#固定上游-user-agent) 时填写。清空时提交 `""`。 |

使用 Console API 新建时可省略表中各项。全量 `PUT` 必须提交表中所有设置及其他必填字段，并携带 [If-Match](console.md#保存并发与删除)。过滤开关只接受 `true` 或 `false`。传入 `null` 或为不支持过滤的接入开启过滤会返回 `422`。非法头名和未知、重复或为 `null` 的客户端项也会返回 `422`。版本冲突返回 `409`，请重读后再改。复制渠道会沿用已保存的设置，不会复制会话绑定。

## 按凭证映射会话身份

在上游凭证上开启 `session_identity_mapping_enabled` 后，网关将请求里的会话、轮次和上下文窗口 ID 换成该凭证下的稳定 ID。网关仍用原始会话判定渠道绑定和记录日志。WebSocket 续接沿用首次握手的映射决定。

关闭开关不会清空映射，重新开启后可以复用。删除凭证时一并删除映射，不删除已结算的请求事实。

## 固定上游 User-Agent

在「渠道设置 → 上游 User-Agent」填写单行值，如 `Partner/1.0 (Linux)`，不要加 `User-Agent:` 前缀。保存后随新配置生效，无需重启。HTTP 请求、SSE 请求、WebSocket 上游握手和渠道推理探测都按目标渠道决定取值。重试换渠道时重新取值。

- **General**：填写后覆盖客户端和请求头变换产生的 `User-Agent`，开启元数据过滤也会发送此值。清空后恢复原有过滤和变换规则。如果凭证用 `User-Agent` 作为自定义认证头，渠道值必须留空。
- **Codex**：始终使用 [Codex 身份配置](connector-plugins.md#codex-设置)中的 User-Agent。未配置时使用内置默认值。渠道值会保存，但 Codex 不会回退到它。

网关去掉字符串两端的空格和水平制表符。剩余值最多 1024 个可打印 ASCII 字符，空串表示不覆盖。传入 `null`、换行、内部制表符等非法值或与认证头冲突时，API 返回 `422`。

此设置不改变客户端识别、会话绑定、路由或计价。[原始诊断](observability.md#原始诊断与异常排查)中的请求头记录客户端原值，不代表上游收到的值。

## 过滤客户端元数据

在「渠道设置」的「上游会话 Header」下方开启「过滤客户端元数据」。网关仍按入站信息识别客户端、校验服务档位和绑定真实会话。开关只影响本渠道发往上游的请求。重试换渠道时按新渠道的设置处理。要让所有请求都经过过滤，请检查所有可选渠道，包括备用渠道。

保存后，已获最终派发许可的请求可按原设置完成。后续重试和新的 WS `response.create` 必须符合当前设置。切换开关不会解除会话锁，但旧策略下的空闲连接会失效。若无法精确续接，请按[恢复步骤](websocket.md#继续上下文或恢复连接)重新发送完整输入。

General 开启过滤后，即使请求来自 Codex 客户端，也按下表处理。关闭时沿用公共白名单和渠道变换。

| 位置 | 开启后的处理 |
| --- | --- |
| 请求头 | 不沿用客户端的会话、线程、追踪、请求 ID、User-Agent、SDK、组织和项目等标识。保留 `Idempotency-Key`、作为有效档位来源的 `OpenAI-Service-Tier`，以及受支持的 WS 协商和 Lite 标记。 |
| Chat 和 Responses | 删除顶层 `metadata`、`user`、`prompt_cache_key`。Responses HTTP 和 WS 的 `response.create` 还会去掉原始 `client_metadata`，只重建必要的协议标记。保留已获准的 `safety_identifier`、`conversation`、`previous_response_id` 和缓存行为参数。 |
| 图片和独立搜索 | 删除图片生成的顶层 `user` 和图片编辑的所有 `user` 文本部分。独立搜索不额外删除正文字段，保留 `id`。 |
| WS 中断 | 仅发送已校验的 `type`、`response_id` 和受支持的可选 `mode`。 |

网关先过滤客户端请求头，再执行渠道变换，因此 `rename` 不能转发被过滤的原值。管理员配置的固定头仍可发送。正文在渠道变换后过滤，模板添加的同名顶层字段也可能被删除。开启前请核对[请求倍率](billing.md#在-console-编辑价格)、缓存命中、标签回显和上游安全归因。若上游依赖客户端动态指定项目或用 `user` 区分最终用户，请先确认兼容性。

**过滤不保证匿名。** URL 查询参数、提示词、工具参数中的 `user`、文件名、文件内容和图片 EXIF 都不在过滤范围内。上游仍可通过凭证、续接 ID 或协议字段关联请求。[本地日志和诊断](observability.md#原始诊断与异常排查)仍可能记录入站原值。Codex 接入使用[自己的协议规则](codex.md#会话身份与秘密保护)，不套用 General 的会话字段删除规则。

## 核对客户端和会话来源

网关从原始请求识别应用，在渠道变换前读取通过白名单的正文。请求头名称不区分大小写，`session-id` 与 `session_id` 不同。`Connection` 点名的头不参与识别。识别信号可以伪造，不能代替 Key 鉴权。选用 Codex Provider 不代表请求来自 Codex 客户端。

| 应用与配置值 | 应用信号 | 用于绑定的真实会话 ID |
| --- | --- | --- |
| Codex `codex` | User-Agent 产品或 `Originator` 为 `codex_cli_rs`、`codex-tui`、`codex_vscode`，或以 `Codex` 加空格开头 | Responses 优先 `client_metadata.session_id`，再取 `x-codex-turn-metadata` 中的 `session_id`，最后取 `session-id`。子线程共享根 ID 时共用渠道。 |
| Claude Code `claude_code` | `claude-cli/…` 或右列专用头 | 原生转发和跨协议转换都读取 `x-claude-code-session-id`。 |
| OpenCode `opencode` | `opencode/…` 或右列专用头 | 只认 `x-opencode-session-id`。分叉时，`x-opencode-session`、`x-session-affinity` 和 `x-session-id` 可能仍指向父会话。 |
| Pi `pi` | `pi/…`，其他应用的专用信号优先 | Responses 取 `session-id`，Chat 取 `session_id`。明确识别为 Pi 时，HTTP Responses 和 Chat 也接受 OpenRouter 格式的 `x-session-id`，同时提供两种 ID 时须一致。Chat 的 `x-session-affinity` 仅用于核对 ID，不能单独作为会话来源。Messages 和 Gemini 不读取这些头作为 Pi 会话 ID。 |
| Grok Build `grok_build` | `grok-shell/…` 或 `x-grok-client-identifier: grok-shell` | `x-grok-session-id`。摘要请求的 `x-grok-conv-id` 不算。 |
| ZCode `zcode` | `ZCode/…`，或 `X-ZCode-App-Version` 配合 `X-Title`，后者取 `Z Code@cli` 或 `Z Code@electron` | `x-session-id`，保留前缀。不要为不同对话覆写成固定值。 |
| OMP `omp` | `omp/…` | `x-session-id` 或 `session-id`。自定义其他头名不会自动成为来源。 |
| DSH `dsh` | `deepseek-harness/…` 或右列专用头 | `x-deepseek-harness-session-id`，Responses 也接受 `session-id`。自定义 Chat 不一定带头。 |
| Other `other` | 无充分应用信号 | `session-id` 或 `x-session-id`。即使识别不出应用，仍可查到原绑定。 |

网关按 User-Agent 产品匹配，忽略注释。通用 SDK、模型名、`client_version` 或单独的 `session-id` 不能证明应用类型。OMP 的 WS 握手若缺少 User-Agent，可发 `X-Gateway-Client: omp` 补充声明。声明只用于网关，不转发。声明与明确应用不符，或多个强信号冲突时，只能走不限客户端的渠道，不能借 `other` 进入受限渠道。

ID 去掉两侧空格后为空，按缺失处理。其余须为 1 至 512 字节的可见 ASCII，不含空格、控制符或逗号。标准带连字符 UUID 统一为小写，其他值区分大小写。同一身份的等价来源必须一致。`prompt_cache_key`、请求、轮次、线程、窗口 ID 和 `previous_response_id` 都不能代替真实会话 ID。

## 判断能否换渠道

同一 Key 下复用同一真实 ID 的调用方共用绑定，即使客户端不同。换 Key 或用新 ID 开始对话时重新选路。[持久绑定](upgrades.md#备份会话绑定)只记录逻辑渠道归属，不保存或迁移聊天历史，也不保证上游共享上下文。

例如，A 只接收 Codex 且开启锁定，B、C 不限客户端且允许迁移：

1. Pi 不能选 A。Codex 新会话可以直接选 A，也可以按优先级和权重选中 B。
2. 已在 B 的会话换模型、操作或在 HTTP 与 WS 间切换时，仍优先在 B 找可用能力，即使 C 的优先级更高。B 不可用且允许换路时可转到 C，也可进入 A。后续优先用新渠道。
3. 一旦锁在 A，重启、换模型或重试都不能转到 B 或 C。若 A 不支持新操作、被停用、删除、撤权或暂不可用，网关拒绝本次请求，保留锁。同名重建的渠道不能接管旧锁。

每次选路仍检查授权、客户端范围、模型、操作、凭证、额度和健康状态。严格账号绑定和精确续接也必须满足。换凭证不改变逻辑渠道，但旧连接或账号约束可能失效。普通渠道允许迁移，不代表每轮都按权重重新分流。

**锁在派发前生效。** 网关在发送 HTTP 请求或写入每轮 WS `response.create` 前提交绑定，不等上游成功。请求准备失败、只升级 WS 或上游 WS 拨号失败不会新建锁。提交后即使最终许可被撤销、进程退出或 HTTP 建连失败，锁也会保留。开启锁定不批量修改普通绑定，下一次选中并提交到该渠道时才锁定。关闭后，原有锁继续生效。

没有真实 ID 时，只能选择普通渠道，不查找最近一次会话，也不写绑定。Pi 自定义 Chat、Grok Build 启动请求和 OMP 辅助请求都可能不带会话头。若需要这些调用，请保留合适的普通渠道。代理删改 ID 会破坏连续性。

## 配置上游会话头

填写头名后，网关在渠道变换、元数据过滤和供应商协议适配完成后设置一个 UUIDv8，替换同名字段的所有旧值。HTTP 请求和 WS 上游握手使用同一规则。留空时 General 不额外注入会话头，Codex 仍会自动适配身份。

| 请求 | 上游收到的值 |
| --- | --- |
| 有真实 ID | 同一 Key、逻辑渠道和会话对应一个稳定值。换模型、操作或重启不变，换其中任一身份则改变。 |
| 无真实 ID | 同一 Key 和渠道在同一 UTC 七天窗口共用一个值，不分模型或客户端。窗口从 Unix 纪元起每 604800 秒切换，临近边界首次使用也可能马上轮换。一次请求的重试沿用原窗口，换渠道重新计算。 |
| 定时推理探测 Probe | 每次探测使用独立值，不用用户 Key，也不写用户绑定。[探测仍可能收费](routing.md#管理故障转移自动禁用与定时测试)。OAuth 刷新、额度查询和管理请求不注入。 |

**补头不等于隔离对话。** 无 ID 的两段对话可能共用一个值。这个值不能建立绑定、命中账号亲和或证明可以续接。若上游要求每段对话独占一个值，请确保客户端始终发送真实 ID。普通渠道没有单独拒绝无 ID 的开关，不要为补头开启单向锁定。

头名不要带冒号、空格、值或模板。不能占用认证、Cookie、代理身份、User-Agent、Originator、追踪、内容和协议控制字段。不能与凭证自定义认证头、Provider 自有头或生效请求变换的 `set`、`remove`、`rename` 任一端重名，比较时忽略大小写。变更凭证或变换时也会检查。Codex Provider 自行关联会话、线程、窗口和轮次，不能用通用配置覆盖它的 `session-id`。要求原始值、签名或多字段关联的上游需要专用适配。

## 处理会话错误

下表适用于网关本地拒绝。WS 升级后通过错误帧返回。认证、限流、全局额度、输入格式、服务档位和系统故障按各自错误处理。已有可交付的上游响应或已开始的流不会被后续选路错误替换。

| 状态与错误码 | 处理 |
| --- | --- |
| `400 invalid_session_id` | 检查非法值、重复头和等价来源冲突。网关不会把非法 ID 当成缺失。 |
| `400 session_id_required` | 其余条件满足的渠道都要求真实 ID。提供稳定 ID，或为无 ID 调用配置普通渠道。 |
| `404 model_not_found`、升级前 `426 websocket_unavailable` | 核对 Key、客户端范围及操作。不会列出只对其他客户端可见的模型。 |
| `409 session_channel_unavailable` | 锁定渠道无法处理本次请求。要重新选路，请新开会话。重连不解锁。 |
| `409 session_route_busy` | 同会话正占用其他渠道或选路版本已过期，本次尚未执行。稍后重试原会话。同渠道可并行，换渠道要等在途请求及收尾结束。 |
| `503 session_routing_unavailable` | 绑定读写失败或无法确认提交，网关不派发该次尝试。检查数据库，恢复后用原 ID 重试，不要清空绑定。 |
| `404 previous_response_not_found` | 仅续接状态不可用时，按[续接恢复步骤](websocket.md#继续上下文或恢复连接)重发完整输入。 |

自动重试仍受[发送状态与重试策略](data-plane.md#转发响应与重试)限制。执行结果不确定时不要重放。HTTP 请求带 `previous_response_id` 且已有绑定时，不跨原渠道回退。网关不保证跨进程定位响应 ID。排查实际选路见[生命周期诊断](observability.md#原始诊断与异常排查)。
