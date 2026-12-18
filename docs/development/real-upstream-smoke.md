# Real upstream smoke test

> Status: current. This is an explicit, paid validation path and is never part
> of ordinary tests.

Run `go test -run '^TestSmoke' ./e2e/go_parity` for local checks. A passing local check is not evidence of a live provider request. Use the paid commands below only with explicit authorization and dedicated test credentials.

## Forwarding coverage

The Go test uses a loopback gateway listener, a synthetic client key, a private SQLite database and a temporary journal. It sends one request per selected case without client retries or HTTP fallback. Use HTTPS for real upstream targets.

The default profile covers Chat Completions and Responses JSON and SSE, plus Responses WebSocket. Complete optional Search and Images groups enable additional paid cases. Use the narrowest authorized mode. The [system tests](system-e2e.md) cover local clients separately.

## Local configuration

The only supported `.env` use in this repository is this test script. If no local file exists, copy the tracked template. Keep it private:

```bash
umask 077
test -e .env.real-upstream || cp .env.real-upstream.example .env.real-upstream
```

Fill these values in `.env.real-upstream`:

| Variable | Meaning |
| --- | --- |
| `REAL_UPSTREAM_BASE_URL` | Required default channel base URL for Chat Completions and Responses HTTP/SSE. The gateway appends the selected `/v1/...` route. It may include a provider path prefix, but not the final route, query, fragment, or credentials. |
| `REAL_UPSTREAM_API_KEY` | Required default credential for Chat Completions and Responses HTTP/SSE. |
| `REAL_UPSTREAM_CHAT_COMPLETIONS_MODEL` | A low-cost model supported by `/v1/chat/completions`. |
| `REAL_UPSTREAM_RESPONSES_MODEL` | A low-cost model supported by Responses HTTP/SSE and WebSocket. |
| `REAL_UPSTREAM_RESPONSES_PROFILE` | `openai_compatible` (default) or `codex_oauth` for a Codex-backed target. See the [profile boundary](#codex-target-profile). |
| `REAL_UPSTREAM_WEBSOCKET_BASE_URL` | Optional Responses WebSocket channel base URL override. Must be paired with `REAL_UPSTREAM_WEBSOCKET_API_KEY`; otherwise WebSocket uses the default URL/key. |
| `REAL_UPSTREAM_WEBSOCKET_API_KEY` | Optional Responses WebSocket credential override. Must be paired with `REAL_UPSTREAM_WEBSOCKET_BASE_URL`. |
| `REAL_UPSTREAM_SEARCH_BASE_URL` | Optional standalone web-search channel base URL. Setting any Search value requires all three Search settings. The Gateway appends `/v1/alpha/search`. |
| `REAL_UPSTREAM_SEARCH_API_KEY` | Optional dedicated standalone web-search credential. |
| `REAL_UPSTREAM_SEARCH_MODEL` | Optional Search-capable Responses model. The target channel must declare standalone web-search support. |
| `REAL_UPSTREAM_IMAGES_BASE_URL` | Optional Images channel base URL. Setting any Images value requires all three Images settings and enables both paid Images tests. |
| `REAL_UPSTREAM_IMAGES_API_KEY` | Optional dedicated Images credential. |
| `REAL_UPSTREAM_IMAGES_MODEL` | Optional low-budget model supporting both `/v1/images/generations` and multipart `/v1/images/edits`. |
| `REAL_UPSTREAM_TIMEOUT_SECONDS` | Optional per-request limit; defaults to 60 and must be at least 3. |

After explicit authorization, run from the repository root:

```bash
./scripts/run-real-upstream-smoke.sh --allow-paid
```

The default `--all` mode runs the selected profile and adds Search and Images when configured. For an explicitly authorized,
Search-only diagnostic:

```bash
./scripts/run-real-upstream-smoke.sh --allow-paid --search-only
```

For an explicitly authorized, lower-cost
diagnostic rerun of only the paid Images edit case:

```bash
./scripts/run-real-upstream-smoke.sh --allow-paid --images-edit-only
```

To use a differently named local secrets file, keep it ignored and specify:

```bash
REAL_UPSTREAM_ENV_FILE=/secure/path/upstream-smoke.env \
  ./scripts/run-real-upstream-smoke.sh --allow-paid
```

## Codex target profile

`REAL_UPSTREAM_RESPONSES_PROFILE=codex_oauth` requires `REAL_UPSTREAM_CODEX_GATEWAY_CONFIRMED=1`. Use this setting only after checking that the target is a Codex-backed gateway. Supply the target gateway API key, never an OAuth token. This profile skips unary Responses and exercises zstd SSE and WebSocket. It does not test direct OAuth authorization.

## Paid smoke boundaries

Use a dedicated test credential with a spending limit, an allowed model list and a rate limit. Never commit the secrets file, enable shell tracing or share raw provider output. Record the selected mode and any skipped cases. A timeout does not establish that the provider ignored the request. Check usage before authorizing a second attempt.

The [historical suite](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/real-upstream-smoke.md) used different local fixtures and test entry points.
