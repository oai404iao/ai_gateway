# ai-gateway Console UI

> Status: Current frontend development and build guide.

The Console is a React 19 + TypeScript SPA for users and administrators. Vite
serves it during development; the production build is embedded in the Go
binary and served only on the Console listener. There is no production Node
service, SSR, or UI route on the public `/v1/*` listener.

## On this page

- [Run the development UI](#run-the-development-ui)
- [Build embedded assets](#build-embedded-assets)
- [Change the API contract](#api-contract)
- [Work on pages and forms](#page-and-form-conventions)
- [Run checks](#testing-strategy)
- [Find source files](#layout)

## Prerequisites

- Node.js 24 (declared in `engines`) and pnpm 12.23.0 (pinned by
  `packageManager`)
- A POSIX shell for test scripts; Playwright Chromium for browser tests
- For live development: a running Gateway with Console/JWT configured and a
  login account. Mocked component/browser tests do not need a Gateway or database.

## Run the development UI

Run frontend commands from `web/console/`. From the repository root, use
`pnpm --dir web/console <command>` instead.

```bash
pnpm install --frozen-lockfile
pnpm dev
```

Open `https://console.localhost:5173`. Vite proxies `/console/v1/*` to the Go
Console listener at `http://127.0.0.1:3001`; start the Gateway separately from the
repository root with `go run ./cmd/gateway`. `[console].ui_enabled` does not control Vite.

## Build embedded assets

```bash
pnpm build
```

From the repository root, build the Go binary with the Console embedded:

```bash
CGO_ENABLED=0 go build -tags console -o bin/ai-gateway ./cmd/gateway
```

Set `[console].ui_enabled = true` to serve the embedded assets. Rebuild the
binary after changing `dist/`. Without the `console` tag, enabling the UI
fails at startup. Explicit Console API routes
take precedence over the GET/HEAD SPA fallback, including JSON 404s for unknown
`/console/v1/*` paths.

See the [UI architecture](../../docs/development/console-ui.md) for cache and
security headers, listener tests, and embedding details.

## Navigate the Console

After sign-in, `/` shows the current account’s overview for both users and
administrators. The overview fetches only a summary for the previous period
and loads the plot separately from its metric cards. `/statistics` is the
personal usage report. Desktop uses a collapsible dual-scope (`Personal` /
`Admin`) sidebar (toggle with `[`); mobile uses the bottom dock and **More**
sheet. The command palette (`Ctrl+K` or `⌘K`) searches pages and entities
available to the account. The avatar menu contains **Profile**, **Sessions**,
theme/locale controls, and sign-out.

Administrators can switch between `Personal` and `Admin` scopes in the sidebar
without changing accounts. The `Admin` scope organizes management routes into
five flat domains (`Routing & Models`, `Upstreams & Infra`, `Identity & Access`,
`Observability`, and `System & Plugins`). Personal reports and logs
remain personal; `/admin/cost-statistics` and `/admin/request-logs` are the
separate cross-user views. The workspace reads from the authenticated Console
API, including when served by Vite. Fixtures and network mocks belong to tests.

Administrators can open **Templates → JS scripts** or start from a channel
capability. `Ctrl/⌘+Enter` previews the current source on the Gateway without
calling a model. For Gemini, select the URL method separately from the JSON
body. `Ctrl/⌘+S` saves a draft. Publishing switches all its bindings to that
version. An unbound script affects no requests. **Manage bindings** sets the
order, parameters and enabled state for one capability. **Versions** can
reactivate a previous release without replacing the draft.

Routing rules select the client operation. Each candidate's capability sets
the upstream operation. On Codex OAuth Responses HTTP capabilities, **Upstream
continuation** defaults to **Off**. **Observe only** keeps requests on HTTP.
**Automatic** can reuse verified history over WebSocket. **System load** shows
possible and actual continuations separately.

## Layout

- `src/api/` — typed Console client, session store, MSW/test helpers, generated
  OpenAPI types (`generated/console-v1.d.ts` is generated from the authoritative
  repository spec; `types.ts` re-exports it).
- `src/app/` — providers, router, layouts, theme.
- `src/features/` — auth, self-registration, profile, sessions, personal API
  keys/logs/cost statistics, and administrator control-plane pages. Admin
  modules include users/groups/registration codes, model pricing and routing,
  status/load/leaderboards, proxy egress diagnostics, plugins, categorized
  settings, and reusable upstream credentials. Codex pages cover workspace/member
  identity, quota windows, single/batch maintenance, and export/import review
  with in-page proxy management; personal quota views are group-scoped and read-only.
- `src/components/` — shadcn/ui primitives (`ui/`) and shared app components.
- `src/test/` — vitest setup, MSW server, deterministic fixtures.
- `e2e/` — Playwright browser smoke tests (API mocked at the network layer).

## Model configuration

Key and Policy forms save group and individual channel selections separately.
A selected group follows its current membership; a directly selected channel
stays selected if it moves. Sharing an upstream credential does not share a
grant. See the [authorization and topology contract](../../docs/development/upstream-identity-capabilities.md).

The management area provides **Upstream accesses**, **Upstream credentials**,
**Channel configuration**, and **Model configuration**.
Channel configuration combines group management, logical channels grouped by
their group, and capabilities scoped to the selected channel.

`/admin/models` has a searchable client-model directory and an embedded
operation-route editor. Wide, tall windows scroll the two panes independently;
single-pane layouts return to the original list position. Select a model, add an unused operation,
then configure explicit `(capability, upstream model)` candidates and priority
tiers. The single-operation editor creates a missing model routing profile before
saving the rule; these are separate commands, and retries reuse the profile.
Existing rules retain ETag updates and draft navigation protection. Price sync
is a separate tab; model metadata, copying, and pricing retain dedicated editors.
For multiple providers or operations, use **Onboard model** or the selected model's
**Bulk configure routes** action. These submit one reviewed transaction. For catalog-only
changes, use **Append upstream model** in the capability list.
See the [Console interaction standard](../../docs/development/console-interaction-standard.md) and
browser coverage in `e2e/model-onboarding.spec.ts`, `e2e/ux-model-workspace.spec.ts`
and `e2e/routing-topology.spec.ts`.

## Providers and transport

Choose the provider, Base URL, and timeouts under **Upstream accesses**.
Under **Upstream credentials**, choose **System default**, **Go**, or **Rust**
for each credential. All channels using that credential share its transport
for forwarding, probes, and maintenance. Anonymous channels and credentials
set to **System default** use **System settings > Transport and timeouts > Default
transport** (initially Go).

When connecting or importing an OAuth account, **System default** uses the
default transport for the initial exchange or validation. New credentials
inherit the default. If the account already exists, its transport stays
unchanged. To clear an override, edit the credential and select **System
default**. Version 4 exports preserve transport overrides.

Use **System > Codex identity** (`/admin/providers/codex`) to edit the identity
settings that Codex sends upstream. Saving requires administrator password
verification. The Console keeps the single-use authorization token in memory
and sends the draft's ETag with the update. A conflict reloads the saved settings.
Manage OAuth accounts separately under **Upstream credentials > Codex**.

## API contract

```bash
pnpm generate:api
pnpm generate:api:check
```

The TypeScript types consumed across the app are generated from
`docs/openapi/console-v1.yaml`. Never hand-edit
`src/api/generated/console-v1.d.ts`; change the spec, run `pnpm generate:api`,
and commit both. `pnpm generate:api:check` is the drift gate.

## Page and form conventions

Use Tailwind CSS v4 and the checked-in shadcn/ui `base-nova` wrappers backed by
Base UI. The `@coss` registry supplements these wrappers with [Frame](https://coss.com/ui/docs/components/frame) for grouped panels. Tables and charts keep using the shared Table and Recharts-backed Chart components. Custom triggers use `render`, not Radix `asChild`.

- Follow centralized CSS variables,
  Lucide icons, standard spacing/typography/radius tokens, shared primitives (`ResourceTable`, `StatusBadge`, `EmptyState`, `AsyncResource`, `ConfirmDialog`, `InputGroup`, `FieldError`), and Motion (`motion/react`) for application animations. Keep
  reduced-motion behavior; Nova/Base UI primitive transitions remain component-owned.
- Use Zustand for shared client state (memory-only session, theme and locale).
  Keep server state in TanStack Query, forms in React Hook Form, and local state local.
- Follow the [interaction standard](../../docs/development/console-interaction-standard.md)
  for parent links, URL list state, detail layouts, unsaved drafts and labels.
  Navigation uses links; mutations use buttons. Do not duplicate Back controls.
- Seed every Select-backed React Hook Form field in `defaultValues` so `reset()`
  values participate in validation. Show field errors and retain failed drafts.
- Keep the query cache inside the mounted session provider. Changing account or privilege scope starts a fresh cache; refreshing the bearer for the same scope does not.
- Keep access tokens in memory; refresh tokens use HttpOnly Secure cookies.
  Frontend guards are UX, never the authorization boundary.
- Preserve GET ETags and send `If-Match` for versioned mutations. A 409 requires
  reloading the current resource, not overwriting it silently.

## Testing strategy

```bash
pnpm generate:api:check
pnpm typecheck
pnpm lint
pnpm test
pnpm build
pnpm e2e:install             # first run: Chromium and OS dependencies
pnpm e2e
```

`typecheck` runs `tsc -b --noEmit`; lint runs `oxlint --deny-warnings` (not ESLint), with intentional Fast Refresh exceptions scoped explicitly in `.oxlintrc.json`. Use `pnpm test:watch` for component-test iteration.

- **Component tests** (`*.test.tsx`, vitest + jsdom + MSW): exercise pages and
  flows with deterministic MSW handlers and a per-mount `QueryClient` so cached
  query state never leaks across tests.
- **E2E** (`e2e/`, Playwright + Chromium): runs the real SPA in a browser with
  `/console/v1/*` fulfilled at the network layer, independent of the Go
  binary or PostgreSQL. The test server uses HTTP on `127.0.0.1:5174`, not the
  HTTPS development server. Add flows here as the UI grows.
- **System E2E** (repository-root `e2e/`): real embedded Gateway, database,
  browser and fixed CLIs. Use the [system guide](../../docs/development/system-e2e.md)
  when real persistence, cookie rotation or settlement must be verified.

## Licenses

The Console UI is part of `ai-gateway` and is licensed under
`AGPL-3.0-only`; see the repository root `LICENSE`. Most runtime and dev
dependencies use permissive licenses. Two third-party components are worth
calling out:

- `@fontsource-variable/geist` (OFL-1.1) — the Geist font is bundled into
  `dist/` and shipped in the binary. The SIL Open Font License requires the
  license text to accompany redistribution; see `NOTICES.md`.
- `lightningcss` (MPL-2.0) — a build-time CSS tool used by Vite/Tailwind; it is
  not shipped in the binary. MPL-2.0 is weak, file-level copyleft and fine for
  dev tooling.

See `NOTICES.md` for the attribution list and the repository root
`LICENSES/` directory for committed third-party license texts.
