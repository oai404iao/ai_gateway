# Response transformations and metering

> Status: current. The Go gateway does not load native response adapters.

The gateway keeps the client protocol unchanged. Use the [transform DSL](transform-dsl.md) for supported header and event edits. Put provider-specific parsing in the [Codex child](connector-plugins.md), not in display rules.

## Ordering

1. The transport decodes HTTP content codings. The Go observer reads the original decoded bytes for `general`. For Codex, the child sends observation facts alongside the data.
2. The gateway applies the response header rules before committing the headers. For SSE, it assembles complete events before applying configured event edits. WebSocket edits must preserve the event type and response identity.
3. The [presentation layer](../../internal/upstream/presentation.go) removes attribution from supported Responses output. The gateway never feeds the displayed result back into the observer.

## Failure boundaries

An edit cannot authenticate a caller, change the selected price or reopen a completed request. Do not synthesize a completion on a truncated stream or replay a request after a dispatch of unknown outcome. A display error and an unknown token count are separate conditions. See [observation](usage-normalization.md) and [settlement](independent-metering.md).

## Verification

```sh
go test ./internal/transform ./internal/upstream ./internal/ws ./internal/relay
```

Use the [child test instructions](connector-plugins.md#验收边界) for the IPC path. The [former adapter contract](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/connector-response-adapters.md) documents historical fixtures only.
