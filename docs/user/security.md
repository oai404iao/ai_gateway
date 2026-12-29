# 安全运行与账户恢复

> 状态：当前。

网关持有可发起付费调用的客户端 Key、上游密钥与 OAuth Token。部署时分别限制谁能访问数据面、管理账户、读取数据库备份或安装原生代码。

## 选择暴露范围

| 入口 | 认证与部署要求 |
| --- | --- |
| 公共 `/v1/*` | Gateway API Key；按实际消费者设置防火墙、TLS 和反向代理 |
| `/health` | 无认证，返回 `204`；不证明业务、数据库或结算就绪 |
| Console `/console/v1/*` | 登录用户的 JWT；独立监听器，浏览器必须通过 HTTPS |
| 嵌入 UI | 只由 Console listener 提供，不能放到数据面端口 |
| PostgreSQL | 默认仅宿主 loopback 或 Compose 内部网络，不应直接暴露公网 |

Gateway 不终止 TLS。反向代理需允许流式响应和 WebSocket Upgrade，并设置覆盖模型响应时长的超时；不要无意删除用于会话隔离的允许 Header。同源 Console 不需要 CORS 授权。反向代理应保留外部 `Host` 和浏览器发送的 `Sec-Fetch-Site`。仅在需要跨源访问时把可信的 HTTP(S) 来源列入 `allowed_origins`，不能使用 `*`。未列入的来源不获跨域读取权限，跨站写入会被拒绝。CORS 不能替代鉴权。

## 保护配置与凭证

- 首次创建秘密前设置 `umask 077`；限制配置目录、JWT 私钥、数据库密码和导出文件的读写权限。
- 普通用户和管理员可以按产品权限查看已保存的客户端 API Key；管理员还可从通用上游凭证详情读取静态密钥。不要假设这些值只有创建时可见。
- 常规 Codex 列表和详情不返回已保存 Token；管理员显式导出会获得原始 Token 和代理认证信息。按未加密密钥备份处理导出包，不放入工单、截图或日志。
- 数据库及其备份包含秘密；当前未额外提供上游秘密的列级静态加密。文件权限、磁盘加密和受保护备份由部署方落实。
- `[diagnostics].directory` 可能保存未脱敏的请求体、响应体和上游响应头。客户端入站请求头仅排除网关鉴权用的 `Authorization`，其余值（包括 `Cookie`）不脱敏。只有管理员能通过 Console 读取原始诊断，但下载的 JSON 同样包含这些敏感数据。目录权限保持 `0700`，文件、快照和下载副本都按密钥保护，不要附在公开工单中。

- 上游改地址前先审核凭证[允许的完整 Base URL](upstream-credentials.md#限定允许的目标地址)。

不要在共享终端启用 `set -x` 后执行含秘密的命令，也不要使用 `curl -v` 收集带认证的完整请求。错误详情可能包含上游返回的文本或结构化对象，分享前仍须检查。

## 限制传输服务访问

可选的 [Rust 传输服务](connector-plugins.md)能看到上游认证头、请求体和代理凭证。仅允许受信任的服务账户访问套接字和父目录，不要记录原始帧。

## 保护财务与恢复证据

额度不预留资金，余额允许为负；RPM、并发、健康和 Session affinity 均为进程本地状态，不是多实例共享限额。需要严格支出或隔离保证时，不能仅依赖这些软检查。

数据库记录请求意图，不能当缓存清理；Images edit spool 只是短生命周期 scratch，不包含可恢复 HTTP 会话。只有 intent、没有完整终态的请求需保留待核对，不能记零、删除 intent 或凭重启宣称退款。Codex 未知 quota-reset 结果同样不能自动重试或清除保护状态。

备份应覆盖同一恢复点的数据库、配置、JWT 密钥与可选传输服务配置，并保留匹配二进制。秘密备份应加密、受限访问，并有独立于源主机的副本；归档成功或 checksum 正确不等于已经验证可恢复。SQLite 使用[离线工具](sqlite.md#停机备份)，升级恢复见[升级指南](upgrades.md)。

财务恢复依赖数据库意图、事实和回执，不依赖查询日志或图片暂存卷。

## 紧急重置管理员密码

若 active admin 遗失密码，可在有权读取配置和访问数据库的主机执行 stdin-only CLI；这是主机恢复权限，不是匿名 Console 接口。SQLite 必须先停止服务，管理员 CLI 不能与其运行进程同时持有数据库。

```bash
read -r -s -p '新管理员密码（至少 12 字节）: ' new_password
printf '\n'
printf '%s' "$new_password" | ./bin/ai-gateway reset-admin-password \
  --config /absolute/path/config.toml \
  --email admin@example.com --password-stdin
unset new_password
```

替换二进制和配置路径为实际位置；源码开发可使用 `./bin/ai-gateway`。命令只重置匹配邮箱的 active admin，以 Argon2 哈希保存密码，撤销全部 Console Session 并清除临时改密标记；不会修改数据面 Key、余额或路由。密码至少 12 字节，不输出密码或哈希。

恢复其他用户请在 Console [签发临时密码或重新邀请](console.md#协助用户恢复密码)。
