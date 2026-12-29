# Docker Compose 生产部署

> 状态：当前。源码候选版和 Linux 归档使用不同的镜像准备步骤。

使用 `docker-compose.prd.yaml` 在单台主机上运行 Gateway、PostgreSQL 和嵌入式 Console。部署方负责 HTTPS 入口、可靠存储、监控和备份；该配置不提供 HA、PITR 。

## 部署前确认

- 使用支持 Compose 的 Linux Docker 主机，确认数据目录/卷容量和持久性。
- 在 `config/compose.prd.env` 固定 `COMPOSE_PROJECT_NAME` 和目标镜像版本。首次部署本基线须使用**新**项目名和空卷；之后重启本实例沿用这个项目名。
- 数据面和 Console 默认只映射宿主 `127.0.0.1:3000/3001`；PostgreSQL 不映射宿主端口。
- 以下配置命令用于新部署；已有环境请按[升级步骤](upgrades.md)备份数据库、配置和密钥。

## 1. 准备配置与密钥

为生产实例使用独立的源码目录或 Linux 归档解压目录。不同 Compose 项目名不会隔离宿主机的 `config/`，不要与快速开始共用目录。用 Bash 在根目录整段执行，任一目标文件已存在时会在写入前停止。

```bash
(
  set -e
  umask 077
  for file in ./config/{config.prd.toml,compose.prd.env,postgres-password,console-jwt-private.pem,console-jwt-public.pem}; do
    if [[ -e "$file" || -L "$file" ]]; then
      printf '已存在，停止初始化：%s\n' "$file" >&2
      exit 1
    fi
  done
  mkdir -p ./config
  cp deploy/compose/config.example.toml ./config/config.prd.toml
  cp deploy/compose/env.example ./config/compose.prd.env

  openssl rand -hex 32 > ./config/postgres-password
  openssl genpkey -algorithm Ed25519 -out ./config/console-jwt-private.pem
  openssl pkey -in ./config/console-jwt-private.pem -pubout \
    -out ./config/console-jwt-public.pem

  chmod 600 ./config/{config.prd.toml,compose.prd.env,postgres-password,console-jwt-private.pem}
  chmod 644 ./config/console-jwt-public.pem
)
```

检查 `config.prd.toml`：

