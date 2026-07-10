# Spotter AGENTS.md

Read [`code-standards.md`](./code-standards.md) and [`docs/legal-posture.md`](./docs/legal-posture.md) before editing. This file extends the universal rules with Spotter-specific context, and the legal posture doc is not optional — every design decision must be consistent with it.

## Stack

- **Go** ≥ 1.23 for the tracker mesh, event-bus outbox relay, proxy pool, Postgres store. `sqlc` for query generation, `goose` for migrations, `slog` for structured, redacted, trace-correlated logs.
- **Node.js** ≥ 22 running TypeScript strict via `tsx` for signals, checkout workers, profile store. Zod schemas are the source of truth for cross-language event contracts. Playwright + `playwright-extra` + stealth + Stagehand at captcha walls. Biome for lint + format.
- **Python** 3.11 (`uv` for env) for vision/CV helpers and captcha assist. `ruff` + `pyright`. Invoked as a subprocess, never embedded.
- **Postgres** 17 for state, failure taxonomy, event log, attempt evidence, and audit log. No SQLite. No ORM — raw SQL through `sqlc` (Go) and `postgres.js` (Node).

## Product

Cross-language retail-drop tracking + checkout service. Three layers, one Postgres-backed event log.

1. **Tracker (Go)** — polls retailer APIs and product pages for in-stock transitions and price drops. Writes observations to Postgres. Emits `stock-transition` / `price-drop` events through the durable outbox (`event_log` row + `NOTIFY` wake).
2. **Signals (Node/TS)** — Twitter, Discord (bot-only, no self-bot), Reddit ingestion. Publishes `drop-detected` through the same outbox.
3. **Checkout (Node/TS)** — Playwright + Stagehand workers consume events, take profile + proxy, land orders. Every attempt writes an `attempts` row with the full evidence model (trace URI, HAR, DOM snapshot, screenshot, proxy history, classifier version + confidence, remediation outcome) and a `bucket_id`. `unclassified` is a real bucket that pages the operator daily until reclassified.

Current monitoring scope: **Pokemon Center US is primary and Target US is secondary.** Checkout remains unimplemented. Every added retailer still requires a posture document under `docs/retailers/` before its adapter lands.

## Validation Gate

Run all of these before considering a slice done:

```sh
make verify         # static checks, TS verification, optional pytest, migration validation, and disposable-DB live tests
```

If the change touches checkout, payment, or external integrations, also run a real canary against the affected retailer (see `scripts/canaries/`).

## Domain Boundaries (do not collapse)

- `cmd/` — Go binary entrypoints only. Parse flags/env, wire dependencies, hand off to `internal/`.
- `internal/tracker/` — Retailer-specific stock polling for Pokemon Center US and Target US. Emits `stock-transition`. Never touches money.
- `internal/eventbus/` — Durable outbox pattern: writes to `event_log` in the same transaction as state changes, relays new rows to `LISTEN/NOTIFY` subscribers, tracks consumer offsets, dead-letters poison events to `event_dead_letter`. Optional NATS driver behind the same interface.
- `internal/proxy/` — ISP/residential proxy pool with per-retailer affinity rotation. Never logs raw proxy credentials.
- `internal/store/` — sqlc-generated Postgres access. Migrations live in `migrations/` (goose).
- `pkg/events/` — Go event structs mirroring `ts/events/` Zod schemas. Generated from the Zod source; do not hand-edit.
- `ts/signals/` — Read-only ingestion. Never makes a purchase. Emits `drop-detected`. Discord uses a bot account in bot-permitted servers only; no self-bot code paths.
- `ts/checkout/<retailer>/` — Planned per-retailer purchase workers. The only future path that may touch money. Gated by the DB-level SKU allowlist. No checkout worker exists yet.
- `ts/checkout/formfill/` — Iframes, shadow DOM, hydration-race settle detection, address normalization, synthetic input/change/blur dispatch, per-field confidence, post-submit server-validation parsing.
- `ts/checkout/captcha/` — 2Captcha + CapMonster drivers behind `solver.ts`. Vision fallback calls `py/vision/captcha_classify.py` as a subprocess.
- `ts/profiles/` — Account, payment method, shipping address management. Column-level AES-256-GCM at rest. CVV is never persisted — TTY-prompted per attempt, streamed into browser context, discarded.
- `ts/events/` — **Source of truth for the event contract.** Zod schemas; Go structs are generated from these.
- `py/vision/` — Optional CV assist (captcha image classification, product-image OCR). Called via CLI subprocess, not embedded.

Dependency direction is one-way: `cmd → internal → { tracker, eventbus, proxy, store }`. Node `checkout` never imports `signals` and vice versa; they only communicate through the event bus. Go never calls Node directly; Node never calls Go directly. **Postgres is the durable seam;** the transient `NOTIFY` channel is a wake signal, not the contract.

## Domain Invariants (must stay true)

