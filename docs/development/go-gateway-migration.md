# AI Gateway 从 Rust 迁至 Go 的实施计划

> 状态：已按授权完成本地双库交接和源码切换，主仓已移除 Rust 实现。生产未切换。原始对照版本为 Gateway `d6a69b2`，连接器 `da66f85`，均已合入 response-observer-v4。

把公共入口、通用上游和所有数据库写入留在一个 Go 进程。仅启用 Codex 时，由 Go 启动一个常驻 Rust 子进程，**连同当前实际拨号的代码一起迁走**。本地 Unix socket 每次 HTTP 尝试一条连接，每个下游 WS 会话一条双向连接。保留 React、现有数据库以及两种存储的业务约束。停机切一次，不双写。

实施顺序为 P0 到 P9。P0 从主线开始。P1、P2、P3、P4 可从 P0 独立开始，单人按编号做即可。P5 等 P1、P2，P6 等 P3、P4、P5，P7 等 P1、P3、P4、P5，P8 等 P6、P7，P9 等 P8 和切换授权。每步的范围和检查见末节。旧版只在切换前担任生产版本和离线对照，未完成的 Go 版本不接生产流量。

## 当前实现和证据

以下是本地结果。第 1 至 8 节保留原始调查、验证标准和回退边界。清单中的实现项和验收项分开记录。

