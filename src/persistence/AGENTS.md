# Persistence layer contributor guide

> Status: Current.

Scope: `src/persistence/` PostgreSQL and Linux single-instance SQLite repositories, metering durability, and recovery. Follow [database architecture](../../docs/development/database-architecture.md), [persistence contracts](../../docs/development/persistence-contracts.md), [independent metering](../../docs/development/independent-metering.md), and [SQLite lifecycle](../../docs/development/sqlite-lifecycle.md).

## Guardrails

- **Driver isolation:** Keep `sqlx`, `Pg*`, and `Sqlite*` types strictly inside `src/persistence/` and `src/database.rs`. `src/application/` and `src/http/` are checked by AST contract tests in [interfaces.rs](../../tests/contracts/interfaces.rs) and must only see repository types and `RepositoryError`.
- **Dual-backend parity:** Any schema or control-plane mutation change must keep PostgreSQL and SQLite migrations and repository behavior aligned.
- **Metering & recovery:** Request logs are a projection, not the financial ledger. Preserve spool checkpoints, unique settlement receipts, and transaction rollback/audit atomicity.
- **File size discipline:** Prefer splitting new domain repository methods into cohesive submodules rather than growing monolithic files further.
