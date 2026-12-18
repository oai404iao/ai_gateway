# 管理连接器插件

> 状态：当前。适用于本地 Go 候选版。

普通 OpenAI 兼容服务使用内置的 `general`，不需要外部程序。接入 Codex 订阅时，Go 网关启动单独的 Rust 连接器进程。先核对连接器状态，再[连接账号和配置路由](codex.md)。

旧版 Rust 网关使用 `.so`、`.tar.gz`、`[plugins].directory` 和 `incoming/` 扫描。候选版不从该目录安装或加载代码，也不通过 Console 上传、启用或删除二进制。旧版制品与配置请单独备份，留给旧版回滚使用。

## 1. 准备可执行文件

从与网关配套的 [ai-gateway-connectors](https://github.com/oai404iao/ai-gateway-connectors) 源码构建 `codex-connector`。在连接器仓库根目录，使用该仓库指定的 Rust 工具链：

```bash
cargo build --locked --release -p ai-gateway-connector-codex --bin codex-connector
sha256sum target/release/codex-connector
```

也可由部署方提供已验证的 Linux 可执行文件。核对来源、目标架构、运行环境的 libc 和可信构建记录中的 SHA-256。计算摘要本身不能证明制品可信。网关构建和运行环境无需安装 Rust 工具链。

连接器以网关的 UID 运行，能接触上游凭证。将文件安装到管理员管理的版本目录，建议属主为 root、权限为 `0555`。文件必须属于 root 或网关运行 UID，不能是符号链接，也不能允许组或其他用户写入。网关用户需要读取和执行权限。

## 2. 安装并启用

在网关 TOML 中配置绝对路径和 64 位小写十六进制摘要，不加 `sha256:` 前缀。以下路径适用于直接运行的网关，请替换摘要：

```toml
[plugins]
executable = "/opt/ai-gateway/current/ai-gateway-connector"
sha256 = "<替换为实际 SHA-256>"
```

使用 Compose 时，把 `AI_GATEWAY_CONNECTOR_FILE` 设为宿主机文件的绝对路径，在 TOML 中将 `executable` 改为容器内的 `/usr/local/bin/ai-gateway-connector`。每条 Compose 命令都要在主文件后追加 `-f docker-compose.connector.yaml`。例如，检查 PostgreSQL 部署的只读挂载配置：

```bash
docker compose --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml -f docker-compose.connector.yaml config --quiet
```

SQLite 使用 `-f docker-compose.sqlite.yaml -f docker-compose.connector.yaml`，不要带入 PostgreSQL 项目名或配置文件。启动时网关校验摘要，经私有 Unix socket 核对进程身份并完成协议握手。文件不匹配或握手失败会阻止网关启动。不要另行启动连接器服务。

## 3. 调整插件设置

在 Console 的插件管理中确认 `codex` 状态为 `active`，核对制品摘要。插件设置包括客户端版本、originator、User-Agent 和合成工作区。连接器提供默认值和校验规则，网关将设置保存在数据库。修改设置时按提示确认管理员密码。另一名管理员已修改设置时，先重新加载再保存。

上游声明的客户端版本、设置 schema 版本和实际运行的连接器制品是三个不同的值。修改客户端版本不需要替换程序。出现 `invalid_settings` 时先检查已保存的设置是否兼容新制品，不要删除凭证或账本。

## 4. 切换版本、停用或删除

暂停新请求，等待在途请求和 WebSocket 会话结束。保留原程序、摘要、配置和配套数据库备份。将新文件安装到新路径，更新摘要和挂载，重启网关或重新创建容器。不要原地覆盖运行中的可执行文件。切换后核对插件状态、设置与路由。已有 Responses WebSocket 会话可能需要重建上下文，未完成的 OAuth 授权可能需要重新开始。

停用前先移除相关路由或停用渠道，再移除 TOML 中的 `executable` 和 `sha256`，重新启动时取消连接器挂载。停用不删除数据库中的凭证、余额和日志。确认不再需要回滚后，再由管理员处理旧制品。网关与连接器需要配套回滚，见[升级与回滚](upgrades.md)。
