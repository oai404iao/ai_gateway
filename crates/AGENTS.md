# Connector workspace crates contributor guide

> Status: Current.

Scope: `crates/connector-sdk/` (versioned C ABI contract) and `crates/connector-host/` (artifact catalog, dynamic loader, immutable plugin generations). See [SDK commands](connector-sdk/docs/commands.md) and [connector host boundary ADR](../docs/adr/connector-host-boundary.md).

## Guardrails

- **Host vs. plugin boundary:** Plugins only prepare requests and parse provider results. Authentication persistence, HTTP transport, routing, quotas, and settlement stay in the gateway host.
- **ABI & protocol versioning:** Native ABI, command protocol, and settings schema are independent versions. Keep exported manifests, C fixtures (`crates/connector-sdk/tests/fixture.c`), and host validation in sync.
- **Verification:** Because `default-members` in root `Cargo.toml` excludes `connector-sdk`, always run `cargo clippy --locked --workspace --all-targets -- -D warnings` and `cargo test --locked --workspace`.