- `cmd/gateway` 支持 Go 1.27.3、Linux、`CGO_ENABLED=0`。SQLite 选用 `ncruces/go-sqlite3`，保留 15 个 UDF、连接时钟和安全标志。两库原有的 12 个迁移未改。PostgreSQL 新增 `0007_journal_database_identity.sql`，用于拒绝跨库回放。旧程序不可直接接管已升级的库。
- 普通 HTTP、SSE 和 WS 由 Go 转发。Codex 子进程持有上游连接；Go 校验可执行文件摘要和 Unix 对端身份。旧原生库只供对照，Console 不再安装或加载它。控制台从 160 个操作中移除 5 个原生包管理操作和 10 个通用外部 OAuth 操作，保留明确的 Codex 接口。`e2e/go_parity/retired_operations.json` 列出移除项。其余 145 项通过路由和未登录访问检查，还缺逐项成功与越权对照。
- 按请求预分配日志文件。派发前同步意图，收到终态再同步记录。PostgreSQL 最多并行处理 8 条，SQLite 串行。先写计量和待结算记录，再独立结算、投影。缺可信终态的请求留待核对，不推断零费用。价格优先采用响应观测档位，缺失时回退请求档位。
- 已在临时 PostgreSQL 18.4 和 SQLite 完成旧版交接。旧版写入 Chat，停机后换独立日志目录，Go 接管原库并写入 Responses SSE。重启核对费用 `0.015`、`0.006`，余额 `9.979`，已用额度 `0.021`。复现命令见[开发环境](getting-started.md)。这不是部署库恢复演练。
- 真实 Rust 子进程配合回环上游验证首事件、SSE 终态早于 EOF 结算、WS 续接、压缩协商、中断和迟到拒绝。杀死子进程后，已派发请求返回不确定，不自动重发；新请求可拉起新进程。旧版共享传输与新子进程在回环地址各采集 5 次 HTTP 和 5 次 WS ClientHello。去除随机字段并按类型排序扩展后，HTTP 316 字节、ALPN `http/1.1`，WS 301 字节、无 ALPN，两端一致。扩展原始顺序随机，未验证会话恢复、代理 TLS 或完整证书路径。
- `make check-fast`、`make verify-go`、`make verify-console` 通过。Console 有 321 个单测和 91 个使用 mock API 的 Chromium 用例。Go 测试另指定实际连接器和隔离数据库。IPC 帧和 SSE/JSON 分块 fuzz 分别运行 5 秒和 8 秒。删除后并发运行 Chromium 和 Go 测试时，88 项通过、3 项失败；这 3 项单进程重跑均通过。
- 只复制 Go 源码、模块清单、SQL、契约和已构建的 Console 资源到私有目录。在 PATH 中无 Cargo、rustc，`GOPROXY=off`、`CGO_ENABLED=0` 的环境，使用已有模块缓存编译并测试，连接器使用预编译文件。首次缺少 OpenAPI 测试输入，并复现了一次 WS 终态已经送达、连接尚未归池导致的续接 404。补齐输入并让同一身份的续接等待终态交接，重跑全套通过，随后 `internal/relay`、`internal/journal` 连续 15 轮通过。
- P7：定时探测覆盖普通上游、代理、显式绕过及经认证代理访问的 Codex Responses。首次切换时诊断只存脱敏元数据，后续已恢复[原始诊断](../user/observability.md#原始诊断与异常排查)，保留期和 WS 池限制随设置更新。负载面板将未知指标显示为“—”，不把未知失败数当成零。
- P8：`make verify-cutover` 使用本地旧程序、真实连接器、临时数据库和模拟上游。两库核对 42 张业务表、436 列、外键和种子数据。真实 Chromium 编辑配置后再转发；数据库中断、强杀重放、重复终态、备份恢复和容量拒绝均有回归。另测了短写、同步失败和外层 umask 022 下 SQLite 强杀重启。临时 systemd 用户单元与断网 Docker 容器通过登录、连接器状态和重启检查。
- P8 短负载：Chat、Responses 各测 JSON 和 SSE，并发 1、32、128，每项发压 1 秒。删除前五轮分别核对 8,352、8,662、7,679、8,833、6,577 笔，日志、事实和回执数量一致，费用、余额、额度和最终积压符合预期。删除后复测 12 项，共 7,694 笔，模拟费用 78.429 美元，三种记录数量一致且无积压。这不是长稳测试，也不能证明相对旧版提速。
- P9：所有者授权以本地演练通过为源码删除条件。删除了主仓 Rust 工程、原生插件宿主和旧测试工具，旧程序及源码在仓库外保留。连接器独立构建和打包，SDK 在连接器仓内。删除后重新验证了无 Rust 工具链的 Go 构建、测试和预编译子进程配对。
- 未验收完整 D/F/L/A、逐接口权限矩阵、生产 systemd 系统单元、指定版本第三方 CLI 和真实供应商。未访问生产数据或付费上游。实际部署前仍须用旧版排空旧日志，备份数据库和对应日志目录，核对未决操作。新版产生业务写入后，不能直接恢复切换前备份。

### 源码切换后的行为复核

首次切换的 Go 版漏掉了部分旧版行为。修复在开发工作树验证，未更新运行实例。

- 同一能力的两个等权上游模型连续选路 20 次，修复前为 20:0，修复后为 10:10。另测半开独占、亲和失效、WS 续接与冷却期间的错误记录。
- 隔离双库中，旧版和新版的 Codex 模型列表在 8 组成功响应中正文和 ETag 逐字节相同。SQLite 对照另核对认证挑战、条件请求、模型与图片错误参数、gzip 和拒绝日志。
- 模拟上游与真实连接器验证了管理员原始诊断读取和计费。日志与结算继续共用数据库池，重放按实际新增行计数。SQLite 恢复校验另测正确和错误 UUID。

这些结果只覆盖上述用例，不代替真实 CLI、供应商和长时间负载验证。

## 1. 迁移前的两仓现状

路径默认相对 `ai_gateway`，`C/` 表示 `../ai-gateway-connectors/`。行数按 `.rs` 物理行统计，含内联测试、空行和注释。`src` 156 文件 90,955 行，`crates/connector-host` 2,533 行，`connector-sdk` 5,417 行，`tests` 55,319 行，`tools/forwarding-perf` 2,948 行。`C/codex` 7 个 Rust 文件 3,912 行。`git ls-files 'web/console/src/*.ts*'` 得到 310 个文件 68,051 行，含生成代码。`docs/openapi/console-v1.yaml` 有 160 个 `operationId`。工作量不能按插件行数或 HTTP 路由数推算。

### 源码证据和去留

| 现有入口 | 实际职责 | 迁移决定 |
|---|---|---|
| `Cargo.toml`、`src/main.rs`、`src/http/`、`src/database.rs` | Hyper/Axum 入口、独立 Console、CLI、依赖装配、关停；默认 PG，SQLite 和内嵌 UI 是 feature | Go 重写，保留启动、管理员初始化/重置、SQLite 备份恢复和版本命令。删除 Rust 构建矩阵 |
| `src/runtime_config/`、`domain/`、`application/control_plane/`、`workers/mod.rs` | 编译配置、控制面写入和重载 | 合并配置校验编译和发布入口，保留版本、预检和失败隔离。领域值放到使用它的包 |
| `src/application/proxy/mod.rs:218-460,563-620`、`request_parsing.rs:101-146`、`src/admission/`、`routing/` | 快照鉴权、按 Key 限速和并发、按模型校验档位、路由、亲和、尝试预算 | Go 重写为一个逻辑请求循环。动态健康、亲和、已结额度及并发计数独立于快照 |
| `src/request_policy.rs`、`transforms/`、`application/request_body.rs:96-156,329-536`、`http/content_coding.rs` | 白名单、规则、JSON 编码、图片分片重建及磁盘回放 | 复用策略数据和 DSL 样例，Go 实现受限解析与回放。Codex 图片目标格式交 Rust |
| `src/application/connector.rs`、`connector/host_boundary.rs`、`proxy/http_attempt.rs`、`src/upstream/mod.rs:334-411,539-555` | Host 校验模型、档位、头和目标；Gateway 的 reqwest 池执行 send，禁重定向和自动重试，指定 rustls、WebPKI、显式代理或直连 | 通用请求用 Go。将 Codex 的客户端构造、代理策略、超时与连接池实现移到 C，不能只搬 `.so` |
| `src/upstream/websocket.rs:68-116,698-732`、`websocket/dialer.rs`、`Cargo.toml` | Gateway 拨号、代理隧道、TLS、限长、池键；上游使用两个固定 SHA 的 OpenAI tungstenite 分支和 permessage-deflate，下游是另一套栈 | Codex 上游整段迁到 C，保留 lock、feature、根证书、SNI、ALPN 和扩展协商。通用 WS 与客户端入口由 Go 实现 |
| `src/application/proxy/websocket.rs:267-369,398-515,1195-1307,1455-1503` | 每个 create 重取快照鉴权；previous 绑定、打断竞态、迟到确认、连接复用 | Go 管客户端与逻辑绑定，Rust 管 Codex 上游物理连接及供应商事件。不得退化成透明隧道 |
| `C/Cargo.toml`、`C/codex/src/{lib,attempt,identity,request_policy,protocol,settings}.rs` | 当前依赖 Gateway git SDK `05d6852…`，非本地 HEAD；协议 4，五种操作，settings、身份、隐私、OAuth、模型、配额计划和解析。无自有 HTTP 客户端 | 保留算法和夹具，改成普通 Rust 函数，移除 SDK 回指、cdylib 导出、命令别名和 plan/parse 往返 |
| `src/application/{oauth,codex}/`、`workers/codex.rs`、`persistence/{codex*,upstream_credentials*}` | Host 管 OAuth 协作、凭证状态、控制面网络调用和持久化 | Rust 负责供应商授权 URL、交换/刷新、模型发现、额度查询/重置的请求、连网及解析；Go 管授权主体、回调关联、准入、调度、落库和审计 |
| `src/application/usage.rs:35-58,129-178`、`crates/connector-sdk/src/observation.rs:32-106`、`connector-host/src/observer.rs` | 每次尝试绑定插件代和 General/Native 观察器，输入 Bytes、WebSocket、Eof，输出事实而非报价 | 保留观测语义，移除 ABI 和跨语言逐块回调。通用观察器在 Go，Codex 所需解析器和测试随 C 迁走 |
| `src/application/proxy/response_stream.rs:450-512,617-641`、`application/response_adapter.rs` | 原始响应先观测，再适配、SSE patch、去归因；另有非透传插件适配器 | 保留现用改写、去归因和受保护字段。确认没有非透传绑定后删通用外部适配器和 C fixture 机制 |
| `src/application/proxy/completion.rs`、`application/billing.rs:58-142`、`request_log_{admission,journal,spool}.rs`、`workers/durable_request_log.rs` | 一次完成、定价、同步准入、恢复和后台推进 | 显式完成函数取代 Drop 兜底为主的控制流。保留独立持久化阶段，无外部队列 |
| `src/persistence/{backend_*,postgres_control_plane/,sqlite/}`、`migrations/` | 双后端、SQL、事务、所有权和数值约束 | 保留历史 SQL 和契约，分别实现两套查询。删枚举逐层转发和 SQLx 类型包装，不强求共享 SQL |
| `src/http/console/`、`application/{auth,diagnostics,system_metrics,model_sync,channel_automation,proxy_test}.rs`、`models_dev/`、`workers/` | 控制面、诊断、统计、同步、探测、自动禁用、排行 | 保留 API 与任务行为，Go 重写；React、测试和生成客户端留在原仓 |

`C/codex/src/attempt.rs:119-143` 明确所有操作是 passthrough。Responses HTTP/WS 选 `codex.responses/v1`，独立搜索和两种图片选 General **OpenAiResponses**，不是按图片接口名猜测。`C/codex/src/observation.rs:10-80` 扩展文本增量、投影键、metadata/rate_limits、interrupted 及特定无状态码错误。新进程内继续按此选择，不让 Go 再写一遍 Codex 分类器。

### 数据流

```text
现在
客户端 → Rust Gateway 鉴权/过滤/选路/预占 → Host ⇄ Rust .so 请求计划
       → Gateway 校验并拨号/TLS → 供应商
客户端 ← Gateway 展示规则 ← 解码原流 → SDK 或 .so observer → 完成器
                                                ↓
                           slot/spool → ingest → facts → 结算
                                                   ↘ 日志投影

目标
客户端 → Go 鉴权/过滤/选路/预占 → 通用 Go 池 ⇄ 通用上游
                             ↘ UDS ⇄ Rust 请求适配/认证/池/TLS ⇄ Codex
通用 Go 观察器 ────────────────┐                ↓ 原流观测
                              ├→ Go 接收事实和数据 → 展示规则 → 客户端
Rust 观察器 → 有序帧 ──────────┘           ↓ 一次完成
                     Go slot/spool → ingest → facts + pending → receipt/余额/额度
                                                ↘ request_logs 和统计
Console ⇄ Go 控制面 ⇄ DB → 校验编译 → 原子快照；Go 任务 ⇄ 同一 Rust 进程
```

## 2. 成本基线与隔离试验

本机 Linux amd64，8 个逻辑 CPU，约 7.7 GiB RAM，起始一分钟负载 0.38。Cargo 1.97.1，Go 1.27.3。私有目录 `~/.local/state/agents/tmp/gw-plan.N2QYmely` 留作复核，不纳入仓库。`git archive HEAD` 分别解包，独立 target，Cargo `--offline --locked` 使用已有依赖源。统计 `du -sm`，单位 MiB，二进制用文件长度。各冷构建一次，有并行编译竞争，耗时是样本，不是稳定加速比。未清理既有缓存。

| 动作 | 实测墙钟 | 磁盘及说明 |
|---|---:|---|
| `cargo build -p ai-gateway` 空 target，默认 PG | 78.34 s | 3,135，内含 incremental 920，debug 可执行约 366 |
| 仅在副本 `src/main.rs` 追加未使用常量再 build | 2.37 s | 3,169，incremental 954。只代表最小重链，非修改核心库 |
| 首次 `cargo test -p ai-gateway --lib` | 57.00 s | 4,743，incremental 1,515。缺测试插件，373 过、14 失败，不作为绿灯 |
| 指定现有 `AI_GATEWAY_TEST_CODEX_PLUGIN` 热跑五次 | 中位 2.757 s，2.725 至 3.175 s | 每次 387 过。仅 lib，不含双库集成、准备夹具和 Console |
| 空 release 目录，`cargo build --release -p ai-gateway --features embedded-console-ui` | 119.57 s | release 1,049，文件 43,096,944 B。复制本机现成 dist，未测 pnpm，未含 SQLite、镜像或压缩包 |
| 当前 C 独立 `cargo build --release -j2` | 25.29 s | target 127，`.so` 1,932,048 B |
| Go 原型空 GOCACHE/GOMODCACHE，`CGO_ENABLED=0 go build` | 18.37 s | build 208，module 546，文件 22,567,605 B。模块从本机下载缓存复制，不含公网时间 |
| Go 常量改动、首次/再次 `go test -count=1 .` | 0.64 / 3.94 / 0.34 s | build 218，module 546。测试只验证 SQLite Ping，不能和 387 例比 |
| C 副本加入 Tokio、reqwest、两套锁定 WS fork，release -j2 | 65.54 s | target 311，含旧库和新进程，进程 5,128,688 B；再编译独立 WS 试验后共 348 |

**磁盘判断。** 原型引入 pgx/v5 5.9.2、modernc SQLite 1.44.3、coder/websocket 1.8.14、klauspost/compress 1.18.2、shopspring/decimal 1.4.0。仅导入或少量调用，链接器会裁剪；未含业务、UI、完整 TLS/观察器调用及测试矩阵。module 中 SQLite 源约 241，libc 95，下载缓存 108，不能忽略。日常预编译连接器场景约 `218+546+22+5=791 MiB`。本机同时编两仓约 `218+546+22+348=1134 MiB`，另计 Rust 源缓存。两者均为原型盘点，不是成品预测。

`measure.py` 按 `cargo tree` 本平台匹配 registry 解包目录和 `.crate` 的分配块，Gateway 约 199、旧 C 31、带网络 C 93 MiB，集合重叠，不含索引、git 库、工具链。原本全机 Cargo registry 1.2 GiB、git 240 MiB，跨项目共享。调查开始时两仓原 target 分别约 1.6 GiB、2.2 GiB，含历史 profile/打包目录，不可当作必需成本。`scripts/prepare-connector-tests.sh` 还会关掉 debug 信息和 incremental，不能拿其产物冒充默认构建。原型表明**分开构建值得做**，没有证明完整 Go 的测试时间、吞吐或发行体积胜出。不要把 debug、release、二进制硬链接、缓存和运行时 spool 重复相加。

### 本地边界试验

`probe/main.go` 用 httptest 生成 `data: a` 流，Rust `side/codex/src/main.rs` 用同一个 reqwest Client 请求回环端口。Go 通过 UDS 发送模式和端口，读回长度前缀帧或 HTTP/1.1 chunked 响应。后者只测响应编码，不是完整代理。两种模式各五次，逐字节校验每次 1,179,648 B，零错。首块后 mock 刻意暂停 40 ms。

| 观测 | 长度前缀 | HTTP chunked |
|---|---:|---:|
| 首块中位及范围，ms | 0.283，0.233 至 0.661 | 0.808，0.583 至 1.055 |
| 总时中位及范围，ms | 43.43，43.31 至 43.97 | 45.91，45.15 至 50.87 |
| 另一次慢读，暂停 200 ms 时 mock 写完的块数，共 8192 | 653 | 514 |
| 关闭 UDS 到 mock 结束，一次，ms | 0.545 | 0.416 |

两组各自五次远端源端口未变。新建本地 socket 不要求新建上游连接。慢读时写入远未完成，说明存在反压，但内核和 HTTP 缓冲仍可积压数 MiB，不能推导内存上限。关闭分别触发 broken pipe 和 cancel。没有交错运行，编译负载、人工等待和逐字节校验影响结果，**不据此判定谁更快**。选帧的理由是需要在终态数据之前交付计量事实，且 WS 要双向控制。

`probe/ws/main.go` 和 `side/codex/src/bin/ws.rs` 通过一次 WS upgrade 顺序回显 `create1 → interrupt1 → create2`，走 Go → UDS → Rust fork → Go mock。只证明同连接消息边界，不证明并发打断、TLS、deflate 或跨下游续接。试验只在回环明文运行，未调用供应商。临时程序未实现生产边界校验，不可安装。复跑时复制到新私有目录，先启动 Rust 程序再从同一工作目录运行 Go，避免遗留 socket 同名。

另一个试验用 modernc 1.44.3 注册 deterministic 标量函数并从 CHECK 调用。`trusted_schema=ON` 通过，`OFF` 报 `unsafe use of ag_test()`。当前 Rust 用 `INNOCUOUS` 和 `DIRECTONLY` 明确区分函数，不能假设 Go 驱动的 deterministic 等价。此结果只针对该 API，不代表现库已设置 OFF 或所有版本都不支持。P1 必须先解决，不以放松安全设置换取通过。

### Rust 真实转发基线

`tools/forwarding-perf` release quick 两轮，使用上表 release Gateway、独立临时 PG 18.4 容器和回环 mock，数据目录在容器 tmpfs，spool 在本机磁盘。首轮启动前另有一次因默认插件目录不存在失败，副本 `wrap` 仅注入空私有插件目录。场景并发 32，预热 2 s、采样 5 s，先直连再代理。报告 `reports/20261218T034414Z-e2d70eb8` 和 `reports/20261218T034609Z-43ae3116`。无真实上游。

| 场景 | 直连 RPS 两轮 | Gateway RPS 两轮 | Gateway p99 ms 两轮 | 持久日志含预热 |
|---|---|---|---|---|
| Chat JSON | 137880 / 133670 | 27.0 / 28.2 | 1234 / 1191 | 213/213、219/219 |
| Responses JSON | 136383 / 135229 | 29.2 / 29.0 | 1206 / 1228 | 224/224、222/222 |
| Chat SSE | 509 / 507 | 28.2 / 28.4 | 1150 / 1150 | 224/224、224/224 |
| Responses SSE | 563 / 561 | 28.2 / 28.2 | 1163 / 1155 | 224/224、224/224 |

两轮均零错误，首轮 SSE TTFT p50 均 590 ms。每 250 ms 采样 Gateway，RSS 最高 34,128 / 34,056 KiB，第一轮结束时 `ps` 生命周期平均约 6.9% 单核。第二轮线程等待采样见 `wch`，有 41 次 `write_all_supers`、26 次 `folio_wait_bit_common`、4 次 `btrfs_sync_log`，大量 futex 也含空闲线程。`src/request_log_spool.rs:185-270` 在同一个 writer 锁内预占、同步、退休，约 28 RPS × 1.13 s 与 32 在途吻合。优先分解锁等待和文件同步；现有采样不能证明各自占比。日志齐全也不能证明结算齐全。这里没有测 Codex 或完整 Go 转发，不能据此给语言排名。

## 3. 连接器边界决策

先看只有一种插件时的最低要求。池与 Tokio 必须跨请求存活。Go 要在第一次下发请求前确定授权和日志准入，响应中途必须能收到事实。既然插件能看到供应商令牌，进程隔离是故障边界，不是对恶意插件的安全沙箱。

| 候选 | 构建、复制、运行时 | 流、取消、复用和故障 | 单人安装与维护 |
|---|---|---|---|
| `.so` + C ABI/cgo | 预编译库可免本地 Cargo，但 Go 引入 C 构建链、平台 ABI、缓冲区所有权和回调。同步借用可少拷贝，异步常须复制或固定内存 | 要自行做拉取/唤醒、取消、句柄和 Tokio 停机。池可复用，abort/越界会带走 Gateway，运行时有任务时不能安全卸载 | Docker 要匹配动态加载环境；systemd 和本地替换库后重启。没有值得承担该风险的零拷贝证据，未做 cgo 跑分 |
| **常驻子进程 + UDS 帧** | Go 不链接 Rust；一次本地内核往返，原始字节分块，不把流编码为 JSON。Rust 编译缓存只在构建 C 时出现 | 独立运行时和池；每流独立反压，断开即取消，进程死亡仅损失其在途请求和连接 | 一个服务、两个文件。需维护帧解析、超时和子进程回收。升级整对重启 |
| 本地 HTTP 代理，UDS 或 loopback | 同样独立构建和内核复制，现成 HTTP 工具好调试 | HTTP 流易转发，但 trailers 太晚，逐事件事实和 WS 控制还得加封装；裸 CONNECT 不负责供应商语义。池和崩溃隔离相同 | 独立服务多出就绪、版本、认证与部署顺序；若 Go 托管则与上一项只差编码。无额外消费者，不开端口 |
| 每次 exec + stdin/stdout | 无 cgo，协议短，仍有管道复制 | 冷启动、无跨请求 TLS 池和 WS 续接；改成长驻共用一对管道又要多路复用、流控和取消 | 包装容易，运行代价不符合需求。纯 Go 直连也不能保留 Codex Rust TLS |

### 最小协议，首版不做 RPC 框架

- Go 从固定只读路径校验属主、模式、摘要，直接 exec，不经 shell。独占 0700 运行目录，socket 0600，验证对端 UID 和进程身份，避免复用旧 socket。启动握手核对协议号、构建摘要、代号、操作、settings schema 和限额。禁用 Codex 时不要求文件。启用却不匹配时拒绝该配置，禁止回退通用直连。
- 每条连接有明确角色。控制调用一次一连接。HTTP 一尝试一连接。WS 一下游会话一连接，按 create 独立授权和编号，不把物理上游寿命绑定到 UDS。帧用网络序 `u32 长度 + u8 类型 + payload`。元数据 JSON，二进制 body/data 直接分片。初值控制帧 256 KiB、数据块 64 KiB，消息总限沿用配置，超长消息拆块带结束标记。长度先检查再分配。重复、乱序、截断、未知类型和非法枚举拒绝，不能静默成功。
- `Begin` 带 request UUID、attempt、操作、配置代、允许目标与代理策略、模型和档位、受限头、凭证版本和本次必要秘密、超时预算。`Body* → EndBody`。Rust 按已过滤输入执行适配，发送前校验最终模型、档位不变，禁复活字段、越权目标、重定向、头注入和泄漏认证。Go 不交 DB URL、客户端 Key、签名密钥或整个配置。Rust 不接收任意路径。图片按受检 part 元数据和字节发送，Rust 单独完成供应商编码。
- 返回 `Head → (Observation | Data)* → End` 或分阶段 `Error`。原始重复头保序，解码后移除失效长度和编码。观察器在展示改写前读原流，事实绑定尝试号和对应数据序号。含终态的事件先给事实再给数据，必要时合为一条逻辑消息。EOF 必须 finalize，成功流缺必需终态按现有 body error。JSON 可以边过边观察；只有当前要求改写的有限 JSON 才允许整包。Go 校验计数、错误长度、互斥终态和 WS 标识，保留 model、tier、clamped、invalid、oversized、missing、文本和诊断开关。禁止把诊断原文当账本。
- Go 单一完成器裁决。收到完整有效终态并通过必要改写后按该结果完成一次，后续断线不覆盖。未收到终态的正常客户端取消按取消；Rust 崩溃、IPC 中断与客户端取消分开记录。发送结果不明且可能已执行时不重试，保留证据待核对，不伪造成功、用量或扣费。把这种新增故障单列，不能把所有 EOF 当免费取消。头前可回 502/503，已提交则结束流或关闭 WS，不拼第二份响应。
- Go 写慢就停止读 Data，Rust 停读上游。每方向单写者、有限缓冲、独立读取取消，禁止无界 channel。上下文取消关闭 socket，Rust select 监听断开并释放请求。上传未完时也并行处理早拒绝。区分连接、握手/首头、流空闲、下游写阻塞和总排空预算，禁止全流固定短超时。超时连接不可池化。任务退出后回收文件、计数和 goroutine。
- `Create / Interrupt / Event / Release` 属于 WS。Go 每次 create 重取快照并鉴权，校验 `previous_response_id` 所属 Key、客户端身份、渠道和模型。Rust 返回不透明租约，持有独占连接和响应 ID 索引；Go 保存绑定到租约和代号的路由索引。续接可跨下游，双方校验且原子取走，缺失或失效报 `previous_response_not_found`，不换线。池键还含凭证修订、网络/头指纹、目标、限长。正常结束才可归池。Rust 判别 created、metadata、匹配打断、完成先到、迟到 ACK 和重复 ID；Go 执行协议中立的转发、关闭和完成指令。区分释放空闲租约与强制取消。代切换、崩溃和撤权使绑定失效。
- Rust 控制命令为 settings 描述/验证、授权准备/交换、刷新、模型、额度、重置。Go 校验回调 state、时效、一次性、操作者和权限；同凭证串行刷新，按修订号 CAS 落库，保留安装 ID、身份、窗口和冷却。刷新/重置回包丢失先核对，禁止自动重复。网络失败仅返回清洗后的分类。Go 负责调度、禁用/draining、审计和持久化。
- 一个子进程一个 Tokio runtime。Go 回收退出状态，退避限次重启，崩溃期间通用路由仍可用。配置热更先验证新代，按请求携带不可变配置或已验证代号，旧代排空后释放。**二进制不热插拔**。Docker 单容器复制固定版本对，用非 root、只读程序和独立运行目录；systemd 单 unit、RuntimeDirectory、进程组回收，Go 先停接入再排空并等待子进程，超时终止。子进程环境白名单、关闭多余 FD、禁 core，限制日志和文件访问。相同 UID 不提供强隔离，若需隔离 DB 文件，应分 UID 和目录权限，不声称 UDS 已实现。

## 4. Go 实现边界

```text
ai_gateway/
  go.mod  go.sum  Makefile
  cmd/gateway/                 入口、CLI、信号、依赖装配
  internal/
    config/                    TOML、编译、快照发布
    auth/                      Key、Console 身份与权限
    relay/                     HTTP、SSE、WS、请求体、一次完成
    routing/                   限额、路由、重试、健康和绑定
    policy/                    白名单、映射、规则 DSL、展示改写
    upstream/                  通用传输池和通用观察器
    connector/                 进程、帧、能力和租约，含测试替身
    billing/                   规范用量、价格快照、精确金额
    journal/                   准入、持久化、重放、检查点
    store/                     pg/、sqlite/ 和共享行值
    console/                   API、静态资源入口
    jobs/                      任务、探测、同步、聚合与诊断
  migrations/  web/console/  docs/openapi/  e2e/  testdata/
ai-gateway-connectors/
  Cargo.toml  Cargo.lock  codex/src/
    main.rs  ipc.rs  transport/  observation.rs  protocol.rs  ...
  fixtures/                    与 Gateway 同一组版本化协议向量
```

只建一个 Go module。构造函数直接接收具体依赖，在调用方按需要定义小接口，例如 `RoundTrip`、`AppendTerminal`，不复制一整套仓储层。包间共享只读值，不将 `context.Context` 塞入配置。核心数据是 `Snapshot`、`Request`、`Attempt`、`Observation`、`Terminal`。一次逻辑请求拥有 UUID、价格输入、日志预占、回放源与完成权。重试替换 Attempt 和观察器，不重置 UUID，不跨尝试合并用量。Go 错误显式返回，`defer` 只兜底回收和未完成路径。

### 技术选择及约束

- `net/http`、`ServeMux`、`context`、`slog`、`sync/atomic`、`go:embed`。公共与 Console listener 分开；保留 HTTP/1.1、HTTP/2 及现用明文协商行为，分别测首次和复用连接。流式 `ResponseController.Flush`，不套全响应缓冲或压缩中间件。`Shutdown` 之外单独跟踪已升级 WS。前端独立 pnpm 构建后由 `web/console` 下的 Go 文件嵌入 `dist`，开发默认不依赖 dist。SPA fallback 不吞 API 404。
- 通用上游复用 `http.Transport`，显式设置代理、根证书、连接/空闲上限和头超时。禁隐式环境代理、重定向、非预期自动解压。审计 Go 对可重放请求的自动重试，不透传能改变重试判定的内部头；故障测试以 mock 实收次数为准。单次超时不关闭共享池。HTTP 状态、连接失败、首头超时分别判定，只有操作、尝试、亲和策略和剩余预算均允许才切换。已向客户端提交或 WS 已绑定不盲重放。
- WS 首选 `coder/websocket`，用真实压缩协商、消息限长和 close code 测兼容性。`mime/multipart`、`klauspost/compress/zstd`、标准 gzip/zlib，按现有上游 content coding 补 Brotli。分别限制压缩前后、字段、parts、图片与总量。JSON 需要改写时有界读取，数值 `UseNumber`，重复键、大小写和无效 UTF-8 按旧版差分。图片编辑保留拒绝不支持编码的行为，超过阈值进私有临时文件，按偏移重放，保留引号 boundary、顺序和文件字节，重建时移除失效头。关闭、取消、启动清扫和磁盘满都测试。SSE 只保留有上限的行、事件和观测状态，直通时不等完整事件才转发普通字节。
- `pgx/v5` 用参数 SQL、事务和 CopyFrom；SQLite 先验证纯 Go 驱动。金额选标准 `math/big` 整数系数和显式十进制 scale，除法按余数做半偶舍入。原型导入 decimal 只计依赖成本，不采用默认除法精度。`x/crypto/argon2` 验证既有 PHC 参数，Ed25519 配合成熟 JWT 库锁定 EdDSA、kid、issuer、audience、有效期和会话撤销。TOML 解析拒绝未知安全字段。依赖版本实施时锁定和扫描，试验版本不是升级指令。
- 参考资料，按本机试验日期 2026-12-18 核对：[Go Transport 重试与复用](https://pkg.go.dev/net/http#Transport)、[cgo 指针规则](https://pkg.go.dev/cmd/cgo#hdr-Passing_pointers)、[WS 接口与压缩](https://github.com/coder/websocket)、[SQLite 函数安全](https://www.sqlite.org/appfunc.html)、[modernc 注册接口](https://pkg.go.dev/modernc.org/sqlite)。以锁定版本实际测试为准。

### 必须保持的请求顺序

1. 限制请求头、认证和权限。Key 的已结用量取当前记录与快照较大值，达到额度拒绝，再做 RPM 和并发。`src/admission/mod.rs:92-169` 是**软额度**，并发在途可越过限额，不改为预扣或把余额默认为硬门槛。
2. 解码和应用 body allowlist 后解析模型与操作。非空 body 档位优先，null 才回退 `openai-service-tier`，空白或非字符串不合法。按获准模型的 `service_tiers` 校验含默认档，必须早于日志元数据和价格计算。模型映射、渠道改写不能改变已授权语义，响应观察到的档位和模型只作对应事实，不回写报价。
3. 选路、亲和、限流和重试沿用候选排除、健康信号及凭证可用性。正式客户端请求在准备/派发前完成日志预占。WS 每个 create 含 warmup 都单独执行。路由前拒绝、定时探测沿用各自日志路径。通用请求完全绕过 Rust。
4. 数据与展示分开。响应观测覆盖拆块 JSON、SSE 多行/CRLF/尾帧、WS 消息和 EOF，规范化 input、cached、cache-write、output、reasoning。保留 clamp、异常诊断与成功缺用量告警的搜索例外。禁把同一 reasoning 另加一次。观测器故障与上游失败分开，不能自动估算或信任展示改写后的 usage。
5. 快照通过单写者从一致 DB 视图编译，含插件配置代、索引和只读策略。控制面写入按版本校验，在提交前预编译，成功提交后 `atomic.Pointer` 发布，禁止旧 poll 覆盖新版本。编译失败保留旧版并报警；提交后发布前崩溃从 DB 重建。map/slice 深拷贝，不让 worker 原地改。已有请求持旧版，新 create 用新版。撤权、禁用和失效租约另校验，不等池超时。

## 5. 财务、日志与数据迁移

### 不合并的提交边界

1. `src/request_log_admission.rs:145-220` 与 `src/request_log_spool.rs:185-270` 要求先同步 intent 和真实预分配的最大 1 MiB terminal slot，不能用稀疏 truncate 顶替。容量、剩余空间、独占锁、权限、文件系统能力校验失败则拒绝派发。终态写带版本、长度、UUID、CRC 的 slot 并同步，追加 spool 同步后才退休 intent/slot，目录也同步。唤醒信号可合并，事件不能只放内存。未准入记录保留现有 group-sync 风险和关停刷新。
2. 启动扫描并校验。完整 slot 用原 UUID 重放，未完成 intent、撕裂和冲突隔离报警 `request_log_reconciliation_required`，不得把未知执行结果虚构成取消。仅安全尾部按已有恢复规则处理。写失败锁住新准入，已准入仍尝试保存各自 slot。DB ingest 提交后才移 checkpoint，磁盘满不删未提交数据。可在等价性证明后试按批共享同步，任何请求不得先于自己的持久化屏障派发。
3. `src/persistence/metering.rs:133-172` 以请求 UUID 写不可变 `request_metering_facts`，同 ID 同内容重放无副作用，内容冲突隔离。只有新 `priced`、`zero_by_policy` 事实生成 `request_settlement_pending`，不得复活已结项。`request_logs` 只是投影，投影滞后、失败和保留期删除不能改变金额。分别推进 metered、projected、ack 和清理条件。
4. `src/application/billing.rs:58-142` 按请求开始时间、输入阶梯、渠道、请求、档位、时间倍率冻结有效单价，半偶到 12 位。`max(input-cached,0)×输入价 + cached×缓存价 + cache_write×写价 + output×输出价` 求和后除价格单位，半偶到 8 位。速率 4 位。复刻旧版中间精度与溢出拒绝，极值差分不一致即停。`src/domain/request_log.rs:158-176` 的 failed、cancelled 强制零；成功缺 usage 为未知，不拿零补齐。
5. `src/persistence/postgres_control_plane/request_log.rs:1178-1300` 和 `sqlite/pipeline.rs` 以唯一 `request_settlements.request_id` 抢占，验证 Key 与用户归属，仅新回执在同一事务扣 `users.balance_amount`、加 `api_keys.quota_used_amount`、处理 pending。固定锁序，冲突重读核实。提交后更新准入，崩溃后从 DB 恢复。未知金额禁止进入自动结算，按状态独立对账。

### 双库策略

- **首选原库接管，不跨引擎换库。** 两套 `migrations/0001…0006`、`migrations/sqlite/0001…0006` 保持字节不变。旧版先完成现有迁移。PG 按 `src/persistence/migrations.rs` 锁和 `_sqlx_migrations` 核对版本、成功位和原校验和。SQLite 按 `src/persistence/sqlite/schema.rs` 检查 application ID、identity v2、database UUID、`_gateway_sqlite_migrations` 和 SHA-256。未知、缺口、脏记录拒绝接管。新库安装用冻结 SQL 和验证过的历史清单，后续只加 Go 管理的增量，失败事务回滚。禁止自动重建现库。
- PG 保留 NUMERIC 和时区；SQLite `decimal.rs` 的金额 `(24,8)`、单价 `(24,12)`、速率 `(14,4)` 用规范 TEXT，禁止 REAL、普通 SUM 和字典序比较。对齐 UUID、UTC 微秒、空值、数组、JSON、排序、聚合、分页游标和软删除。单机独占、单写事务、只读池，逐连接验证 WAL、FULL、FK、递归触发器、busy_timeout 和 query_only 等设置。备份含 spool 与身份，不能只复制运行中的主文件。
- 最大风险在 `sqlite/functions.rs` 的 15 个 `ag_*` 函数和事务时钟。P1 先以原 schema 验证支持安全 flags、连接局部时钟和备份的驱动。若纯 Go 注册接口做不到，优先在 SQLite 专用构建用受限原生 SQLite 绑定实现同一组函数，接受 C 编译器但绝不引入 Rust；默认 PG 保持纯 Go。若必须所有发行包禁 cgo，改用经验证的纯 Go 驱动或另审一次性 schema 重建，不能绕开校验。不要长期维护两个 SQLite 驱动。

### 切换手册，P8 在副本演练，P9 才执行

1. 建清单。版本、配置、证书/密钥引用、插件 settings 和选择、数据库身份、spool 路径、余额和额度、事实与回执、未结和未知项、OAuth 修订与安装 ID。按主键排序生成受保护的规范摘要，敏感列用一次性密钥 HMAC，禁止导出明文到报告。先验证备份能在隔离位置恢复。
2. 停接入、管理写和会修改凭证的任务，排空 HTTP、WS、刷新和写入器。保持旧 worker 处理完可推进项，检查 admissions、spool checkpoint、ingest、投影、pending、异常和未结清单。`request_log_journal.rs` 读 v10/v11。旧格式只由旧版排空，存在未解释差额、未知 intent 或不可解码记录就停下，保留证据并修复，不开空目录跳过。合法未知金额作为原事实保留。
3. 停旧进程并确认无写者。备份 PG 一致快照和角色权限或用旧 SQLite backup/restore，另封存同一停机点的 spool、配置、密钥材料和旧二进制对。加密、限权、校验哈希。先在副本做恢复、迁移、重启和二次执行。PG 与 SQLite 分别演练，生产只动实际使用的引擎。
4. 首版保留 TOML 键、独立 listener 和 secret file。离线转换 `[plugins].directory` 为受信程序路径、摘要与启用状态，迁入已激活 settings、schema/revision，保留旧记录供审计，不加载 `.so`。未识别的启用项、目标 scope 不符或缺密钥则中止。先只读检查，再独占迁移，生成新 spool 代并绑定 DB 身份，禁止新旧写者共用。
5. 比对每表主键集合、行数、摘要、每用户余额、每 Key 已用额度、按币种/状态/日的精确金额和用量、receipt 与 pending 互斥、孤儿 FK、凭证可解读性和权限。验证 `response_model`、档位及历史审计。禁止从现存日志反推余额，余额另有管理调整。禁外呼条件下在副本用合成凭证测刷新、登录、CLI、Console、计费和重启。正式库先只读自检，审核后才打开写入、任务和流量。
6. **回退分界为第一次新写或外部副作用。** 之前可停 Go 恢复整套停机快照与旧程序。之后先冻结新流量，保全新库、日志和凭证，优先前修。仅在旧程序能读取当前库、Go 队列已排空且差额和令牌轮换已核实时才原库退程序。否则在副本逐 UUID 迁回新增事实、回执、余额变更、控制面写和最新凭证并对账，不能直接恢复旧备份或重放供应商请求。做不到无损就保持停机。

## 6. API、测试与验收门槛

### 控制面与安全

以 `docs/openapi/console-v1.yaml` 按 operationId 建清单，逐项记录权限、请求/响应、错误码、分页、null、省略、金额字符串、时间和副作用。保留 API Key 与 Console 两套授权。验证管理员、普通用户、组和渠道范围、系统 Key、软删除、真实 actor 审计、登录限速、邀请、密码重置、refresh 轮换和重放撤销。`src/application/auth.rs:319,856,906,1126-1146` 是令牌核对点。复用签名密钥、token 哈希和会话版本，若无法兼容，明确审核一次强制重新登录，不改密码和 API Key。

`migrations/0001_baseline.sql:286,931` 含可恢复的 Key 和上游 secret，不能当作全是散列。数据库、备份、诊断和运行目录按秘密保护。日志只记允许字段，禁记 bearer、cookie、OAuth code、代理密码、IPC 原帧和图片。保留诊断显式开启、容量和过期清理；用诱饵秘密扫描所有错误和导出。Go 不保证字符串可安全擦除，缩小秘密生命周期，不把全量快照写入 panic 或指标。

只调整旧插件包上传、发现、激活和回滚入口。建议改为只读进程状态、版本和设置编辑，安装由本地文件部署完成，禁止 Console 任意执行文件。仍保留高危更改二次认证、权限、审计和配置回滚。先改 OpenAPI，再生成 TS，复用页面和交互测试，Select 字段仍在 `defaultValues` 初始化。同步更新 `C/AGENTS.md` 的传输归属、两仓部署文档和验证脚本。

### 测试资产

| 类别 | 处理方式 |
|---|---|
| `web/console`、`e2e/browser*.mjs`、`e2e/test_protocols.py`、`e2e/test_usage_normalization.py`、`mock/` | 复用前端单测、浏览器断言和协议向量。检查 `e2e/run.py` 的二进制、CLI、DB、目录假设，改为可指定外部二进制，不默认调用 cargo |
| `tests/{proxy_integration,streaming_integration,websocket_integration,service_tier_and_codex_models,passive_health_integration}.rs` | 提取请求、字节流、预期错误、尝试次数和落库结果，变成黑盒向量。Rust 内存 Router、mock 类型不能直接在 Go 运行 |
| `tests/{host_oauth_integration,codex_capability_integration,unified_credentials,control_plane_integration,console_spec_integration,diagnostics_integration,topology_integration}.rs` | 对照原权限、刷新竞态、密钥生命周期、配置冲突、API 及诊断场景。迁移输入和预期，不照搬私有结构 |
| `tests/contracts/`、`sqlite_cli.rs`、`sqlite_foundation.rs`、`e2e/{sqlite_recovery.py,faults.py,spool-fault.c}` | 两库共用业务契约，覆盖回放、并发、故障和恢复。Go 直接 syscall 可能绕过 C 拦截，须用可注入文件操作和真实子进程 kill 双重验证，证明故障点命中 |
| `crates/connector-sdk/src/{observation,usage,sse,websocket}.rs`、`C/fixtures/`、`C/codex/src/` | Rust 迁走实际使用的观察器和测试；Go 复用规范输出向量。用新的协议畸形帧、降级和进程退出测试替换旧 `.so` 加载、模拟 adapter 和 SDK 指针测试 |
| `tools/forwarding-perf` | 先复用已编译对照工具和报告格式；将回环 mock、种数、采样、日志/事实/回执核对改为独立 Go 工具，最后删 Rust 工具。禁止真实付费 smoke |

### 建议验收阈值，待审核，不是本轮已达指标

- **D 磁盘与编译。** 同机从空私有缓存分别记录依赖下载/解包、编译缓存、测试、Debug、Release、峰值临时空间、发行文件和镜像层。默认 PG 与双库、带 UI 与不带 UI 分开对比；旧版也加一组关闭 debuginfo/incremental 的对照。执行 20 次交替改 handler/公共类型并测试。日常 Go 加预编译 C 的总开发占用目标不超过同功能 Rust 默认值 50%，双仓开发不超过 70%。热改构建中位目标低于旧版，等价测试耗时不增超过 10%。禁止通过删测试、删缓存或关闭耐久性达标。另列全新机器工具链、race、跨平台及 C debug 成本。
- **F 转发。** 同机同盘、相同 fsync、数据库、代理、压缩、池和超时。Rust/Go 交错各至少五轮，保留直连对照，报告中位和范围。并发 1/32/128，覆盖 JSON、短/长 SSE、WS、zstd、multipart 和慢读；额外做 30 分钟稳定性。成功吞吐低于旧版 90%、p99 或 TTFT 高于旧版 110% 且绝对增加超过 2 ms 则不放行。波动覆盖差距就延长重测。记录 CPU、RSS、分配/GC、FD、连接命中、spool 锁等待和 sync 分位，Codex 算两个进程总量。无故障场景错误、重复发送、缺失终态均为零。10 倍流长度固定并发时稳态内存不随总字节线性增长；取消后 2 s 内释放活动租约，FD 和任务回到池预算。
- **L 数据与可靠性。** 注入磁盘满、短写、sync 错误、损坏帧、断库、锁冲突、连接器死亡、刷新中断、取消及每个提交前后 kill。每点至少 10 次重启。已确认终态 100% 可查或可从持久记录恢复，未确定项 100% 有证据，无重复扣费、金额误差、跨用户泄漏。日志不可用时 mock 实收为零。恢复后积压收敛，双库最终值逐字段相等。不可把报警未核销算成功。
- **A 契约。** 每条保留操作至少一个成功和一个越权/异常向量。批准的差异单列，其余零差异。固定本地 TLS mock 比对 ClientHello 去随机后的套件和扩展顺序、ALPN、SNI、证书拒绝、HTTP 版本/头、代理和 WS deflate。用旧 Gateway 与新 C 同输入比对，不能用 TLS 库同名代替证据。Go `go test ./...`、`go vet ./...`、独立 `go test -race ./...`、帧/解析 fuzz、双库集成、前端门禁、C 独立检查均通过。race 可单设 C 工具环境，不要求 Rust。

## 7. 实施清单

按一个大 PR 组织改动，不按阶段拆 PR。两个仓库均使用 `feat/go-gateway`。编号只表示实施步骤和验收条件。每项均须留原版同场景基线、候选结果、失败记录和回退演练。未打勾表示原计划的整组条件未全部验证；本地源码切换范围见上方记录。P0 至 P7 允许迁移分支功能未齐，旧生产程序和数据库不动。星号表示改变交互、协议或部署，合入前请所有者审核。

### P0 固定对照，起点

- [ ] 从两仓上述 SHA 建 `testdata/`、`e2e/` 和独立驱动，冻结 CLI、OpenAPI、配置、观测流、数据库与 TLS 向量，保存旧版可执行对。不保存真实秘密。
- [ ] 单测校验向量可解析；实跑旧版两个存储和本地 Codex mock，确认失败向量真的会失败；采集 D/F/L/A 基线和 release profile。缺场景先补，驱动有误即撤回对应结果。

### P1 双库接管与数值，依赖 P0

- [x] `go.mod`、`internal/store/`、`billing/`、`migrations/`。先做 SQLite 连接函数、事务时钟、备份和 flags 决策，再实现双库接管和金额向量，不改历史 SQL。
- [ ] 单测中点、溢出、缓存、零和未知；实跑旧库副本打开、写入、备份恢复、错误身份拒绝。L 零差异，批量查询/写入 p95 不超过原版 110%，记录 D。失败留原库，撤回驱动选择。

### P2 通用请求路径，依赖 P0

- [x] `internal/{relay,policy,routing,upstream}`。先在测试入口完成通用 HTTP/SSE/WS、改写、池、回放和观察，不开放生产监听。
- [ ] 单测拆帧、档位顺序、候选耗尽和重试；实跑慢流、重定向、半断、跨 Key 续接、图片磁盘回放。按 A、F 对比同等传输路径，不能拿无日志试验当端到端成绩。失败保留原入口。

### P3* Rust 传输与 IPC，依赖 P0

- [ ] `C/codex/src/`、`C/Cargo.*`、`C/fixtures/`、`internal/connector/`。从原 Gateway 提取网络栈和所需观察逻辑，核对 Cargo feature 并集与许可证，去掉 git SDK 依赖。独立构建签验二进制和协议向量。
- [ ] 双端单测和 fuzz 帧；实跑真实 Rust 进程、回环 TLS、代理认证、WS 压缩、打断乱序、慢读、断进程和重启。A 必过，F 单列本地段和整段，D 记录冷/热 target。失败固定旧配对，不加双协议协商。

### P4 身份、配置与进程入口，依赖 P0

- [x] `cmd/gateway/`、`internal/{config,auth}`、`config.example.toml`。以固定数据源验证启动、CLI、权限、原子快照与排空，DB 接线在 P6/P7。
- [ ] 单测 PHC、JWT、session 轮换与并发发布；实跑错误配置回退、密钥撤销后 WS 下一次 create 被拒。A 全过，百次重载后没有代泄漏，发布 p95 不超过旧版 110%。失败保留上一有效代。

### P5 日志到结算，依赖 P1、P2

- [x] `internal/{journal,store,billing,relay,jobs}`。实现预占、完成、重放、ingest、计量、结算、投影与准入反馈，逐段提交并跑故障测试。
- [ ] 单测 CRC、幂等和冲突；实跑 kill、DB 断连、磁盘满后恢复，同一 UUID 重放十次仅一个回执。L 和 F 全路径必过，单列 sync 及积压清空时间。失败封存 spool，不丢弃失败记录。

### P6* Codex 全链路，依赖 P3、P4、P5

- [x] `internal/{connector,relay,routing,auth,oauth,quota,store}` 与 C 配对。接入 OAuth、刷新、配额、模型、图片、搜索、Responses 和 WS 续接。Go 不含 Codex 事件名分类表。
- [ ] 单测租约争用、刷新 CAS 和事实绑定；实跑同一连接多轮、迟到 ACK、跨客户端误用、代切换、真实子进程死亡。A/F/L 同时满足，检查 mock 调用次数。失败禁用候选，不明发送不重投。

### P7* Console、任务与打包，依赖 P1、P3、P4、P5

- [x] `internal/{console,probe,quota,rankings}`、`docs/openapi/`、`web/console/`、`deploy/`、Dockerfile、Compose 和 Makefile。按认证、用户与 Key、上游与路由、模型与价格、日志统计、系统与插件逐组打勾。接入诊断、探测、排行、同步、重载和优雅关闭。
- [ ] 单测权限矩阵与任务互斥；浏览器实测登录、保存规则、查询账单和插件设置。`make verify-console`、A 通过，列表和聚合 p95 不超过旧版 110%。无 Rust 环境完成打包。失败撤回该组契约和生成物。

### P8* 全量演练，依赖 P6、P7

- [ ] 在 `e2e/`、`scripts/`、`deploy/` 固化第 5 节手册。使用隔离副本和模拟秘密，分别从空库、旧 PG 和旧 SQLite 起步，演练正常及写入后中止。无授权不读取实际库。
- [ ] 跑全部单测、静态检查、双仓配对与 D/F/L/A。实际启动 Docker 和 systemd 隔离实例，断子进程后通用流量继续，停止后无孤儿。恢复演练或任一门槛不满足，退回对应阶段，禁止切换。

### P9* 停机接管并删除旧实现，依赖 P8 和单独授权

- [ ] 按手册冻结、备份、对账、接管。先确认新写边界再开流，核对首批请求、结算与恢复。按第 5 节区分写前和写后回退。旧程序只留离线恢复包。
- [x] 删除 Gateway `src/` Rust 实现、`crates/connector-*`、Rust perf 源、Cargo 文件、Rust CI、旧插件安装器和过期 fixture。保留新工具、历史 SQL、真实行为向量和必要许可，不删除运行数据或用户缓存。C 删除旧 ABI 和过期 SDK 说明。
- [ ] 从无 Cargo、rustc、旧 target 和本地 C 源码的干净环境跑 Go 构建、单测、Console、预编译 C 联调和 D/F/L/A。检查构建脚本没有隐式 Rust 依赖。恢复包可用、审计差额为零才结束迁移。

## 8. 原计划的维护预期和待审核决定

预期日常维护是一个 Go 服务、一个可选 Rust 可执行文件、一份协议、两套 SQL 和已有 Console。少了动态库 ABI、跨仓 SDK、两套插件版本兼容与 Rust 主工程编译。新增成本集中在 IPC 故障、租约失效、Go GC 和双端观测向量。双库和财务恢复仍是主要维护负担，不能靠换语言消掉。P0 完成后按实际向量覆盖和首批切片耗时估算工期，不按行数承诺日期。

请审核以下默认决定：

1. 接受程序升级停机，移除 Console 原生库在线安装、激活和非 Codex 外部 adapter，保留设置与状态。若实际清单发现其他绑定，暂停删除。
2. 若纯 Go SQLite 无法满足原库安全约束，允许 SQLite 专用构建依赖 C 工具链。默认 PG 和日常核心开发仍不需要 Rust。
3. 接受 D/F/L/A 阈值和首次新写后的前修优先策略。若希望把并发 32 的当前高延迟降到指定绝对目标，应另定 SLO，在不削弱同步确认的前提下优化日志批处理。

审核本计划不等于授权切换、读取生产数据或访问付费上游。
