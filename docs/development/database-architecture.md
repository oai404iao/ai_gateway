# 数据库与控制面架构

> 状态：当前。schema 以两后端的有序 migration 为准，本文说明数据所有权和事务边界。

数据库保存配置、身份与会话、供应商设置、财务事实、查询投影和审计。
数据面从不可变快照读取路由和授权，财务准入与结算仍逐请求访问数据库。PostgreSQL 和 Linux SQLite
实现相同业务契约，但连接、锁、金额编码和备份方式不同。

## 目录

- [存储与运行时](#存储与运行时)
- [实体与所有权](#实体与所有权)
- [控制面提交与发布](#控制面提交与发布)
- [财务事实与查询投影](#财务事实与查询投影)
- [迁移与升级](#迁移与升级)
- [修改数据库的流程](#修改数据库的流程)

## 存储与运行时

| 层 | 所有权与边界 |
| --- | --- |
| TOML | 监听器、数据库、秘密文件等进程配置 |
| 控制面数据库 | 身份、授权、路由、上游拓扑、动态策略及审计 |
| `routing.Snapshot` | 完整编译后的不可变配置；数据面选路和策略读取来源 |
| 独立 Codex 凭证状态 | Token、刷新 generation、额度观测及维护生命周期 |
| 数据库财务与投影 | 不可变计量事实、唯一结算回执、请求意图及日志/排行榜投影 |

同一数据库只允许一个网关实例运行。PostgreSQL 在业务连接池外用专用连接持有运行锁。[SQLite](sqlite-backend.md#连接与事务) 独占目录和文件，主池只有一条读写连接，排行榜另用只读连接聚合。

## 实体与所有权

表、列、约束和种子数据见 [PostgreSQL](../../migrations/) 和 [SQLite](../../migrations/sqlite/) 迁移脚本。

| 领域 | 主要实体 | 所有权 |
| --- | --- | --- |
| 身份与授权 | `users`、`user_groups`、会话、邀请、注册码、`api_keys`、`api_key_policies` | Console 身份、角色、生命周期、具体 Key 及自助授权范围 |
| 上游拓扑 | `upstream_credentials`、`upstream_accesses`、`routing_groups`、`upstream_channels`、`channel_capabilities` | 认证、接入、组织、绑定和操作能力分别配置 |
| 模型路由 | `models`、`model_routing_profiles`、`model_operation_rules`、`model_capability_tiers`、`model_capability_candidates` | 客户端计价身份、操作规则、priority/strategy、显式能力/wire-model/weight |
| 授权目标 | `api_keys`、`api_key_policies` 的 `allowed_group_ids` / `allowed_channel_ids` | 分别保存所选组与直接渠道 UUID，不把组成员复制为直接选择 |
| OAuth | `oauth_credentials`、`oauth_flows`、组可见性 | OAuth 材料与提供方状态；不拥有渠道拓扑 |
| 凭证额度 | `credential_quota_snapshots`、`credential_quota_history`、`quota_reset_events` | 按凭证记录最新观测、资源历史与手动兑换 |
| 辅助配置 | `proxies`、`config_templates`、`system_settings`、`provider_settings` | 网络、变换、动态通用策略及供应商设置 |
| 财务 | `request_metering_facts`、`request_settlements`、`request_intents` | 不可变终态事实（含可空凭证 ID）、唯一扣款权及未关闭意图 |
| 查询与审计 | `request_logs`、排行榜周期/条目、`audit_logs` | 可查询投影、统计快照及控制面审计 |
| 派发身份 | group/channel/model-rule identity registry | 保留当前账本中派发、模型与渠道的稳定引用，用于查询，不是授权表 |

### 上游身份、能力与渠道授权

- 静态凭证是认证材料与精确目标范围的唯一来源；OAuth Token 由 Codex 扩展持有。
  凭证不属于组或 pool，导入凭证不创建接入、渠道、能力或候选。
- 接入拥有供应商 ID、Base URL 和超时。凭证拥有出站代理和可选的 `transport_kind`。逻辑渠道绑定接入、可选凭证和管理组。旧版 `upstream_accesses.transport_kind` 只供[升级迁移](../user/upgrades.md#升级前检查传输方式)读取，运行时不再使用。
- 能力拥有操作、模型目录、独立健康、变换、压缩、探测、倍率及状态统计开关。
  操作决定 HTTP、SSE 或 WebSocket 的可用范围；能力不能改绑所属渠道或操作。
- 凭证、接入、渠道绑定和能力各有连接 revision。轮换、禁用、范围变更及
  A → B → A 改绑均不能恢复旧 WebSocket continuation。
- `models.source_model_id` 标识客户端计价模型。每个模型至多关联一个路由 profile，关联后不能再修改 `source_model_id`。
  操作规则按 `(profile, operation)` 唯一，启用规则必须有非空层。
  候选显式保存能力/wire-model/weight；同层只禁止完全相同组合，组不参与动态展开路由。
- 快照从 Key 所选组的当前成员和直接渠道授权记录推导有效授权，组选择不生成逐渠道授权记录。
  已授权渠道的后续能力共享授权，但仍需路由、目录、
  开关、健康和准入全部满足。
- 删除能力在同一事务撤销其全部候选、清理空层、停用无候选规则并推进相关规则 ETag。
  删除逻辑渠道要求先退役能力，删除管理组要求先清空成员。
- 请求的凭证归属在选路快照中捕获；渠道改绑不改变历史或在途费用，无认证请求不能借用当前绑定推算身份。

完整配置约束见[上游身份、能力与路由](upstream-identity-capabilities.md)。

### 墓碑与动态策略

用户、组、Key、模型及上游资源按各自生命周期保留墓碑。活动读取过滤
`deleted_at IS NULL`；历史查询和结算仍按原 UUID 读取。自然名称可重用，UUID 不可恢复或复用。
删除模型会停用操作规则、撤销候选并成对清空探测模型引用，不删除历史事实。
用户匿名化、组成员迁移和秘密擦除见[控制面软删除](soft-deletion.md)。

`system_settings.forwarding_policy` 保存默认传输、超时、精确候选重试、被动健康、自动禁用、
定时测试、Session affinity、Responses WebSocket、公共请求上限、诊断策略和模型同步参数。
供应商模块解释其设置和隐私策略，不作为 host 通用系统设置解释。
空库在建库事务中写入 `internal/forwarding/defaults.json`。已有库缺行或策略无效时不能启动。[解析器](../../internal/forwarding/policy.go)区分运行时配置与存储值，兼容[旧模型同步配置](../user/production-configuration.md#模型同步)。新增必填字段要通过增量迁移补齐。

## 控制面提交与发布

```text
身份、权限和版本检查 → 事务内修改与候选校验 → 审计和提交 → 发布路由快照
```

数据库提交和内存发布不是同一事务。旧快照仍在内存中，不代表它能授权新派发。[Runtime.View](../../internal/routing/publication.go) 根据发布状态决定能否取得快照：

- [敏感变更](../../internal/routing/write.go)正在提交、提交结果未知或已提交版本尚未发布时，`View` 返回 `nil`。提交结果未知时，普通重载也会返回 `ErrUnknown`。确认未提交的变更不推进版本。
- 切换快照期间，调用方等待切换结束或状态变化。[Runtime.Confirm](../../internal/routing/permit.go) 不会在切换中签发许可。检查所用的快照已变时，派发方必须重新核对。
- 没有阻断派发的变更时，例行重载失败不影响上一份有效配置。[更新模型价格](../../internal/catalog/mutate.go)时，只有 `source_model_id`、启用状态和档位权限均不变，且新旧计费策略都能解析，才走 `CommitPrice`。`PricePending` 本身不阻止派发。新价格发布后用于新计划，不追溯改写已有计划。

## 财务事实与查询投影

- 事实和回执不得外键依赖日志；日志投影失败不阻塞已验证费用的结算。
- 同一事务写计量事实、认领合格回执、按新增非零回执更新账户并删除意图。重放同一终态不重复扣款。
- Console `billed_at` 由回执派生。usage、费用统计、排行榜读取事实；
  成本非 NULL 不等于已结算，也不等于提供方账单。
- 每个逻辑请求最多一条[查询日志](../../internal/requestlog/entry.go)，记录请求时的模型、渠道、最终上游模型、用量、有效价格和费用等。日志行不保存提示词、成功响应正文、完整请求头或凭据。
- HTTP 和 WS 共用[入站识别结果](../../internal/relay/prepare.go)。`request_logs` 记录客户端类型、会话来源和通过校验的明文会话 ID，不从上游请求、绑定摘要或诊断文件反推。三项不写入计量事实或结算回执。个人日志查询按登录用户限定范围，只有管理接口返回渠道组和渠道的 ID、名称。
- [诊断记录](../../internal/diagnostics/lifecycle.go)可包含逐次尝试的摘要，不参与结算。

金额、回执资格和未决请求的处理见[计量、结算与故障恢复](independent-metering.md)。

## 迁移与升级

PostgreSQL（`migrations/`）和 SQLite（`migrations/sqlite/`）各自维护有序前向迁移链（从 `0001_baseline.sql` 起按序执行后续版本迁移）。PG 在同一事务持有 advisory lock，校验已应用迁移前缀与校验和并按序应用待执行迁移；重开要求已有历史记录与当前迁移链前缀完全匹配且成功，不允许跳过、篡改或回退。版本号相同不代表校验和与初始化历史相符。SQLite 文件身份与所有权检查独立于业务迁移链，见[生命周期](sqlite-lifecycle.md)。

已发布的基线和增量脚本不能改写。`store.Open` 只在空库初始化时写入默认转发策略。已有库必须通过身份、迁移历史和基线结构检查。检查失败时拒绝打开，不重建库或改写迁移记录。操作步骤见[升级与恢复](../user/upgrades.md)。

## 修改数据库的流程

1. 同时核对两后端的 schema、约束、种子与数据库初始化契约。
2. 同步持久化 DTO/查询、领域校验、完整快照编译器及 mutation。
3. API 变化先改 OpenAPI，再生成前端类型；数据库结构不在 Markdown 逐列复制。
4. 使用隔离的数据库/文件库验证空库初始化、当前基线重开、旧历史拒绝、失败回滚和直接 SQL 约束；不操作共享业务库。
5. 运行对应 PostgreSQL/SQLite 契约、Go 单测、Console spec 和系统 E2E。
   SQLite 生命周期/恢复变化同时验证真实 CLI 与成对备份恢复。
6. 同步操作说明并运行文档检查。测试通过不替代真实规模的发布前恢复演练。

## 来源

- `internal/store/`：仓储、错误翻译、migration runner。
- `internal/routing/`：完整候选编译与原子快照。
- [Console OpenAPI](../openapi/console-v1.yaml)：管理接口权威契约。
- [当前架构](architecture.md)、[运维接口](../user/README.md)。
