# Docker Compose 生产部署

> 状态：当前。以下步骤构建本地 Go 候选版，不代表已发布镜像。

使用 `docker-compose.prd.yaml` 在单台主机上运行 Gateway、PostgreSQL 和嵌入式 Console。部署方负责 HTTPS 入口、可靠存储、监控和备份；该配置不提供 HA、PITR 或跨主机 spool 复制。

## 部署前确认

- 使用支持 Compose 的 Linux Docker 主机，确认数据目录/卷容量和持久性。
- 在 `config/compose.prd.env` 固定 `COMPOSE_PROJECT_NAME` 和目标镜像版本。首次部署本基线须使用**新**项目名和空卷；之后重启本实例沿用这个项目名。
- 数据面和 Console 默认只映射宿主 `127.0.0.1:3000/3001`；PostgreSQL 不映射宿主端口。
- 以下配置命令用于新部署；已有环境先按[基线切换与回滚](upgrades.md)保存原账本，使用单独的工作目录、配置和密钥。

## 1. 准备配置与密钥

从仓库根目录执行：

```bash
umask 077
mkdir -p ./config
cp deploy/compose/config.example.toml ./config/config.prd.toml
cp deploy/compose/env.example ./config/compose.prd.env

openssl rand -hex 32 > ./config/postgres-password
openssl genpkey -algorithm Ed25519 \
  -out ./config/console-jwt-private.pem
openssl pkey \
  -in ./config/console-jwt-private.pem \
  -pubout \
  -out ./config/console-jwt-public.pem

chmod 600 \
  ./config/config.prd.toml \
  ./config/compose.prd.env \
  ./config/postgres-password \
  ./config/console-jwt-private.pem
chmod 644 ./config/console-jwt-public.pem
```

检查 `config.prd.toml`：

- `[server]` 和 `[console]` 必须在容器内监听 `0.0.0.0`。
- `[database].url` 默认使用 Compose 服务名 `postgres`。
- 数据库密码与 JWT 密钥路径指向 `/run/ai-gateway/secrets/*`。
- request-log spool 位于持久卷
  `/var/lib/ai-gateway/request-log-spool`。Go 使用私有 `0700` 目录，不识别旧版 Rust spool。切换前先用旧版排空并备份数据库和完整 spool，保留原卷，切勿直接挂给候选版。
- Images edit 临时 body 位于独立本地卷
  `/var/lib/ai-gateway/image-edit-spool`；该卷不需要备份，但必须有足够容量且不能改成 RAM-backed
  `/tmp`。
- 如需保存原始诊断，将 `[diagnostics].directory` 设为独立本地卷 `/var/lib/ai-gateway/diagnostics`；该卷可能含未脱敏的提示词、上游响应和凭证，限制访问并单独管理，删除 `directory` 项即可关闭磁盘持久化。
- 将 `[console].allowed_origins` 中的示例地址改为浏览器访问 Console 的实际 HTTPS 来源，含非默认端口，不要使用 `*`。

应用不会读取 `.env`。`compose.prd.env` 只由 Docker Compose 展开，
Gateway 仍只读取 TOML。

## 2. 从当前源码构建

在 `config/compose.prd.env` 中替换以下三项。每次修改源码后换一个本地版本标签。保留已经选定的 `COMPOSE_PROJECT_NAME`。

```dotenv
AI_GATEWAY_IMAGE=local/ai-gateway
AI_GATEWAY_VERSION=0.15.3-go-candidate.1
AI_GATEWAY_PULL_POLICY=never
```

本地标签用于区分构建。旧版 Rust 镜像也可能报告 `0.15.3`，不要靠 `--version` 判断构建来源。使用已发布的旧版镜像时，按对应版本的部署文档拉取，私有包需先登录 GHCR。

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  build gateway
```

Dockerfile 用 `go build -tags console` 嵌入 Console 界面。运行镜像不需要 Node 或 Rust 工具链。内置 `general` 可直接使用。需要 Codex 时，先按[连接器说明](connector-plugins.md)配置单独的可执行文件和摘要，以下各条 Compose 命令都要在主文件后追加 `-f docker-compose.connector.yaml`。

## 3. 启动与验证

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  up -d --no-build

docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  ps

curl --fail-with-body -i http://127.0.0.1:3000/health
```

预期 Gateway 与 PostgreSQL 均 healthy，`/health` 返回 `204`。这只确认进程可响应；还需建立实际路由并核对计量。Console 的 refresh Cookie 带 `Secure`，请用 HTTPS 反向代理接入浏览器。

## 4. 创建首个管理员

密码仅通过标准输入传入：

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  run --rm -T gateway \
  bootstrap-admin \
  --email admin@example.com \
  --display-name "Initial Admin" \
  --password-stdin \
  --config /run/ai-gateway/config.toml \
  < /secure/path/admin-password.txt
```

管理员密码至少 12 字节。`bootstrap-admin` 只在没有 active admin 时成功；密码文件须由部署者保护，不放进版本库。然后按[路由指南](routing.md)建立凭证、接入、渠道、能力、模型规则及 Key 授权；空数据库启动后不能直接代理。

## 5. 记录存储与运行身份

| Compose 卷 | 容器路径 | 恢复责任 |
| --- | --- | --- |
| `postgres-data` | `/var/lib/postgresql` | 数据库支持的一致备份、角色/扩展和恢复演练 |
| `gateway-go-spool` | `/var/lib/ai-gateway/request-log-spool` | 持久财务入口，保留完整目录，与数据库恢复点配套 |
| `gateway-plugins` | `/var/lib/ai-gateway/plugins` | 旧版 Rust 插件库存，只读保留，单独备份；Go 不从这里加载连接器 |
| `gateway-image-edit-spool` | `/var/lib/ai-gateway/image-edit-spool` | 匿名短生命周期 scratch，不备份在途请求 |
| `gateway-diagnostics` | `/var/lib/ai-gateway/diagnostics` | 可选的未脱敏诊断，不纳入财务备份 |

entrypoint 以 root 读取只读挂载，将配置与秘密复制到私有 tmpfs，准备卷所有权，再降权为 UID/GID `10001`。遇到权限问题，先检查挂载和运行 UID，而不是扩大容器权限。根文件系统保持只读。

## 6. 停止与重新启动

停止前先在入口阻止新请求，让在途请求排空：

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  stop gateway
```

`stop` 不删除持久卷。默认容器停止宽限为 3 分钟，应长于服务的请求宽限加日志排空时间；改大服务超时后同时调整部署停止预算。启动或应用配置仍使用前面的 `up -d --no-build`，不可用 `down -v` 做常规维护。

## 升级、备份与验收

从其他基线切换时，原卷只供原版本恢复，见[切换与回滚流程](upgrades.md)。验收时核对镜像身份、运行 UID、HTTPS 登录、渠道授权、日志与结算进度，以及重启后数据是否保留。实际发往上游的测试会产生费用。异机备份需有保留周期，并定期演练恢复。
