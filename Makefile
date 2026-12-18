.PHONY: help check-docs check-go check-console check-fast verify-console verify-go verify-parity verify-cutover build

help:
	@echo 'check-fast       Docs, Go formatting, vet and Console static checks'
	@echo 'verify-go        Unit tests and race detector'
	@echo 'verify-console   Console checks, tests and production build'
	@echo 'build            Linux gateway with embedded Console'
	@echo 'verify-cutover   Local handoff, paired child, browser and restart gates'
	@echo 'verify-parity    Boot isolated SQLite and PostgreSQL fixtures (Docker)'

check-docs:
	python3 scripts/check-docs.py
	python3 scripts/check-ci-guards.py
	git diff --check

check-go:
	@test -z "$$(gofmt -l cmd internal migrations/embed.go docs/reference/embed.go web/console/*.go e2e/go_parity)" || { gofmt -l cmd internal migrations/embed.go docs/reference/embed.go web/console/*.go e2e/go_parity; exit 1; }
	go vet ./...

verify-go: check-go
	CGO_ENABLED=0 go test ./...
	go test -race ./...

build:
	pnpm --dir web/console build
	CGO_ENABLED=0 go build -trimpath -tags console -o bin/ai-gateway ./cmd/gateway

verify-parity: build
	GATEWAY_PARITY_BIN="$(CURDIR)/bin/ai-gateway" GATEWAY_PARITY_SQLITE_BIN="$(CURDIR)/bin/ai-gateway" go test -count=1 -v ./e2e/go_parity

verify-cutover: build
	@test -x "$(GATEWAY_HANDOFF_FROM)" && test -x "$(GATEWAY_TEST_CONNECTOR)" && test -n "$(GATEWAY_TEST_IMAGE)" || { echo "Set GATEWAY_HANDOFF_FROM, GATEWAY_TEST_CONNECTOR and GATEWAY_TEST_IMAGE" >&2; exit 1; }
	GATEWAY_PARITY_BIN="$(CURDIR)/bin/ai-gateway" GATEWAY_PARITY_SQLITE_BIN="$(CURDIR)/bin/ai-gateway" go test -count=1 -v ./e2e/go_parity
	go test -race -count=1 ./internal/connector ./internal/relay ./internal/pluginadmin ./internal/probe
	uv run --no-project python scripts/verify-local-cutover.py --binary bin/ai-gateway --child "$(GATEWAY_TEST_CONNECTOR)" --image "$(GATEWAY_TEST_IMAGE)"
	uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend sqlite --browser --connector "$(GATEWAY_TEST_CONNECTOR)"
	uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend postgres --browser --connector "$(GATEWAY_TEST_CONNECTOR)"

check-console:
	pnpm --dir web/console generate:api:check
	pnpm --dir web/console format:check
	pnpm --dir web/console typecheck
	pnpm --dir web/console lint

check-fast: check-docs check-go check-console

verify-console: check-console
	pnpm --dir web/console test
	pnpm --dir web/console build
