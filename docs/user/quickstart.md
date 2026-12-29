# 快速开始

> 状态：当前。

本例在本机启动网关，把客户端模型 `gateway-demo` 接到你自己的 Chat Completions 上游。
全程用 curl 调用 Console API，无需构建浏览器界面。

准备 Linux、Bash、Docker Compose、OpenSSL、curl、jq，以及上游的 Base URL、模型 ID 和 API Key。要用容器运行网关，请看 [Compose 部署](production-deployment.md)。使用本地文件数据库请看 [SQLite 部署](sqlite.md)。

- Linux 归档：在解压目录执行 `./bin/ai-gateway --version`，跳过构建。程序已嵌入 Console。
- 源码：在仓库根目录用 [go.mod 指定的 Go 工具链](../../go.mod)执行 `CGO_ENABLED=0 go build -o ./bin/ai-gateway ./cmd/gateway`。

以下命令均在对应根目录执行。`docker-compose.yml` 只启动 PostgreSQL。

## 1. 准备数据库与 Console 密钥

以下命令只用于**新部署**，请使用新的 PostgreSQL 卷和独立的部署目录。不同 Compose 项目名不会隔离宿主机的 `config/`。若已有实例或同名卷，请先核对[数据库升级与恢复步骤](upgrades.md)。整段执行，任一目标文件已存在时会在写入前停止。

```bash
(
  set -e
  umask 077
  for file in ./config/{config.toml,postgres-password,console-jwt-private.pem,console-jwt-public.pem}; do
    if [[ -e "$file" || -L "$file" ]]; then
      printf '已存在，停止初始化：%s\n' "$file" >&2
      exit 1
    fi
  done
  mkdir -p ./config
  cp config.example.toml ./config/config.toml
  openssl rand -hex 32 > ./config/postgres-password
  openssl genpkey -algorithm Ed25519 -out ./config/console-jwt-private.pem
  openssl pkey -in ./config/console-jwt-private.pem -pubout \
    -out ./config/console-jwt-public.pem
  docker compose up -d
  docker compose ps
)
```

编辑刚复制的 `config/config.toml`，保留 `[database]` 的示例值：

1. 确认目标数据库为空且可写。
2. 在 `[console]` 中改为 `enabled = true`，设置 `host = "127.0.0.1"`、`port = 3001` 和 `ui_enabled = false`。本例只从本机访问。
3. 启用 `[auth]` 及该段各配置项。示例中的两个 PEM 文件路径指向上一步生成的密钥。

等 `docker compose ps` 中的 `postgres` 显示 `healthy`，再创建账户。

## 2. 创建首个管理员

用标准输入设置密码，输入时终端不会回显。

```bash
set +x
IFS= read -r -s -p '管理员密码（至少 12 字节）: ' admin_password
printf '\n'
printf '%s' "$admin_password" | ./bin/ai-gateway bootstrap-admin \
  --email admin@example.com --display-name "Initial Admin" --password-stdin
unset admin_password
```