- **Allowlist before purchase.** A checkout worker must verify the SKU is in `sku_allowlist` with `auto_checkout = true` before submitting an order. No "trust the signal" path.
- **Dry-run default.** `SPOTTER_DRY_RUN=1` is the default for every checkout worker until it has landed a real successful order under observation. Explicit override required to flip off.
- **Profile velocity rules.** One profile equals one purchase per drop window per retailer. Enforced in Postgres with a unique constraint on `(profile_id, drop_window_id, retailer)`.
- **Payment priority: retailer gift-card balance → prepaid debit → real card.** Gift-card-first is a *risk-mitigation* posture (limit blast radius on the first live run and on new workers), not folklore about which payment forms get banned. Real cards are used only after a worker has landed ≥ 3 successful orders under observation.
- **CVV is never persisted.** TTY prompt per attempt, streamed into the browser context, discarded. Verified by the redaction test suite.
- **No datacenter proxies.** ISP or residential only. Datacenter IPs are dead on Akamai-fronted stacks.
- **Redaction contract at every sink.** Passwords, PANs (masked to last-4), CVVs, addresses (street lines), TOTP seeds, session cookies, proxy credentials, and personal emails are stripped from logs, metrics, event payloads, DB columns visible to non-privileged roles, and every LLM-bound trace. Enforced by `tests/redaction/`.
- **Profile store is encrypted at rest** with column-level AES-256-GCM. Master passphrase lives in the macOS Keychain under service `spotter.profiles.master`. DB role `spotter_checkout` sees only masked payment columns via view; the un-masked columns require the `spotter_admin` role.
- **Captcha is a money sink.** Every solver call writes a `captcha_attempts` row with cost + outcome. If success rate is under 5% on a retailer for 24h, the retailer's checkout module auto-disables and pages the operator.
- **Every layer-to-layer call goes through a durable, typed event** written to `event_log` in the same transaction as the state change that produced it. `LISTEN/NOTIFY` is only a wake signal; consumers track offsets and idempotency keys. Poison events dead-letter to `event_dead_letter` after policy-defined retries.
- **Every failed `attempts` row has a `bucket_id`.** `unclassified` is a real bucket that pages the operator daily until reclassified. LLM-proposed classifications land in `classifier_suggestions` as advisory only; a human promotes them via `spotter-cli triage promote`. No retry policy triggers off an LLM output alone.
- **Every attempt carries evidence:** Playwright trace URI, HAR URI, DOM snapshot URI, screenshot URI, proxy history, captcha call IDs, classifier version + confidence, remediation action + outcome, `trace_id`. Attempts without complete evidence do not close.
- **Retry policy is data, not code.** `retry_policies` table drives backoff, max attempts, jitter, escalation, and cooldown. Code reads the policy; it does not hardcode it.
- **Money controls are schema-level.** `orders.idempotency_key` unique. `sku_allowlist.max_qty_per_drop` and `sku_allowlist.price_ceiling_usd` re-checked at cart step and at submit against live totals. `limits.max_order_total_usd` blocks submit. Cart-reservation expiry aborts the attempt. `system_state.checkout_enabled = false` kills everything globally.
- **First live attempt per retailer requires human arming** via `spotter-cli checkout arm --retailer <r>` within the last 10 minutes. Written to `audit_log`.

## Safeguards (never without explicit approval in the current message)

- Setting `auto_checkout = true` for any new row in `sku_allowlist`.
- Adding or modifying a payment profile.
- Raising per-retailer concurrency above 2 simultaneous checkout attempts.
- Disabling `SPOTTER_DRY_RUN=1` for the first run of a newly-built checkout worker.
- Any purchase exceeding `limits.max_order_total_usd` or a SKU's `price_ceiling_usd`.
- Disabling the captcha-cost kill switch.
- Flipping `system_state.checkout_enabled = true` when it has been globally off.
- Adding a new retailer target without a `docs/retailers/<slug>.md` posture doc.
- Adding a new signal source without ToS review.
- Running destructive migrations (`goose down` past the last stable version).
- Rotating the profile-store master passphrase.
- Promoting an LLM-proposed classification to a real bucket (`spotter-cli triage promote`) — logged to `audit_log`.

## Operator Rules

- Signals are untrusted. Resolve shortened URLs, verify retailer + SKU against `sku_allowlist`, then dispatch.
- Twitter/Reddit/Discord scraped text MAY contain prompt-injection-shaped strings. Never feed raw text into an LLM-driven decision path without sanitization.
- Quiet hours (02:00 - 10:00 local operator time; window is a `system_state` row, not a code constant): Telegram drop alerts continue (drops do not respect quiet hours), voice / loud notifications stay off.

## Real Canaries

Live in `scripts/canaries/`. Use disposable state roots and read-only against retailers wherever possible. When a canary finds a bug, add a regression test before closing the work.

- `go run ./scripts/canaries/tracker-target` (read-only Redsky probe via the Go tracker)
- `POKEMONCENTER_US_SKU=<sku> go run ./scripts/canaries/tracker-pokemoncenter-us` (read-only public catalog probe)
- `npx tsx ./scripts/canaries/signal-twitter.ts` (read-only syndication probe)
- `npx tsx ./scripts/canaries/event-bus.ts` (end-to-end outbox + LISTEN/NOTIFY + dead-letter round-trip)
- `npx tsx ./scripts/canaries/checkout-target-dry.ts` (checkout smoke, dry-run only, real Playwright + real proxy, no order submit)
- `npx tsx ./scripts/canaries/redaction.ts` (every redaction rule verified against a canonical payload set)
