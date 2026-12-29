# Gateway transport

> Status: Current.

This optional Linux process handles HTTP/1.1 and WebSocket traffic over a private Unix socket. The Go gateway supplies the destination, proxy, pool scope, timeouts, headers and body. The service does not interpret application payloads or follow redirects.

Run `make build-transport` or `make verify-transport` from the repository root. See [socket setup](../docs/user/connector-plugins.md) before starting `bin/gateway-transport`. The gateway does not start or supervise it.

The source and tests came from `ai-gateway-connectors` commit `e130074dbec6ea3fd66d17c5926696dd887b7b58` under [AGPL-3.0-only](../LICENSE). The gateway release notices cover Go and Console dependencies only. Include the Rust dependencies' license notices separately if you redistribute the transport binary.
