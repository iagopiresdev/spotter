# Spotter — Implementation Plan (v2)

**Purpose.** Build a focused, defensible portfolio project that demonstrates every must-have and green-flag for the target role: failure-taxonomy triage, form-fill accuracy across a fragmented site, adversarial web navigation (proxies + geo-gating), captcha engineering, Node/TS + Python + Postgres + Playwright/Stagehand, plus green-flag Go for high-throughput tracking and Bright Data adapter presence.

**v1 → v2 changes** (in response to a Codex architectural review):

- **Historical v2 scope cut to one retailer: Target US.** This was superseded by the 2026-07-10 monitoring update below; checkout remains unimplemented.
- **Legal/ToS posture added** as a first-class doc (`docs/legal-posture.md`) and referenced from every relevant AGENTS.md invariant.
- **Discord self-bot dropped.** Bot-account or public JSON only.
- **Failure taxonomy gets an evidence model** — every attempt captures Playwright trace URI, HAR URI, DOM snapshot URI, proxy history, classifier version, classifier confidence, remediation outcome. Not just a bucket enum.
- **LLM classification is advisory-only + redacted.** Unclassified stays unclassified until a human promotes.
- **Anti-bot expanded beyond JA3** — HTTP/2 fingerprinting, header order, browser-fingerprint consistency, Akamai + Shape sensor renewal, ASN reputation, subnet burn tracking.
- **Event bus upgraded to outbox + consumer offsets + idempotency + dead-letter.** `LISTEN/NOTIFY` is a wake signal; the durable log is the contract.
- **PCI/PII posture explicit.** CVV non-persistence, tokenization preferred, key rotation, DB role separation, audit log.
- **Money controls added.** Order idempotency key, per-drop budget, price ceiling at submit, cart-reservation expiry, global kill-switch, first-live-per-retailer human approval.
- **Runtime is Node.js + tsx** (not Bun) because the target role names Node/TS explicitly.
- **Bright Data → adapter-only** ($10 trial credit for smoke testing). **Webshare** is the funded provider (~$5/mo).
- **Ship criteria rewritten** to measure the claim, not the presence of the code.

**Baseline we pull from.** `~/projects/hoard` — Bun/TS + Playwright, 223/223 tests green. We port the mature Target Redsky parser, event schemas, encrypted profile-store crypto, and Twitter syndication poller. We replace SQLite → Postgres, Bun → Node, and Bun's per-monitor loop → a Go goroutine mesh.

**Timeline.** Milestone-driven, not day-driven. Each milestone has an explicit ship-criterion; the plan moves forward only when the criterion is met.

**2026-07-10 scope update.** Pokemon Center US is now the primary monitoring target and Target US is secondary. Checkout remains unimplemented. The monitor uses Pokemon Center's public catalog session, fails closed on storefront challenges, and does not implement queue or challenge bypasses.

---

## Milestone 0 — Foundations

**Goal.** Everything compiles, migrates, and the event bus round-trips end-to-end. No retailer traffic yet.

- [ ] `git init` + private repo scaffolded (this doc lands in commit 1).
- [ ] Vendored `code-standards.md` + `.leak-terms.json` synced from the operator's canonical rules workspace.
- [ ] Registered in the operator's cross-repo project manifest as `visibility: private`.
- [ ] `go.mod` + `package.json` (Node.js ≥ 22 + tsx) + `pyproject.toml` (uv) skeletons.
- [ ] `Makefile` with `setup`, `dev`, `verify`, `migrate`, `sqlc`, `codegen-events`, `sync-rules`.
- [ ] Postgres schema v1 (see § *Data model* below). Migrations via goose.
- [ ] sqlc config + first generated `store` package.
- [ ] Zod schemas in `ts/events/` are canonical. `pkg/events/` Go structs generated from them via `scripts/codegen-events.ts`.
- [ ] Event-bus module (Go + TS) — durable outbox pattern (write to `event_log` in the same tx as state changes; a poller relays new rows to `LISTEN/NOTIFY` subscribers; consumers track offsets in `consumer_offsets` and mark rows processed via idempotency key).
- [ ] `docs/legal-posture.md` committed and referenced from `AGENTS.md`.
- [ ] Redaction test suite skeleton (`tests/redaction/`).
- [ ] Canary: `event-bus.ts` publishes from TS → Go subscriber logs it → Go publishes back → TS logs it, with idempotent replay tested.

