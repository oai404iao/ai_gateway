# 手动转发性能测试

> 状态：当前。仅在用户明确要求负载测试时运行。

`./scripts/run-forwarding-perf.sh` 测量本机直连模拟上游与通过 Go Gateway 转发的差异。它不需要真实凭证。不要将部署实例、业务数据库或外部地址用于此测试。

## 手动执行

准备 Linux、Go、本地 Docker 和已缓存的 `postgres:18.4-alpine` 镜像。工具使用临时 PostgreSQL 容器和回环监听器，不会拉取缺失的镜像。

```sh
./scripts/run-forwarding-perf.sh --duration 1s
```

未指定二进制时，脚本以 `CGO_ENABLED=0` 构建不含 Console 的网关。对已验证的本机构建，可指定绝对路径：

```sh
./scripts/run-forwarding-perf.sh --duration 5s --gateway-bin "$PWD/bin/ai-gateway"
```

`--duration` 指每个场景的采样时间，默认 `1s`，最长 `30m`。全部运行还需要直连对照、建库、启动和排空时间。旧版 profile、数据库管理 URL 和报告目录参数不适用。

## 对照与证据

工具分别在并发 1、32 和 128 下测试 Chat Completions 与 Responses 的 JSON 和 SSE。网关阶段结束后，先排空并核对模拟上游实收、日志投影、计量事实、结算回执和金额，再用相同并发和请求数直连。排空时间单列，不计入转发时长。没有预热。缺失回执、重复发送或未排空的样本不能算作成功吞吐。

从终端保留每个场景的直连及网关 RPS、延迟 p50、p95、p99 和首个响应正文字节 p99。首字节不等于首个模型 Token。比较版本时固定机器、数据库、文件系统、同步策略和负载时长，交错运行多个样本。如果直连也饱和，就不能把吞吐上限归因于网关。

## 当前边界

这些回环场景不覆盖实际供应商、代理 TLS、WebSocket、图片、固定到达率或分布式压测。普通 `go test ./...` 不代表做过性能测量。比对旧版报告时参阅[原始场景和采样定义](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/forwarding-performance.md)，不要把两代工具的统计值直接混用。
