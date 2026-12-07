.PHONY: help check-docs check-rust check-rust-sqlite check-console check-fast verify-console

help:
	@echo "Targets:"
	@echo "  make check-docs        - Validate Markdown structure, links, metadata, and whitespace"
	@echo "  make check-rust        - Run rustfmt and workspace clippy (-D warnings)"
	@echo "  make check-rust-sqlite - Run workspace clippy (-D warnings) with sqlite-backend"
	@echo "  make check-console     - Run OpenAPI drift check, format check, typecheck, and oxlint"
	@echo "  make check-fast        - Run check-docs, check-rust, and check-console"
	@echo "  make verify-console    - Run full Console gate (check-console + vitest + build)"

check-docs:
	python3 scripts/check-docs.py
	python3 scripts/check-ci-guards.py
	git diff --check

check-rust:
	cargo fmt --check
	cargo clippy --locked --workspace --all-targets -- -D warnings

check-rust-sqlite:
	cargo clippy --locked --workspace --all-targets --features sqlite-backend -- -D warnings

check-console:
	pnpm --dir web/console generate:api:check
	pnpm --dir web/console format:check
	pnpm --dir web/console typecheck
	pnpm --dir web/console lint

check-fast: check-docs check-rust check-console

verify-console: check-console
	pnpm --dir web/console test
	pnpm --dir web/console build
