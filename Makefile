SHELL := /bin/sh

DEFAULT_DATABASE_URL := postgres:///spotter_dev?host=/tmp
TRACKER_CMD ?= ./cmd/tracker
ALERT_RELAY_CMD ?= ./cmd/alert-relay
GO_BIN := $(shell go env GOPATH)/bin
GOOSE ?= $(shell command -v goose 2>/dev/null || printf '%s/goose' "$(GO_BIN)")
LOAD_ENV = if [ "$${SPOTTER_SKIP_DOTENV:-0}" != "1" ] && [ -f .env ]; then set -a; . ./.env; set +a; fi

.PHONY: setup sync-rules migrate migrate-down migrate-status sqlc codegen-events dev alerts verify verify-deployment verify-container verify-launchd verify-render-live verify-live clean

setup:
	@if [ -f package.json ]; then npm install; else echo "no package.json; skipping npm install"; fi
	@if command -v uv >/dev/null 2>&1; then \
		if [ -f pyproject.toml ]; then uv sync; else echo "no pyproject.toml; skipping uv sync"; fi; \
	else \
		echo "warning: uv not found; skipping uv sync"; \
	fi
	@go mod tidy
	@if ! command -v sqlc >/dev/null 2>&1; then go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest; fi
	@if [ ! -x "$(GOOSE)" ]; then go install github.com/pressly/goose/v3/cmd/goose@v3.27.2; fi
	@$(MAKE) sync-rules

sync-rules:
	@$(LOAD_ENV); \
	if [ ! -x scripts/install-rules.sh ]; then \
		echo "warning: scripts/install-rules.sh is missing or not executable; skipping rule sync"; \
	elif [ -z "$${SPOTTER_RULES_SRC:-}" ] || [ ! -e "$$SPOTTER_RULES_SRC" ]; then \
		echo "warning: SPOTTER_RULES_SRC is not configured or does not exist; skipping rule sync"; \
	else \
		scripts/install-rules.sh; \
	fi

migrate:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir migrations up

migrate-down:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir migrations down

migrate-status:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir migrations status

sqlc:
	@sqlc generate

codegen-events:
	@if [ -f scripts/codegen-events.ts ]; then \
		npm run codegen-events; \
	else \
		echo "not yet implemented"; \
	fi

dev:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	SPOTTER_TRACKER_CMD="$(TRACKER_CMD)" \
	SPOTTER_ALERT_RELAY_CMD="$(ALERT_RELAY_CMD)" \
	exec bash scripts/dev.sh

alerts:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	exec go run $(ALERT_RELAY_CMD)

verify: verify-deployment verify-container verify-launchd
	@go list ./... >/dev/null
	@go vet ./...
	@if [ -f package.json ]; then npm run verify; else echo "no ts yet"; fi
	@if [ -d py ] && find py -type f -name '*.py' 2>/dev/null | grep -q .; then pytest; else echo "no py yet"; fi
	@test -x "$(GOOSE)" || { echo "goose not found; run make setup" >&2; exit 1; }
	@"$(GOOSE)" -dir migrations validate
	@$(MAKE) verify-live

verify-deployment:
	@sh scripts/verify-deployment.sh

verify-container:
	@sh scripts/verify-container.sh

verify-launchd:
	@bash scripts/verify-launchd.sh

verify-render-live:
	@command -v render >/dev/null 2>&1 || { echo "render CLI not found on PATH" >&2; exit 1; }
	@render blueprints validate render.yaml

verify-live:
	@GOOSE_BIN="$(GOOSE)" bash scripts/verify-live.sh

clean:
	@rm -rf tmp/ bin/ coverage.out
