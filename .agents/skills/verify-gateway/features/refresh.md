# Refresh a Codex credential

An administrator can rotate a credential without letting an older refresh overwrite its replacement.

## Sub-features

- `rotate` advances the credential generation on success.
- `stale` protects a newer generation.
- `uncertain` prevents a second send after an unknown result.

## How to get to it (user POV)

POST to `/console/v1/routing/upstream-credentials/codex/{id}/refresh` as an administrator.

## Driving it with verify

Preconditions: `"$v" refresh` uses an in-process admin handler, synthetic token sender and temporary SQLite database.

- **Rotate.** Run `"$v" refresh`. `TestRefreshSQLite` checks HTTP 204, generation 2 and the rotated token.
- **Replace while pending.** A late result returns 409. Generation 3 retains the replacement token.
- **Replace or delete before completion.** Check `TestLateRefreshSQLite` for `replacement_claimed` and `deleted`. Success, invalid token, timeout and confirmed non-send must all preserve the newer or deleted row. A second refresh returns 422 or 404 respectively, with only one sender call.
- **Lose the result.** A send error returns 502. Another refresh returns 422, and the scheduled worker does not resend. SQLite retains `uncertain`.

## Gotchas

An expired refresh token requires reauthorization. An uncertain send alone does not. This test does not verify a live OAuth exchange or administrator login.
