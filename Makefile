.PHONY: help check-docs check-go check-console check-fast verify-console verify-go verify-parity verify-cutover build
.PHONY: test-core test-critical build-transport verify-transport

help:
	@echo 'check-fast       Docs, Go formatting, vet and Console static checks'
	@echo 'test-core        Billing, upstream, routing, policy and transform tests'
	@echo 'test-critical    Selected Relay, ledger and probe regressions'
	@echo 'verify-go        Unit tests and race detector'
	@echo 'verify-console   Console checks, tests, build and embedded assets'
	@echo 'build            Linux gateway with embedded Console'
	@echo 'build-transport  Optional Linux Rust service: bin/gateway-transport'
	@echo 'verify-transport Rust checks, socket integration and business race tests'
	@echo 'verify-cutover   Local deployment, built-in providers, browser and restart gates'
	@echo 'verify-parity    Boot isolated SQLite and PostgreSQL fixtures (Docker)'

check-docs:
	python3 scripts/check-docs.py
	python3 scripts/check-ci-guards.py
	git diff --check

check-go:
	@test -z "$$(gofmt -l cmd internal migrations/embed.go docs/reference/embed.go web/console/*.go e2e/go_parity)" || { gofmt -l cmd internal migrations/embed.go docs/reference/embed.go web/console/*.go e2e/go_parity; exit 1; }
	go vet ./...

test-core:
	go test ./internal/billing ./internal/upstream ./internal/routing ./internal/policy ./internal/transform

test-critical:
	go test -run '^Test(RevokeAfterIntent|FirstSSEErrorDoesNotReplay|WSContinuationBeforeAck|QuotaBeforeProjection|FreezePriceAtBodyReady|PermitDeferredForeignKey|PartialUsageNeverCharges|TerminalPersistence|TruncatedProbeDisablesByStatus)$$' ./internal/relay ./internal/ledger ./internal/probe

verify-go: check-go
	CGO_ENABLED=0 go test ./...
	go test -race ./...
ifdef AI_GATEWAY_LEDGER_TEST_POSTGRES
	env -u AI_GATEWAY_LEDGER_TEST_POSTGRES go test -count=1 -v -run '^TestGateway$$/^(Startup|Grace)$$' ./cmd/gateway
	env -u AI_GATEWAY_LEDGER_TEST_POSTGRES go test -count=1 -v -run '^Test(PermitDeferredForeignKey|PermitCancelledWrites|PermitOldBuildAndCancelledPublisher|PermitConcurrentSettlement|RevokeAfterIntent|WSRetireOnlyAfterPublication|FreezePriceAtBodyReady)$$' ./internal/relay
endif

build:
	pnpm --dir web/console build
	CGO_ENABLED=0 go build -trimpath -tags console -o bin/ai-gateway ./cmd/gateway

build-transport:
	cd transport && cargo build --locked --release --target-dir target
	install -Dm755 transport/target/release/gateway-transport bin/gateway-transport

verify-transport: build-transport
	cd transport && cargo fmt --check
	cd transport && cargo clippy --locked --all-targets -- -D warnings
	cd transport && GATEWAY_TRANSPORT_BIN="$(CURDIR)/bin/gateway-transport" cargo test --locked --release --target-dir target
	GATEWAY_TRANSPORT_BIN="$(CURDIR)/bin/gateway-transport" go test -count=1 -v -run '^Test(Native|Rust|Subscription)$$' ./internal/transport ./internal/console
	python3 scripts/test-transport.py

verify-parity: build
	GATEWAY_PARITY_BIN="$(CURDIR)/bin/ai-gateway" GATEWAY_PARITY_SQLITE_BIN="$(CURDIR)/bin/ai-gateway" go test -count=1 -v ./e2e/go_parity

verify-cutover: build
	@test -n "$(GATEWAY_TEST_IMAGE)" || { echo "Set GATEWAY_TEST_IMAGE" >&2; exit 1; }
	GATEWAY_PARITY_BIN="$(CURDIR)/bin/ai-gateway" GATEWAY_PARITY_SQLITE_BIN="$(CURDIR)/bin/ai-gateway" go test -count=1 -v ./e2e/go_parity
	go test -race -count=1 ./cmd/gateway ./internal/provider/... ./internal/transport ./internal/relay ./internal/provideradmin ./internal/probe
	uv run --no-project python scripts/verify-local-cutover.py --binary bin/ai-gateway --image "$(GATEWAY_TEST_IMAGE)"
	uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend sqlite --browser
	uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend postgres --browser

check-console:
	pnpm --dir web/console generate:api:check
	pnpm --dir web/console format:check
	pnpm --dir web/console typecheck
	pnpm --dir web/console lint

check-fast: check-docs check-go check-console

verify-console: check-console
	pnpm --dir web/console test
	pnpm --dir web/console build
	go test -count=1 -v -tags console -run '^TestConsoleStaticOrigin$$' ./internal/console
