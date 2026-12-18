# 项目级系统 E2E

> 状态：当前。使用独立 Gateway 进程、隔离数据库和模拟上游。

## 选择验证层级

| 要验证的行为 | 入口 |
| --- | --- |
| 路由、权限、终态、计价和恢复 | `make verify-go` |
| 进程启动、双库、SSE 首事件、实际余额和回执 | `make verify-parity` |
| 注册的管理接口和未登录访问 | `go test ./internal/console ./e2e/go_parity` |
| 真实 Rust 子进程与回环 HTTP、WS | [子进程验收](connector-plugins.md#验收边界) |
| 浏览器交互和模拟管理 API | `pnpm --dir web/console e2e` |
| 浏览器或客户端连接真实网关 | 下述系统测试的可选参数 |

## 本地运行

先按[开发环境](getting-started.md)准备依赖。测试只能使用合成身份和隔离数据库。不要传入现有部署地址、真实上游密钥、个人客户端登录目录或对外暴露的监听器。

```sh
make build
uv run --with-requirements e2e/requirements.txt python e2e/run.py --help
uv run --with-requirements e2e/requirements.txt python e2e/run.py --backend sqlite
uv run --with-requirements e2e/requirements.txt python e2e/run.py --backend postgres
```

默认程序为 `bin/ai-gateway`。`--binary` 指定本机其他构建。`--browser` 需要嵌入 Console 的网关和 Playwright。`--clients` 需要测试配置所指定的 Codex 与 Pi 客户端。`--connector` 只接受受信任的本机连接器程序，用于设置与 OAuth 计划验证，不是原生插件安装包。

## 恢复与对账

按请求 UUID 核对模拟上游实收、计量事实、唯一回执、余额和 Key 已用额度。请求日志是投影，不是扣费证明。重启后再次查询相同 UUID，重复投递不应改变已结算余额。只有意图、没有可信终态的请求必须待核对，不能自动重发。

数据库中断、进程强杀和设备断电是不同故障。用 `go test -count=1 ./internal/journal ./internal/ledger ./internal/store` 验证本地崩溃重放和成对恢复。演练从旧版交接时，另按[双库交接步骤](getting-started.md#go-与双后端)指定旧版二进制。不得针对现有业务库执行破坏性测试。

## 覆盖边界与维护

报告要列出实际启用的后端、客户端、浏览器、连接器及跳过的用例。回环测试不证明真实供应商可用。旧版的原生插件、C 故障注入和客户端场景记录见[历史系统测试](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/system-e2e.md)，不能将历史记录算作本轮验收。