**Ship-criterion.** `make verify` green. `make dev` boots the tracker + event bridge. The event-bus canary round-trips a fake `drop-detected` through Postgres in <100ms locally, replays cleanly on a forced consumer restart, and dead-letters an intentionally poisoned event to `event_dead_letter` within one retry cycle.

---

## Milestone 1 — Go tracker mesh (Pokemon Center-first, retailer-agnostic core)

**Goal.** Replace Hoard's per-monitor Bun poller with a single Go tracker that runs *N* goroutines across `SKU × endpoint × proxy` and writes observations + transitions to Postgres.

- [ ] Maintain strict Pokemon Center public-catalog and Target Redsky parsers with offline fixtures.
- [ ] `internal/tracker/scheduler.go` — priority-aware ticker per SKU with jitter, per-retailer rate ceilings from `retailers.rate_limit_hint`.
- [ ] `internal/proxy/pool.go` — Webshare ISP driver (funded) + Bright Data driver (trial). Per-retailer sticky-session TTL, health scoring, automatic rotation on 403/418/429, ban-rate telemetry to Postgres.
- [ ] `internal/store/observations.go` — every poll writes an `observations` row; state transitions emit an `event_log` row plus a `NOTIFY`.
- [ ] Standard HTTP transports with cookie isolation, response caps, challenge detection, and fail-closed parsing.
- [ ] Structured, redacted, correlated logs (`slog` with `trace_id` propagation).
- [ ] Prometheus endpoint (`:9090`): per-retailer success rate, proxy pool health, poll latency histogram, ban rate per proxy zone.
- [ ] Canaries: `POKEMONCENTER_US_SKU=<sku> go run ./scripts/canaries/tracker-pokemoncenter-us` and `go run ./scripts/canaries/tracker-target`.

**Green-flag hit.** Go for concurrent, bounded tracking. Retailer adapters share a durable observation and event pipeline while preserving separate sessions and pacing.

**Ship-criterion.** Both adapters pass strict offline fixtures, synthetic stock transitions arrive at the diagnostic consumer, and live canaries either return a valid observation or a typed challenge failure without recording false stock. Per-SKU pacing comes from the retailer rate hint and backs off to 15 minutes after repeated failures.

---

## Milestone 2 — Failure taxonomy + retry engine

**Goal.** The role's "Triage & Classification" responsibility, with an evidence model that a real triage engineer would recognize.

- [ ] `failure_buckets` table with seeded buckets: `retailer_403`, `retailer_418`, `retailer_429`, `retailer_5xx`, `captcha_wall_akamai`, `captcha_wall_shape`, `stock_flip_lost_race`, `profile_velocity_hit`, `payment_declined`, `payment_gift_card_zero_balance`, `shipping_address_rejected`, `account_flagged`, `session_expired`, `playwright_timeout`, `parser_regression`, `dom_hydration_race`, `iframe_load_failed`, `otp_gate`, `three_ds_challenge`, `network_partition`, `proxy_ban_subnet`, `unclassified`.
- [ ] `attempts` table carries the **evidence model**: `playwright_trace_uri`, `har_uri`, `dom_snapshot_uri`, `screenshot_uri`, `proxy_history_json`, `captcha_call_ids[]`, `classifier_version`, `classifier_confidence`, `bucket_id`, `remediation_action`, `remediation_outcome`, `trace_id`.
- [ ] `retry_policies` table: `(failure_bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)`. Escalations: `rotate_proxy`, `rotate_profile`, `switch_provider_zone`, `disable_sku_temp`, `page_operator`.
- [ ] `internal/triage/classifier.go` — deterministic rule table first (regex + status-code + error-shape match). LLM fallback is **advisory-only**, redacted, writes to `classifier_suggestions` for human promotion via `spotter-cli triage promote <suggestion_id>`.
- [ ] Classifier fixture harness: every seeded bucket has ≥2 fixtures. Held-out eval set for **precision + recall per bucket**, published as `docs/failure-taxonomy.md` and re-measured each ship.
- [ ] `internal/triage/retry.go` — reads policy, computes next attempt, emits `retry-scheduled`.
- [ ] `spotter-cli digest --since 24h` — failure histogram + unclassified-signature clustering + precision/recall recap.

**Must-have hit.** "Monitor and manage daily failure buckets; build out a robust failure taxonomy and implement sophisticated, automated retry logic."

**Ship-criterion.** Held-out eval set of ≥100 real failure signatures, per-bucket precision ≥ 0.9, per-bucket recall ≥ 0.8. `unclassified` cluster ≤ 10% of daily attempts and shrinking week-over-week for two consecutive weeks. Digest reproducibly renders on demand.

