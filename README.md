# Spotter

**Private, single-operator restock monitoring for Pokemon products at retail price.**

Spotter watches explicitly allowlisted products, records normalized stock observations in Postgres, and emits durable events only when a meaningful state or price transition occurs. Pokemon Center US is the primary retailer integration; Target US remains available as a secondary monitor.

![spotter demo: Chromium hits a Target product page through a banned ISP proxy, gets a 403 Akamai challenge, the classifier fires captcha_wall_akamai at 0.97 confidence, the retry policy engages rotate_proxy, the pool swaps subnets, and the next attempt lands 200 with the stock transition committing to the outbox](docs/assets/readme/spotter-demo.gif)

> [!IMPORTANT]
> Spotter currently monitors inventory only. It has no cart, checkout, account, payment, captcha-solving, or order-submission implementation.

## Current Status

| Surface | State | Notes |
| --- | --- | --- |
| Pokemon Center US | Primary monitor | Cookie-backed public catalog session, exact-variant parsing, aggregate pacing, `Retry-After`, and defense-response backoff |
| Target US | Secondary monitor | Read-only Redsky adapter; enabled only when Target SKUs and `TARGET_REDSKY_KEY` are configured |
| Event delivery | Implemented | Transactional Postgres outbox, `LISTEN/NOTIFY` wakeups, consumer offsets, retries, and dead letters |
| Failure triage | Implemented | Deterministic classifier, held-out fixtures, and database-backed retry policies |
| Checkout | Not implemented | Planned event contracts and schema exist, but no executable purchase path exists |

The Pokemon Center adapter is implementation-ready but not live-reachable from the current development network: its real canary receives a typed HTTP `403` during public catalog authentication. That response is treated as a defense signal, never as an out-of-stock observation.

## Architecture

```mermaid
flowchart LR
    PC[Pokemon Center US] --> T[Go tracker]
    TG[Target US] --> T
    T --> P[Provider-neutral transport - direct runtime]
    T --> O[(observations)]
    T --> E[(event_log outbox)]
    E --> R[eventbus relay]
    R --> C[typed consumers and CLI]
    C --> D[(offsets and dead letters)]
```

Each tracked SKU gets a scheduler loop, while retailer adapters control their own transport semantics. Pokemon Center requests pass through one context-aware retailer gate across all HTTP clients, so adding SKUs does not multiply aggregate request rate. A SKU is rechecked against the database immediately before outbound traffic.

Stock observations and their derived events are committed in the same transaction. Consumers resume from durable offsets; Postgres notifications only reduce latency and are never the source of truth.

## Design Properties

- **Explicit allowlist:** only enabled rows in `sku_allowlist` can produce retailer traffic.
- **Fail-closed parsing:** malformed JSON, SKU mismatches, missing availability, HTML challenges, and incident responses never become stock signals.
- **Exact variant isolation:** a requested child SKU cannot inherit a sibling variant's availability or price.
- **Bounded retailer traffic:** Pokemon Center uses a 30-second aggregate floor, jitter, server-directed `Retry-After`, and exponential defense backoff.
- **Durable transitions:** observations, transition detection, idempotency keys, and outbox publication share one Postgres transaction.
- **Deterministic triage:** runtime failures map to versioned buckets and data-driven retry policies; unknown signatures stay visible.
- **Sanitized telemetry:** response bodies, cookies, incident details, and transport URLs are not written into errors or logs.

## Quick Start

### Prerequisites

- Go 1.26.4
- Node.js 22 or newer
- PostgreSQL 17
- `make`
- `uv` is optional until Python helpers land

On macOS with Homebrew:

```sh
brew install go node postgresql@17 uv
brew services start postgresql@17
createdb spotter_dev
```

Install dependencies, configure the local database, and run the complete gate:

```sh
cp .env.example .env
make setup
make migrate
make verify
```

`make verify` is retailer-offline. It validates Go and TypeScript, checks generated event contracts and migrations, creates a disposable Postgres database, exercises event delivery and tracker startup, and tears everything down.

## Add A Product

The tracker intentionally seeds no products. Add SKUs explicitly after migrations:

```sql
INSERT INTO sku_allowlist (retailer_id, external_sku, label)
SELECT id, '10-10377-109', 'Pokemon Center product'
  FROM retailers
 WHERE slug = 'pokemoncenter_us'
ON CONFLICT (retailer_id, external_sku)
DO UPDATE SET enabled = true, updated_at = now();
```

Use the retailer's public SKU as `external_sku`. Restart the tracker after adding or re-enabling rows.

To stop a product without deleting its observation history:

```sql
UPDATE sku_allowlist
   SET enabled = false, updated_at = now()
 WHERE external_sku = '10-10377-109';
```

## Run

Start the tracker and diagnostic event relay together:

```sh
make dev
```

Useful commands:

| Command | Purpose |
| --- | --- |
| `make migrate` | Apply all Goose migrations |
| `make migrate-status` | Show database migration state |
| `make verify` | Run the complete offline validation gate |
| `make dev` | Supervise the tracker and event relay |
| `POKEMONCENTER_US_SKU=<sku> go run ./scripts/canaries/tracker-pokemoncenter-us` | Probe one Pokemon Center SKU through the real adapter |
| `go run ./scripts/canaries/tracker-target` | Probe enabled Target SKUs through Redsky |

## Configuration

Copy [`.env.example`](./.env.example) to `.env`. The main runtime settings are:

| Variable | Required | Purpose |
| --- | --- | --- |
| `DATABASE_URL` | No | Defaults to `postgres:///spotter_dev?host=/tmp` |
| `POKEMONCENTER_US_USER_AGENT` | No | Overrides the monitor's default user agent |
| `TARGET_REDSKY_KEY` | For Target rows | Public Redsky request key |
| `TARGET_STORE_ID` | No | Target store context; defaults to `2069` |
| `TARGET_USER_AGENT` | No | Overrides the Target request user agent |
| `SPOTTER_DRY_RUN` | Future checkout only | Remains enabled by default; the current runtime has no checkout path |

Secrets belong only in `.env` or an external secret store. Local environments, credentials, database state, logs, and evidence artifacts are ignored by Git.

## Operating Boundaries

- Single-operator inventory monitoring; there is no multi-user service surface.
- No executable checkout, payment, account-login, queue-bypass, or challenge-solving path.
- Live retailer canaries are explicit operator commands and are excluded from `make verify`.
- A supported retailer needs a reviewed posture record under `docs/retailers/`.

## Repository Layout

```text
cmd/                    Go entrypoints: tracker, event relay, and CLI
internal/tracker/       Schedulers, retailer routing, observations, transitions
internal/eventbus/      Transactional outbox, consumers, offsets, dead letters
internal/proxy/         Provider-neutral proxy reservations and health feedback
internal/triage/        Deterministic classification and retry policy
pkg/pokemoncenter/      Pokemon Center catalog client and parser
pkg/target/             Target Redsky client and parser
pkg/events/             Generated Go event contract
ts/events/              Source Zod event contract
migrations/             Goose migrations and policy seeds
scripts/canaries/       Explicit read-only retailer probes
docs/                   Runbook, failure taxonomy, and retailer posture records
```

## Documentation

- [Operator runbook](./docs/agent-runbook.md)
- [Pokemon Center US posture](./docs/retailers/pokemoncenter_us.md)
- [Target US posture](./docs/retailers/target.md)
- [Failure taxonomy](./docs/failure-taxonomy.md)
- [Implementation plan](./docs/IMPLEMENTATION-PLAN.md)
- [Legal and operating posture](./docs/legal-posture.md)

## License

No license is granted. This repository is private.
