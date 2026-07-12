---
name: verify
description: Run Spotter's complete deployment, container, unit, database, and process verification gate.
---

# Verifying Spotter

## One Command

```sh
make verify
```

This is the repository's single required validation gate. It runs deployment and real container checks, portable launchd static checks, Go vet and tests, TypeScript lint and type checking, Python tests when Python code exists, migration validation, Postgres-backed package tests, and real relay and tracker boot, process registration, and shutdown checks.

## Deployment Checks

`make verify` includes both deployment phases as required parts of the same gate.

`verify-deployment` uses the repository Node.js toolchain to parse `render.yaml` and validate it against a compact repository-pinned snapshot captured from Render's current official JSON schema. It then checks the pinned Dockerfile shape, nonroot runtime declaration, direct database reference, singleton guard disks, arming and secret-path contracts, shell syntax, and forbidden migration or plaintext-token patterns. The pinned snapshot makes repository verification deterministic; it can lag the platform and does not prove that the current Render platform will accept the Blueprint.

`verify-container` builds the actual `linux/amd64` image, inspects its platform, user, entrypoint, command, and stop signal, runs the packaged CLI and Goose, validates packaged migrations, and exercises both Render entrypoints. It verifies that the common runtime gate holds without starting a service and exits cleanly on `SIGTERM`, then checks the armed tracker and relay paths. The relay tests use a local `root:1000` mode `0640` mount with supplementary group `1000`, require the runtime token copy to be mode `0600`, and verify that an absent token fails closed with a stable code and no configured-path leakage.

`make verify` requires a running Docker daemon. It does not contact Render, a retailer, or Telegram. With an authenticated Render CLI, `make verify-render-live` remains an optional current-platform check before creation or deployment. It invokes `render blueprints validate render.yaml`, is not part of the deterministic repository gate, and does not apply the Blueprint.

## macOS Service Checks

Portable launchd checks validate shell syntax and textual property-list policy on every platform. On macOS, `make verify` also runs `plutil` lint, the offline lifecycle suite with disposable paths and a fake `launchctl`, then loads a uniquely labeled disposable real user agent in `gui/<uid>`, kills it, verifies that `launchd` restarts it, and boots it out. The canary never loads the Spotter tracker or relay and uses no production configuration.

Linux reports an explicit skip for the Darwin-only `plutil` lint, offline lifecycle, and real `launchctl` checks. This gate does not simulate logout, login, full-disk-encryption pre-login, reboot, sleep, or wake. Those host transitions remain operator drills. See [macOS launchd deployment](../../../docs/deployment/launchd.md).

## Disposable Database

The live phase creates a uniquely named `spotter_verify_*` database and refuses to reuse an existing database. It applies migrations, verifies an independent write/read/delete round trip, proves operational pacing state and runtime process history survive migration rollback and reapply, runs the Postgres-backed event bus, tracker, operator, alert, and process health tests, sends a synthetic canonical event through the diagnostic relay and checks its durable offset, boots the tracker on the safe empty-allowlist path, rejects a second tracker owner, verifies dynamic SKU reconciliation without retailer traffic, force kills and restarts the tracker to prove unclean replacement fencing, verifies persisted process registration and stop behavior, verifies the development supervisor removes the tracker and alert relay on TERM and peer failure, and drops only the database it created.

Set `KEEP_VERIFY_DB=1` only when debugging a failed run. The generated database name is printed before creation.

## Prerequisites

- Postgres 17 reachable through standard libpq settings: `PGHOST`, `PGPORT`, `PGUSER`, and an optional password source such as `.pgpass` or `PGPASSFILE`.
- `psql` and `dropdb` on `PATH`.
- `goose` at `$(go env GOPATH)/bin/goose` or on `PATH`. Run `make setup` to install the pinned version.
- Node.js 22 or newer and installed dependencies.
- Docker CLI access to a running compatible daemon.
- macOS user-service checks additionally require `bash`, `launchctl`, and `plutil`; Linux skips them after portable policy checks.

No retailer traffic occurs. The boot check uses a fresh database with no allowlisted SKU and requires no retailer credentials.

## Focused Commands

Use `make verify-live` when only the disposable Postgres, runtime process history, and process checks are needed. Use `go test ./internal/triage -count=1` for the classifier and retry-engine slice.

After `make migrate`, `make dev` builds temporary tracker and alert-relay binaries, supervises both against `DATABASE_URL`, and stops both when either exits or the supervisor receives INT or TERM.

Use `scripts/launchd/spotter-launchd.test.sh` for the disposable offline macOS lifecycle suite and `scripts/launchd/launchctl-canary.sh` for only the disposable real crash-restart canary. The full gate remains authoritative.