- `[server]` 和 `[console]` 必须在容器内监听 `0.0.0.0`。
- `[database].url` 默认使用 Compose 服务名 `postgres`。
- 数据库密码与 JWT 密钥路径指向 `/run/ai-gateway/secrets/*`。
- 请求意图、计量事实和回执都在数据库中，查询日志队列仅在内存中。
- 核对 `[request_limits]` 的[实例预算](production-configuration.md#实例预算)和数据库中已有的单次请求上限。图片编辑原件和 Codex 转换件都使用 `/var/lib/ai-gateway/image-edit-spool`，不要改用容器的 64 MiB `/tmp` 或靠扩大 tmpfs 解决容量问题。
- 如需保存原始诊断，将 `[diagnostics].directory` 设为独立本地卷 `/var/lib/ai-gateway/diagnostics`；该卷可能含未脱敏的提示词、上游响应和凭证，限制访问并单独管理，删除 `directory` 项即可关闭磁盘持久化。
- 将 `[console].allowed_origins` 中的示例地址改为浏览器访问 Console 的实际 HTTPS 来源，含非默认端口，不要使用 `*`。

应用不会读取 `.env`。`compose.prd.env` 只由 Docker Compose 展开，
Gateway 仍只读取 TOML。

## 2. 准备镜像

Compose 和环境模板的默认值指向正式发行版（自 `v0.16.0` 起为 Go 网关；早期的 `v0.15.3` 是旧 Rust 网关）。按交付方式二选一。

### 源码候选版

先在 `config/compose.prd.env` 中替换以下三项。每次修改源码后换一个本地标签，保留已经选定的 `COMPOSE_PROJECT_NAME`。

```dotenv
AI_GATEWAY_IMAGE=local/ai-gateway
AI_GATEWAY_VERSION=go-candidate.1
AI_GATEWAY_PULL_POLICY=never
```

本地标签不会修改 Go 程序的版本常量。核对构建来源时，记录源码提交和镜像 ID，不要只看 `--version`。

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  build gateway
```

### Linux 归档

归档不含 Dockerfile 或镜像。包内 Compose 没有 `build`，也不会使用解压出的宿主机程序。已取得配套本地 Go 镜像时，将上述三项设为实际镜像名、标签和 `never`，跳到第 3 步。没有配套镜像时，可改用[归档中的程序](quickstart.md)。

仅在对应的 Go 镜像正式发布后，核对模板中的仓库和精确版本，再拉取镜像：

```bash
docker compose --env-file ./config/compose.prd.env -f docker-compose.prd.yaml pull gateway
```

## 3. 启动与验证

两种镜像都嵌入 Console，无需在运行主机安装 Node 或 Rust 工具链。只有选择 [Rust 传输](connector-plugins.md)时才需要另行运行服务并挂载套接字目录。保留 `deploy/postgres/init/001-observability.sql`，PostgreSQL 只在初始化新卷时执行该脚本。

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
| `gateway-image-edit-spool` | `/var/lib/ai-gateway/image-edit-spool` | 匿名短生命周期 scratch，不备份在途请求 |
| `gateway-diagnostics` | `/var/lib/ai-gateway/diagnostics` | 可选的未脱敏诊断，不纳入财务备份 |

可选 Rust 传输使用单独的套接字目录。

entrypoint 以 root 读取只读挂载，将配置与秘密复制到私有 tmpfs，准备卷所有权，再降权为 UID/GID `10001`。遇到权限问题，先检查挂载和运行 UID，而不是扩大容器权限。根文件系统保持只读。

不同卷名不保证磁盘隔离。核实图片、诊断与数据库卷实际所在的文件系统，优先给图片暂存使用单独的本地磁盘卷并设置配额。按默认值，要用满 1 GiB 图片预算，开始前需有至少 6 GiB 可用空间，其中 5 GiB 是写入后必须保留的余量。另留文件系统开销。同盘还要估算诊断增长、数据库 WAL、提交与恢复用量，必要时提高余量。检查运行 UID 能写入私有目录，核对文件系统可用空间与实际配额，不要仅看目录大小。

### 接入流量前验证容量

默认值是 4 核、8 GB、Gateway 与 PostgreSQL 同机且无 Swap 时的试运行起点，不是生产压测结论。若持续每秒到达 1 个请求，平均占用 30、120 或 300 秒，稳态约需 30、120 或 300 个名额。短峰值不能这样推算。128 个名额允许普通长流等待上游，图片限 2 个以减少同时转码和写盘的压力。不能据此保证 128 个大请求都能完成。

1. 在隔离实例使用临时数据库、独立卷和回环模拟上游。先让长流保持打开，再并发发送两个大编辑和多个大 JSON。记录请求大小、同时在途数、进程 RSS、容器内存、宿主机可用内存、文件描述符、数据库提交延迟、输入和暂存高水位。用[系统负载](observability.md#观察当前实例)区分拒绝原因。若峰值短于页面的刷新间隔，提高采样频率。
2. 对照验证：单独限制前台并发，确认满载时新请求立即收到 `503 gateway_busy`，已准入的流仍能交付。再用受限的测试暂存卷触发 `503 image_body_spool_unavailable`。核对模拟上游没有收到被拒请求、没有扣款或遗留意图。释放压力后应能再次调用，已结束的请求不再占用名额和输入预算。
3. 若大报文使内存紧张，先确认单次限制允许，再试 `max_decoded_input_bytes = 201326592`，即 192 MiB，复测后再调前台并发。若只有长流等待使前台触顶，且内存与数据库仍有余量，再小幅提高并发。接入流量后按同样指标复核。

本地回环实验中，4 个并发请求各带 2 MiB 文本并改写模型别名，等待响应时 Go 堆增量约 16 MiB。测试进程还包含模拟上游，这个采样值既不是 RSS 峰值，也不是固定放大倍数。不要用这次实验或旧 Rust 网关的历史 RSS 设置 Go 容器的内存硬上限。

## 6. 停止与重新启动

停止前先在入口阻止新请求，让在途请求排空：

```bash
docker compose \
  --env-file ./config/compose.prd.env \
  -f docker-compose.prd.yaml \
  stop gateway
```

`stop` 不删除持久卷。默认容器停止宽限为 3 分钟，应长于服务的请求宽限加财务和日志排空时间；改大服务超时后同时调整部署停止预算。启动或应用配置仍使用前面的 `up -d --no-build`，不可用 `down -v` 做常规维护。

## 升级、备份与验收

按[升级与恢复步骤](upgrades.md)核对数据库身份和迁移历史。验收时核对镜像身份、运行 UID、HTTPS 登录、渠道授权、日志与结算进度，以及重启后数据是否保留。实际发往上游的测试会产生费用。异机备份需有保留周期，并定期演练恢复。
