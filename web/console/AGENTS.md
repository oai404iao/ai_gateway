# Console UI contributor guide

> Status: Current.

Scope: `web/console/` React 19 + TypeScript SPA embedded into the Console listener. Follow the [Console README](README.md), [interaction standard](../../docs/development/console-interaction-standard.md), and the [visual design skill](../../.agents/skills/ai-gateway-console-design/SKILL.md).

## Guardrails

- **API contract:** Never hand-edit `src/api/generated/console-v1.d.ts`. Edit [console-v1.yaml](../../docs/openapi/console-v1.yaml), run `pnpm --dir web/console generate:api`, and commit both.
- **UI primitives & forms:** Use checked-in shadcn/Base UI wrappers (`render`, not Radix `asChild`). Seed every Select-backed React Hook Form field in `defaultValues`. Keep access tokens in memory only; preserve `ETag` / `If-Match` concurrency handling.
- **Locales:** Every user-visible text change must update both English and Chinese locales.

## Verification

```sh
pnpm --dir web/console generate:api:check
pnpm --dir web/console typecheck
pnpm --dir web/console lint
pnpm --dir web/console test
pnpm --dir web/console build
```
