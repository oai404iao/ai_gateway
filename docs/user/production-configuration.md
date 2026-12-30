# 配置与容量调优

> 状态：当前。

先从[源码 TOML 模板](../../config.example.toml)或[容器模板](../../deploy/compose/config.example.toml)开始。下文说明哪些值要重启、哪些应在 Console 修改，以及如何给连接池和磁盘留余量。[SQLite](sqlite.md) 使用不同的连接与存储模型。

## 选择配置入口

| 设置 | 修改位置与生效方式 |
| --- | --- |
| 监听端口、数据库、可选 Rust 传输的套接字路径、Console 与认证请求上限、实例预算、上传和下游空闲超时、图片暂存、诊断存储、观测 | 进程 TOML，重启生效。默认读取当前工作目录的 `./config/config.toml`，可传 `ai-gateway /absolute/config.toml`。相对秘密文件和 spool 路径也按工作目录解析。 |
| 默认传输、上游超时、重试、被动健康、自动禁用、定时测试、Session 亲和、上游 WebSocket 连接池、单次公共请求上限、诊断策略、模型同步 | 在 Console「系统设置」修改。保存后网关发布新快照。 |
| 凭证及其传输方式和代理、接入、渠道、能力、路由、价格和 Key | 在 Console 或其 API 修改数据库配置，随运行时快照生效。 |
| Codex 客户端身份、合成工作区 | 在 Console 中编辑[供应商设置](connector-plugins.md#codex-设置)。 |
| `AI_GATEWAY_*` 部署变量 | 由 Compose 在创建容器时展开，不是二进制配置。长期设置保存在部署系统或受保护的 Compose env 文件中。 |

Go 候选版至少需要 `[database].url`。网关仅在空库建库时写入完整的 `forwarding_policy`。已有库缺行、缺字段、包含未知字段或值非法时，启动失败。读取、保存其他分节和重置都不会修复损坏的记录。先核对库版本并从可信备份恢复，不要删除策略行来重置设置。

### 保存或重置一个分节

1. 用管理员身份请求 `GET /console/v1/system/settings`，保留响应的 `ETag`。返回的是已存储的值，不代表运行时已发布。
2. 在 `If-Match` 中原样发送该 `ETag`，包括双引号。例如，向 `PATCH /console/v1/system/settings/general` 提交 `{"api_hosts":[]}` 会清空 API 地址，其他分节不变。必须提交该分节的所有字段，不做递归合并。字段错误返回 `422`。版本过期返回 `409`，重新读取并核对差异后再保存。
3. 要恢复当前版本的默认值，使用同样的版本检查发送 `POST /console/v1/system/settings/{section}/reset`，无需正文。只重置指定分节。每次修改后重新读取版本。若发布失败，先核对已保存的值和系统负载中的发布状态。敏感配置未发布时网关拒绝新派发，修正问题后再重载。不要直接重发写请求。

新库不运行定时测试，也不采集原始正文。以下是 `testing` 和 `diagnostics` 分节各自的完整 PATCH 示例：

```json
{"mode":"off","auto_recover":false,"interval_minutes":5,"prompt":"reply '1'"}
```

```json
{"capture_anomalies":false,"capture_upstream_response":false,"skip_image_operations":true,"max_response_body_bytes":4194304,"stream_tail_bytes":65536,"retention_days":7}
```

`global` 和 `failure_only` 都可能产生上游费用。关闭定时测试不影响 OAuth 维护等其他外联。开启任一采集开关都可能保存未脱敏的正文。

### 升级前清理旧配置

按[升级步骤](upgrades.md)检查传输配置并备份 TOML 和数据库。核对 Console 中的单次请求上限、上游超时、默认传输、定时测试和诊断保留天数。保留仍需排查的诊断文件，网关启动后会按期限清理文件。

网关拒绝包含未知字段的 TOML。以下配置不属于当前模板：

- `[plugins]`、`[upstream]`、`[request_retry]`、`[passive_health]`、`[automatic_disable]`、`[scheduled_testing]`、`[session_affinity]` 和 `[models_sync]` 整节。
- `[request_limits]` 下的 `proxy_body_bytes`、`websocket_message_bytes`、`image_edit_body_bytes` 和 `image_edit_file_bytes`。
- `[diagnostics]` 下的 `retention_days`。
- `[request_logging]` 下的 `spool_directory`、`spool_max_bytes` 和 `spool_min_free_bytes`。请求意图写入数据库。请保留 `[request_limits].image_edit_spool_directory`，它用于暂存图片编辑请求。

不要让两个实例同时使用同一凭证。启动后核实接入的显式超时、凭证的传输方式和出站代理，以及策略发布状态，再接入流量。

## 监听器与请求体限制

数据面默认监听 `127.0.0.1:3000`。Console 使用独立监听器和 JWT 密钥，生产浏览器经 HTTPS 反向代理访问；来源配置见[部署指南](production-deployment.md)。

在「系统设置 → 请求大小限制」调整公共请求上限。各项范围为 1 字节至 1 GiB。图片编辑的单文件和请求体上限可独立设置，请求必须同时满足两项限制。保存后对下一次 HTTP 请求和新建 WebSocket 连接生效。已有连接的读取上限沿用握手时的值，新的 `response.create` 还要通过当前大小检查。

| 参数 | 新建或重置 | 用途 |
| --- | --- | --- |
| `proxy_body_bytes` | 128 MiB | HTTP JSON，含 SSE 请求和图片生成。Responses 使用 zstd 时，压缩前后的请求体各自受限。 |
| `websocket_message_bytes` | 16 MiB | 客户端发来的 WebSocket 单条消息和单帧。 |
| `image_edit_body_bytes` | 128 MiB | 图片编辑 multipart 总请求，包括所有字段、分隔符和各部分的请求头。 |
| `image_edit_file_bytes` | 128 MiB | 单个 image 或 mask。 |

在 TOML `[request_limits]` 设置本地图片缓存和 Console 请求上限：

| 参数 | 默认值与用途 |
| --- | --- |
| `image_edit_memory_bytes`、`image_edit_spool_directory` | 超过 `1 MiB` 写入本地匿名临时文件；Unix 目录 `0700`、文件 `0600`。 |
| `console_body_bytes`、`auth_body_bytes` | `256 KiB` 管理请求，`16 KiB` 认证请求。 |

## 实例预算

将以下默认值合入已有的 `[request_limits]`，不要重复声明同一节。每个 Go 进程单独计数，修改后重启。所有列出的值必须为正。图片并发上限即使设得更高，图片请求仍受前台总并发限制。

```toml
[request_limits]
max_in_flight_requests = 128
max_image_requests = 2
max_downstream_websockets = 128
downstream_websocket_idle_timeout_seconds = 600
max_decoded_input_bytes = 268435456
upload_idle_timeout_seconds = 30
image_edit_spool_max_bytes = 1073741824
image_edit_spool_min_free_bytes = 5368709120
```

- 所有 Key 的 HTTP 代理请求和 WS `response.create` 共用 128 个名额。图片生成和编辑合计最多占其中 2 个。健康检查、模型列表和管理面不占用这些名额。定时测试单独串行执行，前台满时跳过本轮剩余探测，不判渠道故障。
- 下游 WS 的 128 个名额包含已准入的握手和存活连接。等待首轮或下一轮消息超过 600 秒会断开，不限制正在生成的响应。上游空闲连接数另见[连接池设置](websocket.md#配置反向代理与连接池)。
- HTTP JSON 与下游 WS 共用 256 MiB 解码输入。已知长度的未压缩 JSON 按声明长度预约，未知长度、zstd 和 WS 按读取的解码字节申请。multipart 原件和转换件另计，见[图片临时目录](#图片临时目录)。
- `upload_idle_timeout_seconds` 范围为 1 至 1800 秒。客户端上传到网关、网关发送到上游各自计时。入站从首次读取 HTTP 正文前开始，只有从原始请求体读到新字节才续期。解压器输出缓存数据不续期。分块上传发出零长度块或尾部字段后，等待末尾空行也受此限制。入站上传结束即停止入站计时。

### 升级前核对单次上限

先在旧 Console「系统设置 → 请求大小限制」或 `GET /console/v1/system/settings` 的 `request_limits` 中查 `proxy_body_bytes` 和 `websocket_message_bytes`。`max_decoded_input_bytes` 至少要等于两者中较大的值。若原来允许单次 384 MiB，先核实机器有余量，再在网关 TOML 中设 `max_decoded_input_bytes = 402653184` 或更高。若资源不足，先在旧 Console 调低单次上限。不要把单次上限写回 TOML。

预算过小会导致启动失败，错误为 `max_decoded_input_bytes must cover proxy_body_bytes and websocket_message_bytes`。运行中保存或重置单次设置也要通过同一检查，冲突时返回 `422`，不发布新值。例如 HTTP 和 WS 的单次上限分别为 32 MiB 和 16 MiB 时，64 MiB 输入预算足够启动，却不足以重置为 128 MiB 的 HTTP 上限。multipart 不计入这项校验。

提高单次上限前先提高网关的实例预算并重启；降低预算时先调低单次上限。重启后在[系统负载](observability.md#观察当前实例)核对实际上限。

## 模型同步

在「系统设置 → 模型同步」配置目录地址（默认 `https://models.dev/api.json`，要求 HTTPS，禁止嵌入凭证或片段）。默认请求超时 15 秒，响应最多 10 MiB，单个模型元数据最多 64 KiB，每次同步最多选择 100 个模型。下次预览、应用或导入时读取最新设置。

## 上游超时

在「系统设置 → 连接与协议」设置建连、等待响应头与流空闲的超时。默认建连 `10 s`，流空闲 `90 s`。普通响应头等待 `30 s`；图片和独立搜索可能在发响应头前完成主要计算，各自有独立的 `300 s` 默认值（`images_response_header_timeout_seconds`、`standalone_web_search_response_header_timeout_seconds`）。

接入上的超时以毫秒为单位，留空的项继承系统设置。显式设置 `response_header_timeout_ms` 会覆盖该接入所有操作的响应头超时。各项超时都填正整数。响应头超时可以等于或短于建连超时。

HTTP 转发按以下阶段计时。整个请求仍受原有的 30 分钟总期限和客户端截止时间限制，换路不重置总期限。

1. 新建连接时，拨号、代理协商和 TLS 握手共用建连时间。复用连接跳过这一步。
2. 向上游发送请求时，若连续 `request_limits.upload_idle_timeout_seconds` 秒未观测到上传进展，网关返回 `504 upstream_upload_timeout`。该值限制空闲时间，不限制上传总时长。Go 按传输层读取本请求正文的进展续期，HTTP/1 还跟踪底层写入。Rust 按上游连接的写入进展续期。
3. 本地传输写完请求头、正文和结束标记后，才开始等待完整的最终响应头。Go 使用原生 HTTP 传输的响应头超时。Rust 在 Hyper 处理请求末段并成功刷新写缓冲后开始计时。本地读完正文或写完进程间消息不算发完，发完也不证明对端已收到。上游提前返回最终响应时，网关直接处理响应，不等待上传结束。`100`、`103` 等临时响应不结束计时。
4. 转发响应正文时使用流空闲超时，读到解码后的正文数据就续期。已经发给客户端的状态码不会因后续超时改成 `504`。

**Go HTTP/2 的已知限制**：上游的流控窗口较小时，传输层一次读取的正文可能要分多次发送。网关看不到这段时间内该流每次写入的进展，也不会用同一连接上其他流的活动续期。如果两次读取之间的间隔超过上传空闲超时，即使上游仍在持续接收数据，网关也可能误报 `504 upstream_upload_timeout`。

定时测试也分阶段计时，单次发送和读取合计最多 30 分钟。普通模型发现的总期限为建连、等头和流空闲三个预算之和。WebSocket 握手和 OAuth 维护任务仍受各自总期限限制。使用可选 Rust Transport 时，网关和 Transport 必须使用同一版本的进程间协议。

系统设置的多个分类共用一个 `ETag`。切换页面前保存，遇版本冲突先载入最新值。

## 轮换已有数据库密码

`POSTGRES_PASSWORD_FILE` 只在初始化空数据卷时设置角色密码。轮换前安排维护窗口，用受保护的 `psql` 会话执行 `\password ai_gateway`，同步更新 Gateway 的 `database.password_file` 指向的文件，再重启依赖该密码的实例。仅替换文件不会更改数据库角色密码；删除卷则会删除数据库。

## 连接与日志容量

PostgreSQL 业务连接池默认 `database.max_connections = 10`。`serve` 还要占用 1 个直连会话，从启动迁移前一直持锁到停机收尾结束。即使业务池上限为 1，也要给网关至少 2 个连接名额。不要使用按事务或语句切换后端的连接代理。迁移命令和管理员连接另留余量。

同一数据库只运行一个网关。新进程发现锁已被占用会直接退出，不会等待接管。网关每秒检查一次持锁会话，单次检查限时 1 秒。丢锁或无法确认时，网关停止新派发，记录 `gateway lock lost` 并以非零状态退出，不会重连抢锁。重启前先确认旧进程已退出，再[核对未结请求](upgrades.md)。

### 图片临时目录

图片编辑的原始 multipart 超过内存阈值后写到 `image_edit_spool_directory`。Codex 的 Base64 JSON 输出也写到该目录，即使原件仍在内存中。文件创建后立即取消目录项，目录看似为空时仍可能占用空间。重读原件不重复计数，最后一个读者关闭后才释放。

按默认单次上限估算，一次大编辑可能同时保留近 128 MiB 原件和约 171 MiB 转换件，另有 JSON 结构开销。两次约需 598 MiB，四次可能超过默认 1 GiB 总预算。调大编辑大小或图片并发时，要一起重算 `image_edit_spool_max_bytes` 和卷容量。

写入前，网关检查已写字节与待写预约之和是否超预算，再检查写入后可用空间能否保留 `image_edit_spool_min_free_bytes`，默认 5 GiB。任一检查失败即拒绝这次写入，不等待空间。该检查不能阻止其他进程同时写满磁盘。按[部署指南](production-deployment.md#5-记录存储与运行身份)隔离卷并给数据库提交和恢复留出空间。

### 停机与财务排空

收到 `SIGTERM`、`SIGINT` 或监听器异常退出时，网关停止接收新业务和派发新请求。只有已取得最终派发许可的本次尝试可以继续。网关不再发起下一次重试、下一轮 WebSocket 请求或新的付费探测。`server.shutdown_grace_period_seconds` 默认 60 秒，到期后网关强制取消剩余请求。原请求的超时仍然有效。

请求提前结束或宽限到期后，`request_logging.shutdown_drain_seconds` 开始计时，默认 60 秒。处理者退出、必要的结果保存、首次结算、财务重试和资源关闭共用这段时间。财务重试在宽限期内也会继续，只提交原请求的冻结事件，不重发上游。普通请求日志和诊断最多共用剩余时间中的 2 秒，允许丢弃。

Compose 为网关预留 180 秒。调大上述配置时，确保容器停止时间长于两段预算之和。使用独立 Rust Transport 时，先等网关退出再停 Transport。

到期仍未完成收尾，网关以非零状态退出。若出现 `gateway accounting unfinished`，按 `first_ids`、`retry_ids` 和 `unknown_ids` 核对待首次结算、待重试和准入提交结果未知的请求。重启后检查遗留意图，没有可信终态时不要重发或按零金额结算。

### 原始诊断存储

省略 `[diagnostics].directory` 即关闭本地诊断。配置后，网关默认只把生命周期摘要写入 `raw-v1/`，默认容量 4 GiB，默认保留 7 天。不会迁移或清理 `redacted-v1/`。升级前同时检查 `capture_anomalies` 和 `capture_upstream_response`，后者开启时成功请求也会保存原文。详见[原始诊断](observability.md#原始诊断与异常排查)。

### 日志级别

在 TOML 中配置 `[observability].filter`，重启生效。运行日志写到标准错误，由运行环境负责轮转。调整级别不会关闭请求日志、计费或异常诊断。

```toml
[observability]
filter = "ai_gateway=info,ai_gateway::application::proxy=warn,tower_http=warn"
```

可直接写 `filter = "warn"`，也可用逗号分隔多个目标。`ai_gateway` 控制应用日志。`ai_gateway::application::proxy` 在 `info` 记录完成和换路，`debug` 增加请求接纳事件。`ai_gateway::request_log_metrics` 在 `info` 记录启动状态及定时采样的财务和日志队列指标。`tower_http` 控制 HTTP 服务端错误输出。未指定的子目标继承应用级别；仅指定部分目标且没有全局级别时，其余目标按 `error` 处理。

支持 `trace`、`debug`、`info`、`warn`、`error` 和 `off`。不支持任意 Rust 模块或表达式。未知目标或级别会导致启动失败。`off` 仍保留命令失败摘要，包括启动失败阶段或停机时的未结请求 ID。标准错误输出阻塞时，网关会丢弃后续输出，不等待日志接收端恢复才退出。此时按数据库中的遗留意图核对。

## PostgreSQL 调优

先观察连接池等待、WAL 写入和热账户行锁，再调整连接预算。容器中的数据库参数见[生产 Compose](../../docker-compose.prd.yaml)。
