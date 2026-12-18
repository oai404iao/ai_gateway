# 配置与容量调优

> 状态：当前。

先从[源码 TOML 模板](../../config.example.toml)或[容器模板](../../deploy/compose/config.example.toml)开始。下文说明哪些值要重启、哪些应在 Console 修改，以及如何给连接池和磁盘留余量。[SQLite](sqlite.md) 使用不同的连接与存储模型。

## 选择配置入口

| 设置 | 修改位置与生效方式 |
| --- | --- |
| 监听端口、数据库、连接器程序及摘要、Console 与认证请求上限、图片编辑缓存、日志目录和容量、诊断存储、观测 | 进程 TOML，重启生效。默认读取当前工作目录的 `./config/config.toml`，可传 `ai-gateway /absolute/config.toml`。相对秘密文件和 spool 路径也按工作目录解析。 |
| 上游超时、重试、被动健康、自动禁用、定时测试、Session 亲和、WebSocket、公共请求上限、诊断策略、模型同步 | 在 Console「系统设置」修改。保存后当前实例发布新快照，其他实例周期重载。 |
| 凭证、接入、渠道、能力、路由、价格和 Key | 在 Console 或其 API 修改数据库配置，随运行时快照生效。 |
| Codex 客户端身份、合成工作区 | Console「插件管理」中编辑[插件设置](connector-plugins.md#3-调整插件设置)。 |
| `AI_GATEWAY_*` 部署变量 | 由 Compose 在创建容器时展开，不是二进制配置。长期设置保存在部署系统或受保护的 Compose env 文件中。 |

Go 候选版至少需要 `[database].url`。数据库缺少 `forwarding_policy` 时，网关用程序默认值创建这条系统设置记录。「恢复默认值」经确认后立即保存并发布当前分节的默认值。恢复 API 地址分节会清空地址列表。

### 升级前清理旧配置

升级前备份当前 TOML，回退旧版本时需同时恢复旧配置。若原先保留诊断文件超过 7 天，先妥善保存仍需排查的文件。新版首次启动就可能按默认的 7 天期限清理文件。

记录自定义值，再从新版使用的 TOML 删除以下内容。残留任一项都会导致启动失败，错误信息给出文件和行列位置。

- 整节删除 `[upstream]`、`[request_retry]`、`[passive_health]`、`[automatic_disable]`、`[scheduled_testing]`、`[session_affinity]` 和 `[models_sync]`。
- 从 `[request_limits]` 删除 `proxy_body_bytes`、`websocket_message_bytes`、`image_edit_body_bytes` 和 `image_edit_file_bytes`。
- 从 `[diagnostics]` 删除 `retention_days`。

Go 版 PostgreSQL 额外使用迁移 0007 绑定日志目录。网关保留库中已有设置，缺失字段使用程序默认值。旧 TOML 中的公共请求上限、模型同步参数和诊断保留天数不会自动导入。

启动后先不要接入流量。在「系统设置」重新应用自定义值，刷新页面确认保存成功。若使用全新数据库，还需核对上游超时、重试、健康检查、自动禁用、定时测试和会话亲和策略。多实例部署时，等各实例加载新快照后再接入流量。

## 监听器与请求体限制

数据面默认监听 `127.0.0.1:3000`。Console 使用独立监听器和 JWT 密钥，生产浏览器经 HTTPS 反向代理访问；来源配置见[部署指南](production-deployment.md)。

在「系统设置 → 请求大小限制」调整公共请求上限。各项范围为 1 字节至 1 GiB，单文件上限不能超过图片编辑总上限。保存后对下一次 HTTP 请求和新建 WebSocket 连接生效，已有连接沿用握手时的值。

| 参数 | 默认值与用途 |
| --- | --- |
| `proxy_body_bytes` | `128 MiB`，适用于 HTTP JSON 请求（含 SSE 流式请求和图片生成）。Responses 使用 zstd 时，压缩前后的请求体各自受此限制。 |
| `websocket_message_bytes` | `16 MiB`，限制客户端发来的 WebSocket 单条消息和单帧。 |
| `image_edit_body_bytes`、`image_edit_file_bytes` | 图片编辑的 multipart 总请求和单个 image/mask 各限 `128 MiB`。总大小包括所有字段、分隔符和各部分的请求头。 |

在 TOML `[request_limits]` 设置本地图片缓存和 Console 请求上限：

| 参数 | 默认值与用途 |
| --- | --- |
| `image_edit_memory_bytes`、`image_edit_spool_directory` | 超过 `1 MiB` 写入本地匿名临时文件；Unix 目录 `0700`、文件 `0600`。 |
| `console_body_bytes`、`auth_body_bytes` | `256 KiB` 管理请求，`16 KiB` 认证请求；插件包上传有自己的限制。 |

## 模型同步

在「系统设置 → 模型同步」配置目录地址（默认 `https://models.dev/api.json`，要求 HTTPS，禁止嵌入凭证或片段）。默认请求超时 15 秒，响应最多 10 MiB，单个模型元数据最多 64 KiB，每次同步最多选择 100 个模型。下次预览、应用或导入时读取最新设置。

## 上游超时

在「系统设置 → 连接与协议」设置建连、等待响应头与流空闲的超时。默认建连 `10 s`，流空闲 `90 s`。普通响应头等待 `30 s`；图片和独立搜索可能在发响应头前完成主要计算，各自有独立的 `300 s` 默认值（`images_response_header_timeout_seconds`、`standalone_web_search_response_header_timeout_seconds`）。

接入上的显式 `response_header_timeout_ms` 优先，注意它使用毫秒，且有效响应头超时必须长于有效建连超时。系统设置的多个分类共用一个 `ETag`；切换页面前保存，遇版本冲突先载入最新值。

## 轮换已有数据库密码

`POSTGRES_PASSWORD_FILE` 只在初始化空数据卷时设置角色密码。轮换前安排维护窗口，用受保护的 `psql` 会话执行 `\password ai_gateway`，同步更新 Gateway 的 `database.password_file` 指向的文件，再重启依赖该密码的实例。仅替换文件不会更改数据库角色密码；删除卷则会删除数据库。

## 连接与日志容量

Go 版共用数据库连接池，PostgreSQL 默认 `database.max_connections = 10`。迁移和管理员连接需要另留余量。回放最多并行处理 8 条，SQLite 串行。旧版的独立日志池、批次和同步间隔设置不再生效。

### 区分两类 spool

| 目录 | 如何规划 |
| --- | --- |
| `request_logging.spool_directory` | 持久财务入口，使用支持预分配及文件/目录同步的本地存储，与数据库成对备份。`spool_max_bytes`（默认 `1 GiB`）包括在途及待核对余量；`spool_min_free_bytes`（默认 `64 MiB`）是文件系统保留空间。容量不足会阻止新请求派发，见[日志入口故障](observability.md#处理日志入口故障)。 |
| `request_limits.image_edit_spool_directory` | 存在单次请求期间的图片 scratch，不备份。使用本地磁盘而非内存盘。改模型时可能同时保留原 body 和重建 body，Codex 转 data URL 还会膨胀。可先按最大并发 edit 数 × `3 × image_edit_body_bytes` 预留，再核对可用容量与实际峰值。 |

`request_logging.spool_directory` 指向本实例专用根目录。本基线首次启动时使用独立空目录；同一实例重启时保留目录及对应数据库。换基线的存储准备见[切换指南](upgrades.md#请求日志目录切换)。

### 原始诊断存储

省略 `[diagnostics].directory` 即关闭本地诊断。配置后，网关按数据库中的设置把未脱敏记录写入 `raw-v1/`，默认容量 4 GiB，默认保留 7 天。不会迁移或清理 `redacted-v1/`。**升级前先检查 `capture_upstream_response`**：库中已启用时，成功请求也会保存。详见[原始诊断](observability.md#原始诊断与异常排查)。

### 日志级别

在 TOML 中配置 `[observability].filter`，重启生效。运行日志写到标准错误，由运行环境负责轮转。调整级别不会关闭请求日志、计费或异常诊断。

```toml
[observability]
filter = "ai_gateway=info,ai_gateway::application::proxy=warn,tower_http=warn"
```

可直接写 `filter = "warn"`，也可用逗号分隔多个目标。`ai_gateway` 控制应用日志。`ai_gateway::application::proxy` 在 `info` 记录完成和换路，`debug` 增加请求接纳事件。`ai_gateway::request_log_metrics` 在 `info` 记录启动恢复和定时重载时的日志积压。`tower_http` 控制 HTTP 服务端错误输出。未指定的子目标继承应用级别；仅指定部分目标且没有全局级别时，其余目标按 `error` 处理。

支持 `trace`、`debug`、`info`、`warn`、`error` 和 `off`。不支持任意 Rust 模块或表达式。未知目标或级别会导致启动失败。命令执行失败仍会写标准错误。

## PostgreSQL 调优

先观察连接池等待、WAL 写入和热账户行锁，再调整连接预算。容器中的数据库参数见[生产 Compose](../../docker-compose.prd.yaml)。
