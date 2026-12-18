# 原生连接器插件

> 状态：当前。

`general` 由网关实现；Codex 由独立的 [ai-gateway-connectors](https://github.com/oai404iao/ai-gateway-connectors) 仓库构建。管理员[安装并启用制品](../user/connector-plugins.md)后，网关可以将渠道绑定到插件。安装、启用、路由和访问授权是不同操作。

## 调用与职责

宿主按 [C ABI 1 和命令协议 4](../../crates/connector-sdk/docs/commands.md) 调用动态库。插件必须为每个操作实现 `attempt.describe/v2`。其中 `protocols` 声明可用传输和[同格式响应适配](connector-response-adapters.md)，只能收窄渠道能力。`observation` 独立选择[响应观测器](usage-normalization.md)。透传响应也要观测。

普通命令同步传递 JSON 元数据和独立的原始 body。宿主复制返回的缓冲区后交给插件释放。原生观测器另用 `ai_gateway_connector_observer_v1` 函数表。宿主为每次上游尝试创建会话，依次传入原始字节或 WebSocket 消息。插件返回借用的事实快照，由宿主在下一次调用前读取。两种接口不能混用释放函数。

宿主执行公共请求策略、选路、鉴权、网络、数据库事务与结算。插件在管理员变换之后构造供应商请求，处理身份、隐私、OAuth、模型和额度等供应商协议。宿主验证插件结果和最终出站请求，再派发网络调用；插件准备失败就结束该尝试。

## 安装与加载

`[plugins].directory` 是进程独占的私有目录。`incoming/` 接收完整 `.tar.gz`（投递方从 `.partial` 原子改名）；`staging/` 暂存上传；`artifacts/<id>/<digest>/` 存储不可变制品和许可证。目录投递与网页上传走同一安装器。重启后中断的安装任务标记为失败，重新安装需再次提交制品。

宿主校验包成员、大小、文件权限、平台和摘要，再从 sealed memfd 加载刚验证的字节。摘要证明内容相同，不证明发布者可信：**原生插件以网关进程权限执行**。停用不会卸载已映射的库；达到进程加载上限需要维护重启。删除制品写入持久墓碑，周期扫描不会把已删制品重新登记。

## 设置、快照与在途请求

`plugin_artifacts` 记录库存，`plugin_states` 选择活动制品，`plugin_settings` 保存插件定义的设置，`plugin_install_jobs` 跟踪任务。管理员变更走 Console 一次性再认证。设置 ETag 绑定设置 revision 与所选摘要；启停使用状态 revision。插件提供设置描述、校验和编译，编译结果作为不可变 `settings` 随非设置命令传入。原生观测器不接收设置文档；需要按设置选择实现时，在描述符中选择对应 `interface`。设置 schema 的显式迁移同样经过校验和编译，失败时保留现有设置。

宿主在控制面事务中编译候选快照，提交后原子发布。不可用插件的渠道不可派发，其他渠道和管理 API 仍可用。新请求使用新代际，在途请求持有原实例；WebSocket 的池键隔离代际，连续请求的 `previous_response_id` 需要命中原连接。OAuth state 同样绑定代际，期间切换插件或设置需要重新开始授权。维护操作仍按后端的锁或耐久 intent 结算，不因插件切换而重放外部请求。

## 验收边界

在 Linux 上使用真实 Codex 动态库验证加载和回环转发。先按[开发环境](getting-started.md)准备隔离数据库。不要加载来源不明的库。

联调未发布的 SDK 时，使用两个相邻的本地工作区。先在 `ai-gateway-connectors` 按 `docs/development.md` 启用 `.cargo/config.toml.example` 中的本地 SDK 补丁。若已有 `.cargo/config.toml`，合并补丁而不要覆盖现有配置。在外仓运行 `cargo metadata --format-version 1 >/dev/null` 更新本地锁文件，确认 SDK 指向当前 `ai_gateway/crates/connector-sdk`。不要发布带路径补丁的锁文件。

回到 Gateway 仓库根目录执行：

```sh
# 仅联调本地插件时启用：export AI_GATEWAY_LOCAL_CONNECTORS_REPO="$(cd ../ai-gateway-connectors && pwd)"
AI_GATEWAY_TEST_CODEX_PLUGIN="$(./scripts/prepare-connector-tests.sh)"
export AI_GATEWAY_TEST_CODEX_PLUGIN
cargo test --locked -p ai-gateway-connector-sdk --all-targets
cargo test --locked -p ai-gateway-connector-host -- --include-ignored
cargo test --locked --test control_plane_integration \
  codex_connector_forwards_responses_and_images_with_shared_credentials -- --exact
```

也可将本地外仓路径作为脚本的唯一参数。没有本地路径时，脚本读取[测试制品版本](../../tests/fixtures/codex-plugin.json)。`revision` 为空时脚本会退出，不会自动取最新分支或加载旧插件。

## 固定版本和切换

1. 先让外仓的 `Cargo.toml` 指向已发布的 SDK 完整提交。移除本地补丁，重新生成并核对 `Cargo.lock`，在外仓运行 `make check` 和 `make verify-dev`。
2. 把包含该 SDK 依赖的外仓完整提交及插件版本写入 Gateway 的测试制品版本文件。取消 `AI_GATEWAY_LOCAL_CONNECTORS_REPO`，再用上述脚本验证固定版本。
3. 网关与 Codex 插件成套升级和回退。ABI 1 不代表命令兼容。协议不匹配时拒绝使用该插件，不回退到通用观测器。单实例操作见[切换版本](../user/connector-plugins.md#4-切换版本停用或删除)。
