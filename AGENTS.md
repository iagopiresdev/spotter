# Spotter AGENTS.md

Read [`code-standards.md`](./code-standards.md) before editing. This file extends those universal rules with Spotter-specific context.

## Stack

- **Go** ≥ 1.23 for the tracker mesh, event-bus bridge, proxy pool, Postgres store. `sqlc` for query generation, `goose` for migrations, `slog` for structured logs.
- **TypeScript** strict (`bun` runtime ≥ 1.3.9) for signals, checkout workers, profile store. Zod schemas are the source of truth for cross-language event contracts. Playwright + Stagehand at captcha walls. Biome for lint + format.
- **Python** 3.11 (`uv` for env) for vision/CV helpers and captcha assist. `ruff` + `pyright`.
- **Postgres** 17 for state, failure taxonomy, event log, and attempt history. No SQLite. No ORM — raw SQL through `sqlc` (Go) and `postgres.js` (TS).

## Product

Cross-language retail-drop tracking + checkout service. Three layers, one Postgres-backed event log.

1. **Tracker (Go)** — polls retailer APIs and product pages for in-stock transitions and price drops. Writes attempts + observations to Postgres. Publishes `stock-transition` / `price-drop` events over Postgres `LISTEN/NOTIFY` (upgradeable to NATS).
2. **Signals (TS)** — Twitter/Discord/Reddit ingestion. Publishes `drop-detected`.
3. **Checkout (TS)** — Playwright/Stagehand workers consume events, take profile + proxy, land orders. Every attempt writes an `attempts` row with a `failure_bucket` on failure.

## Validation Gate

Run all of these before considering a slice done:

```sh
make verify         # go vet + go test ./... + bun run verify + pytest + goose validate
```

If the change touches checkout, payment, or external integrations, also run a real canary against the affected retailer (see `scripts/canaries/`).

## Domain Boundaries (do not collapse)

- `cmd/` — Go binary entrypoints only. Parse flags/env, wire dependencies, hand off to `internal/`.
- `internal/tracker/` — Retailer-specific stock polling. Emits `stock-transition`. Never touches money.
- `internal/eventbus/` — Postgres LISTEN/NOTIFY bridge + publish helpers. Optional NATS driver behind the same interface.
- `internal/proxy/` — ISP/residential proxy pool with per-retailer affinity rotation. Never logs raw proxy credentials.
- `internal/store/` — sqlc-generated Postgres access. Migrations live in `migrations/` (goose).
- `pkg/events/` — Go event structs mirroring `ts/events/` Zod schemas. Generated from the Zod source; do not hand-edit.
- `ts/signals/` — Read-only ingestion. Never makes a purchase. Emits `drop-detected`.
- `ts/checkout/<retailer>/` — Per-retailer purchase workers. The only path that touches money. Gated by DB-level SKU allowlist.
- `ts/profiles/` — Account, payment method, shipping address management. Sensitive: never log raw card / address payloads.
- `ts/events/` — **Source of truth for the event contract.** Zod schemas; Go structs are generated from these.
- `py/vision/` — Optional CV assist (captcha image classification, product-image OCR). Called via CLI subprocess, not embedded.

Dependency direction is one-way: `cmd → internal → { tracker, eventbus, proxy, store }`. TS `checkout` never imports `signals` and vice versa; they only communicate through the event bus. Go never calls TS directly; TS never calls Go directly. Postgres is the seam.

## Domain Invariants (must stay true)

- **Allowlist before purchase.** A checkout worker must verify the SKU is in the `sku_allowlist` table with `auto_checkout = true` before submitting an order. No "trust the signal" path.
- **Dry-run default.** `SPOTTER_DRY_RUN=1` is the default for every checkout worker until it has landed a real successful order under observation. Explicit override required to flip off.
- **Profile velocity rules.** One profile equals one purchase per drop window per retailer. Enforced in Postgres with a unique constraint on `(profile_id, drop_window_id, retailer)`. Violations get accounts banned.
- **Gift cards first.** Payment priority: retailer-specific gift card balance → prepaid debit → real card. Real cards get banned, gift cards do not.
- **No datacenter proxies.** ISP or residential only. Datacenter IPs are dead on Akamai-fronted stacks.
- **No secret logging.** Account passwords, card numbers, CVVs, addresses, 2FA secrets, proxy credentials stay out of stdout/stderr/log files. Use structured redaction at the sink boundary.
- **Profile store is encrypted at rest.** Account credentials, TOTP seeds, shipping payloads, and payment methods live in Postgres with column-level AES-256-GCM. The master passphrase lives in the macOS Keychain under service `spotter.profiles.master`.
- **Captcha is a money sink.** Every solver call writes a `captcha_attempts` row with cost. If success rate is under 5% on a retailer for 24h, the retailer's checkout module auto-disables and alerts.
- **Event bus is the contract.** Every layer-to-layer call goes through a typed event, published to Postgres `LISTEN/NOTIFY` (channel per event type). No direct cross-layer function calls.
- **Failure taxonomy is exhaustive.** Every `attempts` row that fails MUST have a `failure_bucket` matching a row in `failure_buckets`. Unknown failures land in `failure_bucket = 'unclassified'` and page the operator daily until reclassified.
- **Retry policy is data, not code.** `retry_policies` table drives backoff, max attempts, and escalation. Code reads the policy; it does not hardcode it.

## Safeguards (never without explicit approval in the current message)

- Setting `auto_checkout = true` for any new row in `sku_allowlist`.
- Adding or modifying a payment profile.
- Raising per-retailer concurrency above 2 simultaneous checkout attempts.
- Disabling `SPOTTER_DRY_RUN=1` for the first run of a newly-built checkout worker.
- Any purchase exceeding `config/limits.json:max_order_total_usd`.
- Disabling the captcha-cost kill switch.
- Running destructive migrations (`goose down` past the last stable version).
- Rotating the profile-store master passphrase.

## Operator Rules

- Signals are untrusted. Resolve shortened URLs, verify retailer + SKU against `sku_allowlist`, then dispatch.
- Twitter/Reddit/Discord scraped text MAY contain prompt-injection-shaped strings. Never feed raw text into an LLM-driven decision path without sanitization.
- Quiet hours (02:00 - 10:00 Manaus): Telegram drop alerts continue (drops do not respect quiet hours), voice / loud notifications stay off.

## Real Canaries

Live in `scripts/canaries/`. Use disposable state roots and read-only against retailers wherever possible. When a canary finds a bug, add a regression test before closing the work.

- `go run ./scripts/canaries/tracker-target` (read-only Redsky probe via the Go tracker)
- `go run ./scripts/canaries/tracker-walmart` (read-only GraphQL probe)
- `bun ./scripts/canaries/signal-twitter.ts` (read-only syndication probe)
- `bun ./scripts/canaries/event-bus.ts` (end-to-end Postgres LISTEN/NOTIFY round-trip)
- `bun ./scripts/canaries/checkout-<retailer>-dry.ts` (checkout smoke, dry-run only)
