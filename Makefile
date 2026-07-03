SHELL := /bin/sh

DEFAULT_DATABASE_URL := postgres:///spotter_dev?host=/tmp
TRACKER_CMD ?= ./cmd/tracker
EVENTBUS_RELAY_CMD ?= ./cmd/eventbus-relay
LOAD_ENV = if [ -f .env ]; then set -a; . ./.env; set +a; fi

.PHONY: setup sync-rules migrate migrate-down migrate-status sqlc codegen-events dev verify clean

setup:
	@if [ -f package.json ]; then npm install; else echo "no package.json; skipping npm install"; fi
	@if command -v uv >/dev/null 2>&1; then \
		if [ -f pyproject.toml ]; then uv sync; else echo "no pyproject.toml; skipping uv sync"; fi; \
	else \
		echo "warning: uv not found; skipping uv sync"; \
	fi
	@go mod tidy
	@if ! command -v sqlc >/dev/null 2>&1; then go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest; fi
	@if ! command -v goose >/dev/null 2>&1; then go install github.com/pressly/goose/v3/cmd/goose@latest; fi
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
	goose -dir migrations postgres "$$DATABASE_URL" up

migrate-down:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	goose -dir migrations postgres "$$DATABASE_URL" down

migrate-status:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	goose -dir migrations postgres "$$DATABASE_URL" status

sqlc:
	@sqlc generate

codegen-events:
	@if [ -f scripts/codegen-events.ts ]; then \
		node --loader tsx scripts/codegen-events.ts; \
	else \
		echo "not yet implemented"; \
	fi

dev:
	@$(LOAD_ENV); : "$${DATABASE_URL:=$(DEFAULT_DATABASE_URL)}"; export DATABASE_URL; \
	go run $(TRACKER_CMD) & \
	tracker_pid=$$!; \
	go run $(EVENTBUS_RELAY_CMD) & \
	relay_pid=$$!; \
	trap 'kill $$tracker_pid $$relay_pid 2>/dev/null; wait $$tracker_pid $$relay_pid 2>/dev/null' INT TERM EXIT; \
	wait $$tracker_pid $$relay_pid

verify:
	@go_packages=$$(go list ./... 2>/dev/null); \
	if [ -n "$$go_packages" ]; then \
		go vet ./...; \
		go test ./...; \
	else \
		echo "no go packages yet"; \
	fi
	@if [ -f package.json ]; then npm run verify; else echo "no ts yet"; fi
	@if [ -d py ] && find py -type f -name '*.py' 2>/dev/null | grep -q .; then pytest; else echo "no py yet"; fi
	@goose -dir migrations validate

clean:
	@rm -rf tmp/ bin/ coverage.out
