---
name: verify
description: Run Spotter's complete static, unit, database, and process verification gate.
---

# Verifying Spotter

## One Command

```sh
make verify
```

This is the repository's complete validation gate. It runs Go vet and tests, TypeScript lint and type checking, Python tests when Python code exists, migration validation, Postgres-backed package tests, and real relay and tracker boot, process registration, and shutdown checks.

## Disposable Database

The live phase creates a uniquely named `spotter_verify_*` database and refuses to reuse an existing database. It applies migrations, verifies an independent write/read/delete round trip, proves operational pacing state and runtime process history survive migration rollback and reapply, runs the Postgres-backed event bus, tracker, operator, alert, and process health tests, sends a synthetic canonical event through the diagnostic relay and checks its durable offset, boots the tracker on the safe empty-allowlist path, rejects a second tracker owner, verifies dynamic SKU reconciliation without retailer traffic, force kills and restarts the tracker to prove unclean replacement fencing, verifies persisted process registration and stop behavior, verifies the development supervisor removes the tracker and alert relay on TERM and peer failure, and drops only the database it created.

Set `KEEP_VERIFY_DB=1` only when debugging a failed run. The generated database name is printed before creation.

## Prerequisites

- Postgres 17 reachable through standard libpq settings: `PGHOST`, `PGPORT`, `PGUSER`, and an optional password source such as `.pgpass` or `PGPASSFILE`.
- `psql` and `dropdb` on `PATH`.
- `goose` at `$(go env GOPATH)/bin/goose` or on `PATH`. Run `make setup` to install the pinned version.
- Node.js 22 or newer and installed dependencies.

No retailer traffic occurs. The boot check uses a fresh database with no allowlisted SKU and requires no retailer credentials.

## Focused Commands

Use `make verify-live` when only the disposable Postgres, runtime process history, and process checks are needed. Use `go test ./internal/triage -count=1` for the classifier and retry-engine slice.

After `make migrate`, `make dev` builds temporary tracker and alert-relay binaries, supervises both against `DATABASE_URL`, and stops both when either exits or the supervisor receives INT or TERM.