---

## Milestone 3 — Target checkout worker (TS + Playwright + Stagehand)

**Goal.** One retailer, end-to-end, with the form-fill and captcha depth the role asks for.

- [ ] `ts/checkout/runtime.ts` — consumes `stock-transition` on Postgres LISTEN, filters against `sku_allowlist`, dispatches to the Target worker.
- [ ] `ts/checkout/target/` — Playwright + `playwright-extra` + stealth. Persistent storage state per profile. Canvas / WebGL / fonts / timezone fingerprint pinned per profile (`profiles.fingerprint_json`). Account-eligibility gate (≥21d, ≥3 browse, ≥1 prior purchase) enforced in DB, not code.
- [ ] **Stagehand** on the Target address + payment flow (structured form-fill against Target's hydration-heavy PDP + cart). Vanilla Playwright everywhere it does not add value.
- [ ] Form-fill accuracy layer (`ts/checkout/formfill/`) that handles: iframes (payment fields), shadow DOM, hydration races (settle detection), address normalization (USPS-style), synthetic `input`/`change`/`blur` event dispatch, per-field confidence score, post-submit server validation parsing.
- [ ] Captcha layer: 2Captcha + CapMonster drivers behind `ts/checkout/captcha/solver.ts`. Every solve → `captcha_attempts` row (retailer, solver, kind, cost_usd, latency_ms, outcome). Kill-switch: <5% success/24h on a retailer → retailer auto-disables + pages operator.
- [ ] **Vision-model captcha fallback** (Python): `py/vision/captcha_classify.py` for cheap image-select captchas; called via subprocess; result feeds the solver interface as a driver.
- [ ] Money controls (each a schema-level enforcement or DB check):
  - `orders.idempotency_key` unique.
  - `sku_allowlist.max_qty_per_drop` respected at cart step.
  - `limits.max_order_total_usd` blocks submit.
  - `sku_allowlist.price_ceiling_usd` re-verified at submit against live cart total.
  - Cart-reservation expiry timer aborts the attempt if breached.
  - Global kill-switch table row (`system_state.checkout_enabled`).
  - First live attempt per retailer requires a human `spotter-cli checkout arm --retailer target` within the last 10 minutes.
- [ ] PCI/PII controls: CVV entry via per-attempt TTY prompt (never persisted), payment tokenization used where Target's flow supports it, DB role `spotter_checkout` sees only masked payment columns via view.
- [ ] Dry-run canary + one live end-to-end order under observation.

**Must-haves hit.** Browser automation (Playwright + Stagehand). Captcha engineering (commercial solvers + vision fallback). Form-fill/data-injection accuracy across a fragmented target. Adversarial navigation (fingerprint pinning).

**Ship-criterion.** Dry-run canary green. One live successful order under observation. Over a two-week trailing window, first-attempt success rate ≥ 40% on real Target drops, with every failure classified to a real bucket (no `unclassified` on live drops). Captcha kill-switch verified end-to-end (forced solver-failure loop → retailer auto-disables in < 5 min).

---

## Milestone 4 — Signals

**Goal.** Sub-2s drop-to-event latency without violating ToS.

- [ ] Port Hoard's Twitter syndication poller to `ts/signals/twitter/`. Same event contract, Postgres bus.
- [ ] **Discord ingester** using a **bot account** in bot-permitted servers only (PokeDeals public bot channel, AlertBots public). No self-bot. Public JSON endpoints where a bot is not allowed.
- [ ] Reddit `r/PokemonTCGDeals` via public JSON API + non-default UA.
- [ ] Prompt-injection sanitization on **all** scraped text.
- [ ] Signal-source scoring: `sources` table tracks per-source latency + true-positive rate + false-positive rate. Poor sources auto-throttle.

**Ship-criterion.** Median signal-to-tracker-confirmation latency ≤ 3s over 24h, with Discord as the fastest source ≥ 70% of the time it wins. Zero self-bot code paths committed.

---

## Milestone 5 — Adversarial hardening + geo

**Goal.** The "adversarial web navigation" bullet, past JA3.

- [ ] **HTTP/2 fingerprint parity** (SETTINGS frame values + pseudo-header order + WINDOW_UPDATE cadence) matching Chrome M-current.
- [ ] **JA3 + JA4 diversity metrics** per retailer.
- [ ] **Header order + casing** rotation matching real Chrome dumps (captured via `mitmproxy` snapshots).
- [ ] **Browser fingerprint consistency check** — canvas + WebGL + fonts + timezone + language + Accept-* header set pinned per profile; runtime assertion at attempt start rejects a drifted profile.
- [ ] **Akamai + Shape** sensor renewal: capture sensor payload timing + entropy patterns; renew on session expiry rather than on cold-start where possible.
- [ ] **ASN + subnet burn tracking**: `proxy_burn_events` table, ASN retirement policy, per-zone bans triggering provider zone rotation.
- [ ] **Provider failover** — Webshare → Bright Data zone escalation when Webshare ban-rate crosses a threshold.
- [ ] **Session-stall diagnosis harness**: `spotter-cli diagnose <session_id>` replays the last N events + Playwright trace + proxy history + captcha calls; emits a bucket recommendation for classifier review.
- [ ] **`docs/anti-bot.md`** — Target-focused case-study log; updated every time Target flips a defense. Includes wins **and** walk-aways.

**Green-flag hit.** Bright Data (adapter + smoke tested). Geo-gating workarounds. Sneaker-bot patterns beyond JA3.

**Ship-criterion.** Target reachable from both the operator's origin host and the DO NYC VPS at ≥ 95% read-only-poll success over 24h. `docs/anti-bot.md` shows at least one flip-and-adapt cycle documented within 48h of the flip.

---

## Milestone 6 — Operator surfaces + observability

- [ ] Telegram alerts: drop detected, checkout attempt started, checkout succeeded (with order idempotency key), checkout failed with bucket + trace_id link, retailer auto-disabled, daily digest.
- [ ] `spotter-cli` subcommands: `status`, `digest`, `diagnose`, `sku add|list|allow`, `profile list`, `retailer disable|enable`, `replay <attempt_id>`, `triage promote <suggestion_id>`, `checkout arm --retailer <r>`.
- [ ] Grafana (LAN-only) reading Prometheus: per-retailer success, proxy pool health, captcha cost, failure-bucket histogram, precision/recall trend.
- [ ] **`trace_id` propagation** across Go tracker → event bus → TS checkout → Python vision. Single Postgres `logs` view unified across services.
- [ ] SLOs table: `slo_definitions(id, name, target_pct, window)`. Alert routing (Telegram) when SLO breach measured.
- [ ] Redaction verification test suite covers every payload flowing into logs, metrics, event bus.

**Ship-criterion.** Every domain event surfaces in one of Telegram / `spotter-cli status` / Grafana within 5s. A single `trace_id` retrieves a complete Go+TS+Python timeline in one CLI call.

---

## Milestone 7 — Portfolio polish

- [ ] `docs/architecture.md` — the diagram + explanation.
- [ ] `docs/failure-taxonomy.md` — real production examples, precision/recall table, an "unclassified → promoted" case walk-through.
- [ ] `docs/anti-bot.md` — three write-ups minimum: one Target technique we cracked, one where the defense flipped and we adapted, one where we walked away because posture did not permit the technique.
- [ ] Clean commit history via the operator's `git-safe-commit.sh` throughout (no `--no-verify`).
- [ ] Optional public sibling repo: a manually redacted subset of architecture + failure-taxonomy write-ups, leak-scanner clean, human-reviewed.

---

## Data model (Milestone 0 seed)

| Table | Purpose | Key columns |
|---|---|---|
| `retailers` | Static retailer metadata | `id`, `slug`, `rate_limit_hint`, `region`, `posture_ref` (points at `docs/retailers/<slug>.md` snapshot hash) |
| `sku_allowlist` | Which SKUs are trackable/checkoutable | `id`, `retailer_id`, `external_sku`, `label`, `enabled`, `auto_checkout`, `max_qty_per_drop`, `price_ceiling_usd`, `regions[]` |
| `observations` | Every poll result (append-only) | `id`, `sku_id`, `proxy_id`, `status`, `price_usd`, `raw_hash`, `ts` |
| `event_log` | Durable event stream (outbox pattern) | `id`, `type`, `payload_json`, `idempotency_key`, `trace_id`, `created_at`, `processed_by[]` |
| `consumer_offsets` | Per-consumer resume point | `consumer_name`, `last_event_id`, `updated_at` |
| `event_dead_letter` | Poison events | `id`, `event_id`, `reason`, `attempts`, `first_seen`, `last_seen` |
| `attempts` | Every checkout attempt with evidence | `id`, `sku_id`, `profile_id`, `proxy_id`, `outcome`, `bucket_id`, `classifier_version`, `classifier_confidence`, `playwright_trace_uri`, `har_uri`, `dom_snapshot_uri`, `screenshot_uri`, `proxy_history_json`, `captcha_call_ids[]`, `remediation_action`, `remediation_outcome`, `trace_id` |
| `failure_buckets` | Enumerated failure classes | `id`, `slug`, `description`, `evidence_required_json` |
| `classifier_suggestions` | LLM-proposed classifications awaiting human promotion | `id`, `attempt_id`, `proposed_bucket_id`, `confidence`, `rationale_redacted`, `promoted_at`, `promoted_by` |
| `retry_policies` | Backoff/max-attempts/escalation per bucket | `bucket_id`, `backoff_strategy`, `max_attempts`, `jitter_ms`, `escalation_action`, `cooldown_after_escalation_s` |
| `profiles` | Encrypted account/payment/shipping | column-level AES-256-GCM; master pass in Keychain |
| `proxies` | Per-IP metadata | `id`, `provider`, `zone`, `endpoint`, `credentials_ref`, `asn`, `country`, `sticky_ttl_s`, `health_score`, `ban_events` |
| `proxy_burn_events` | Ban/health negative events | `proxy_id`, `retailer_id`, `event`, `ts` |
| `captcha_attempts` | Every solver call | `id`, `retailer_id`, `solver`, `kind`, `cost_usd`, `latency_ms`, `outcome`, `attempt_id` |
| `orders` | Successful checkouts | `id`, `attempt_id`, `retailer_id`, `sku_id`, `qty`, `total_usd`, `idempotency_key` (unique), `payment_method`, `masked_pan_last4`, `ts` |
| `sources` | Signal source scoring | `id`, `name`, `median_latency_ms`, `true_positive_rate`, `false_positive_rate`, `last_signal_at` |
| `system_state` | Global control switches | `key`, `value_json`, `updated_at`, `updated_by` |
| `slo_definitions` | SLO targets | `id`, `name`, `target_pct`, `window`, `alert_channel` |
| `audit_log` | Sensitive-action audit | `id`, `actor`, `action`, `subject_type`, `subject_id`, `ts`, `redacted_payload_json` |
| `logs` | Unified cross-service log view | `service`, `level`, `trace_id`, `msg_redacted`, `ts` |

## Cross-cutting rules (enforced from commit 1)

- **Postgres is the seam for cross-language contracts and durable events.** Within one language, direct calls are fine.
- **Event schema in Zod, generated to Go.** Zod is canonical.
- **No `git commit --no-verify`.** Always the operator's `git-safe-commit.sh` wrapper.
- **Vendored `code-standards.md` + `.leak-terms.json` synced from the operator's canonical rules workspace.** `make sync-rules` verifies drift.
- **Every retailer has a canary before it has a checkout worker.**
- **Dry-run default until first successful live order under observation.**
- **Every failed attempt has a bucket** — `unclassified` is a real bucket and pages daily until reclassified.
- **Retry policy is data, not code.**
- **Every log/metric/event payload passes the redaction contract.** Verified in tests.

## Cross-repo boundary compliance

- Repo registered in the operator's cross-repo manifest as `visibility: private`.
- `~/.local-rules/spotter/.leak-terms.json` gets the tier-2 sidecar wordlist.
- The operator's leak scanner runs `--staged` on every commit via git hook.
- Any operator-facing prose (README, docs/) uses "the operator" and "an operator" rather than internal identities.
- Internal workspace/assistant names are never referenced in-tree — enforced by the scanner.

## Deferred / explicit non-goals

- Not building a UI. All operator surfaces are CLI + Telegram.
- Not building reseller listing automation.
- Checkout remains unimplemented. Selecting and approving a first checkout retailer is a separate milestone from monitoring.
- Not building our own captcha model — commercial solvers + narrow vision-model fallback only.
- Not bypassing Pokemon Center's virtual queue or storefront challenges.
- Not writing any code path that relies on Discord self-bot behaviour.

## Costs

| Item | When | Cost |
|---|---|---|
| Webshare free tier | Milestone 0-1 dev | $0 |
| Webshare ISP (10 US IPs) | Milestone 1+ | ~$5/mo |
| Bright Data trial credit | Milestone 5 smoke test | $10 one-time |
| 2Captcha + CapMonster | Milestone 3 | $20 each = $40 one-time |
| DigitalOcean NYC droplet ($5) | Milestone 5 | $5/mo |
| Retailer gift cards (Target) | After dry-run canary green | $25 |
| Discord signals | Milestone 4 | $0 (public bot channels only) |

**Total upfront:** ~$55. **Total ongoing:** ~$10/mo.