`bootstrap-admin` 退出码为 0 后即可启动服务。已有管理员忘记密码时，请用[管理员密码重置](security.md#紧急重置管理员密码)。

## 3. 启动并登录

在一个终端启动服务：

```bash
./bin/ai-gateway serve --config ./config/config.toml
```

只启动一个实例。

在第二个 Bash 终端检查公共端口，再登录独立的 Console 端口。后续命令都在这个终端执行：

```bash
set -euo pipefail
set +x
curl --fail-with-body -i http://127.0.0.1:3000/health

console_url=http://127.0.0.1:3001/console/v1
IFS= read -r -s -p '管理员密码: ' admin_password
printf '\n'
session=$(printf '%s' "$admin_password" | jq -Rs \
  '{email:"admin@example.com",password:.}' | \
  curl --fail-with-body --silent --show-error "$console_url/auth/login" \
    -H 'Content-Type: application/json' --data-binary @-)
unset admin_password
access_token=$(printf '%s' "$session" | jq -er '.access_token')
user_id=$(printf '%s' "$session" | jq -er '.user.id')
unset session

post_console() {
  curl --fail-with-body --silent --show-error "$console_url/$1" \
    -H "Authorization: Bearer $access_token" \
    -H 'Content-Type: application/json' --data-binary @-
}
```

`/health` 的 `204` 表示进程可达。`post_console` 用刚取得的短期登录令牌管理路由，此时客户端还没有可调用的模型。

## 4. 配置一条完整路由

**接入上游。** Base URL 保留服务商自定义的路径前缀，不包含网关自动追加的 `/v1/chat/completions`。例如，上游接口为 `https://example.com/tenant/v1/chat/completions`，则填写 `https://example.com/tenant`。下面的命令将凭证限定在该地址，创建逻辑渠道，并登记它能处理的操作和模型。

```bash
read -r -p '上游 Base URL: ' upstream_base
read -r -p '上游模型名: ' upstream_model
read -r -s -p '上游 API Key: ' upstream_secret
printf '\n'

credential_id=$(printf '%s' "$upstream_secret" | jq -Rs --arg base "$upstream_base" \
  '{name:"quickstart",kind:"bearer",secret:.,allowed_base_urls:[$base],enabled:true}' | \
  post_console routing/upstream-credentials | jq -er '.id')
unset upstream_secret
access_id=$(jq -n --arg base "$upstream_base" \
  '{name:"quickstart",provider_kind:"general",transport_kind:"go",base_url:$base,enabled:true}' | \
  post_console routing/accesses | jq -er '.id')
group_id=$(printf '%s' '{"name":"quickstart","enabled":true}' | \
  post_console routing/groups | jq -er '.id')
channel_id=$(jq -n --arg group "$group_id" --arg access "$access_id" \
  --arg credential "$credential_id" \
  '{name:"quickstart",group_id:$group,access_id:$access,credential_id:$credential,enabled:true}' | \
  post_console routing/logical-channels | jq -er '.id')
capability_id=$(jq -n --arg channel "$channel_id" --arg model "$upstream_model" \
  '{channel_id:$channel,settings:{operation:"chat_completion",enabled:true,
    available_models:[$model],request_compression:"default",test_model:null,
    test_pricing_model_id:null,auto_disable_allowed:false}}' | \
  post_console routing/capabilities | jq -er '.id')
```

**发布客户端模型。** 将 `gateway-demo` 的 Chat Completions 请求路由到上一步的上游模型。示例的四项单价均为每百万 token 1 美元，只用于网关演示记账；实际使用时填自己的价格。

```bash
model_id=$(jq -n --arg now "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{source_model_id:"gateway-demo",display_name:"Gateway demo",enabled:true,
    price_unit_tokens:1000000,input_unit_price:"1",cached_input_unit_price:"1",
    cache_write_unit_price:"1",output_unit_price:"1",price_effective_at:$now}' | \
  post_console models | jq -er '.id')
profile_id=$(jq -n --arg model "$model_id" '{model_id:$model}' | \
  post_console routing/profiles | jq -er '.id')
jq -n --arg profile "$profile_id" --arg capability "$capability_id" \
  --arg model "$upstream_model" \
  '{model_routing_profile_id:$profile,operation:"chat_completion",enabled:true,
    routing_tiers:[{priority:0,selection_strategy:"weighted_random",
      candidates:[{capability_id:$capability,upstream_model:$model,weight:1}]}]}' | \
  post_console routing/operation-rules
```

**授权调用。** 为当前管理员创建一个网关 API Key，只授予它这个渠道的访问权。客户端用这个 Key，而不是服务商的密钥或管理员登录令牌。

```bash
gateway_api_key=$(jq -n --arg user "$user_id" --arg channel "$channel_id" \
  '{user_id:$user,name:"quickstart",
    allowed_group_ids:[],allowed_channel_ids:[$channel]}' | \
  post_console api-keys | jq -er '.secret')
```

## 5. 发送第一个代理请求

先确认模型列表中有 `gateway-demo`：

```bash
curl --fail-with-body http://127.0.0.1:3000/v1/models \
  -H "Authorization: Bearer $gateway_api_key" | jq -r '.data[].id'
```

再生成一条回复。这次请求会调用真实上游，**可能产生费用**；网关的[软额度](billing.md)不是费用上限。

```bash
curl --fail-with-body http://127.0.0.1:3000/v1/chat/completions \
  -H "Authorization: Bearer $gateway_api_key" \
  -H 'Content-Type: application/json' \
  --data '{"model":"gateway-demo","messages":[{"role":"user","content":"Reply hello."}],"stream":false}'
```

响应中的 `choices[0].message.content` 是上游模型的回答。可在 [Console 请求日志](observability.md)核对客户端模型、实际使用的上游模型及用量。

结束后退出 Console。退出登录不会撤销网关 Key；按需妥善保存，或在 [Console](console.md) 撤销演示 Key。

```bash
curl --fail-with-body --silent --show-error -X POST "$console_url/auth/logout" \
  -H "Authorization: Bearer $access_token"
unset access_token gateway_api_key
unset -f post_console
```

## 遇到问题

| 现象 | 先检查 |
| --- | --- |
| 数据库认证失败 | 确认密码文件对应当前数据卷；保留已有数据卷 |
| 登录后调用 Console 返回 `401` | 重新执行登录部分获取新令牌，再从未完成的步骤继续 |
| `model_not_found` | 客户端模型名、同操作规则、Key 是否授权候选渠道或其当前组 |
| `no_healthy_channel` | 接入、凭证、组、渠道和能力是否启用，目录和候选是否匹配 |
| `accounting_unavailable` | 按[日志与监控](observability.md)检查数据库连接、容量和写入错误，保留未结算记录 |

需要浏览器管理界面时，源码用户先执行 `pnpm --dir web/console install --frozen-lockfile` 和 `make build`。归档用户无需构建。设置 `[console].ui_enabled = true`，将 `allowed_origins` 设为实际的 HTTPS 来源列表，为 Console 配置 HTTPS 反向代理并重启网关。要接入更多模型或操作，见[路由指南](routing.md)。
