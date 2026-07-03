# Spotter — Implementation Plan

**Purpose.** Build a polyglot retail-drop tracker + adversarial-web checkout service that exercises every must-have and green-flag from the target role spec: high-throughput Go tracker, TS/Playwright browser automation, Python vision/CV assist, Postgres state + failure taxonomy, proxy rotation, captcha engineering, and permanent-fix agent-reliability engineering.

**Baseline we're pulling from.** `~/projects/hoard` — Bun/TS + Playwright, 223/223 tests green, working monitors for Target/Walmart/GameStop/Sam's Club/JP-trio, encrypted profile store, event bus, Twitter signals, economics/consolidation. We port the mature pieces and *replace* the weak ones (SQLite → Postgres, per-monitor polling loop → Go goroutine mesh, missing Amazon/BestBuy/PokéCenter monitors, missing Discord signals, missing failure taxonomy).

---

## Phase 0 — Foundations (day 1)

**Goal:** everything compiles, migrates, and the event bus round-trips end-to-end. No retailer work yet.

- [ ] `git init` + private repo scaffolded (this doc lands in commit 1).
- [ ] Vendored `code-standards.md` + `.leak-terms.json` synced from the operator's canonical rules workspace.
- [ ] Registered in the operator's cross-repo project manifest as `visibility: private`.
- [ ] `go.mod` + `bun install` + `uv sync` skeletons.
- [ ] `Makefile` with `setup`, `dev`, `verify`, `migrate`, `sqlc`, `codegen-events`.
- [ ] Postgres schema v1: `sku_allowlist`, `retailers`, `attempts`, `failure_buckets`, `retry_policies`, `sessions`, `profiles`, `proxies`, `captcha_attempts`, `event_log`, `drop_windows`.
- [ ] Goose migrations wired. `make migrate` idempotent.
- [ ] sqlc config + first generated `store` package.
- [ ] Zod schemas in `ts/events/` are canonical. `pkg/events/` Go structs generated from them (via a small `codegen-events.ts` script, not hand-written).
- [ ] Event bus: Postgres LISTEN/NOTIFY driver (Go publisher, Go + TS subscribers). Interface allows swapping in NATS later.
- [ ] Canary: `event-bus.ts` publishes from TS → Go subscriber logs it, and vice versa. Zero retailer traffic.

**Ship-criterion:** `make verify` green, `make dev` boots the tracker, and the event-bus canary round-trips a fake `drop-detected` through Postgres in <50ms locally.

---

## Phase 1 — Tracker mesh in Go (days 2–3)

**Goal:** replace Hoard's per-monitor Bun poller with a single Go tracker that runs *N* goroutines across `SKU × retailer × proxy` and writes observations to Postgres.

- [ ] Port `parseGameStopHtml`, Target Redsky, Walmart GraphQL parsers into Go. Keep parser contracts identical to Hoard's tests; port the test fixtures wholesale.
- [ ] `internal/tracker/scheduler.go` — priority-aware ticker per SKU with jitter, per-retailer rate limits from `retailers` table.
- [ ] `internal/proxy/pool.go` — ISP/residential pool with per-retailer sticky-session affinity, health scoring, automatic rotation on 403/418/429.
- [ ] `internal/store/observations.go` — every poll writes an `observations` row; state transitions (`OOS→IN_STOCK`, `IN_STOCK→OOS`, price change) emit an event.
- [ ] Structural manipulation helpers (URL param jitter, header rotation, TLS fingerprint via `github.com/refraction-networking/utls`).
- [ ] Metrics: Prometheus endpoint on `:9090` with per-retailer success rate, proxy pool health, poll latency histogram.
- [ ] Canaries: `go run ./scripts/canaries/tracker-{target,walmart,gamestop,samsclub}` — all read-only.

**Green-flag hit:** Go for high-throughput tracking systems. Structural manipulation. TLS fingerprinting via utls (sneaker-bot lineage).

**Ship-criterion:** tracker sustains 6 retailers × 20 SKUs × 5 proxies at 1 Hz on the Mac Mini without breaching the retailer rate limits, and a synthetic in-stock transition on any monitor lands in Postgres + fires an event within 500ms.

---

## Phase 2 — Failure taxonomy + retry engine (day 4)

**Goal:** the "Triage & Classification" responsibility, made real.

- [ ] `failure_buckets` seeded with the failure classes we already know: `retailer_403`, `retailer_418`, `retailer_429`, `retailer_5xx`, `captcha_wall`, `stock_flip_lost_race`, `profile_velocity_hit`, `payment_declined`, `payment_gift_card_zero_balance`, `shipping_address_rejected`, `account_flagged`, `session_expired`, `playwright_timeout`, `parser_regression`, `unclassified`.
- [ ] `retry_policies` table: `(failure_bucket, backoff_strategy, max_attempts, escalation_action)`. Escalation actions: `rotate_proxy`, `rotate_profile`, `switch_retailer`, `disable_sku_temp`, `page_operator`.
- [ ] `internal/triage/classifier.go` — classifies an `attempt.error_json` into a bucket. Deterministic rule table first; LLM fallback for `unclassified` (via ollama/local first, escalate to Claude only if operator opts in).
- [ ] `internal/triage/retry.go` — reads policy, computes next attempt, publishes `retry-scheduled` event.
- [ ] Daily digest: `spotter-cli digest --since 24h` prints failure-bucket histogram + top three unclassified error signatures for reclassification.
- [ ] Test coverage on the classifier: 100% of seeded buckets have at least one fixture.

**Must-have hit:** "monitor and manage daily failure buckets; build out a robust failure taxonomy and implement sophisticated, automated retry logic."

**Ship-criterion:** every failed attempt in the previous 24h maps to a non-`unclassified` bucket, or the digest surfaces it for the operator.

---

## Phase 3 — Checkout workers, TS + Playwright/Stagehand (days 5–7)

**Goal:** port Hoard's working checkout workers (Target, Walmart, GameStop, Sam's Club) into `ts/checkout/`, upgrade the browser layer, and fill the missing lanes (Amazon, Best Buy, Pokémon Center US).

- [ ] Wire `ts/checkout/runtime.ts` — subscribes to `stock-transition` on Postgres LISTEN, filters by `sku_allowlist`, dispatches to per-retailer worker.
- [ ] Port + upgrade: `target/`, `walmart/`, `gamestop/`, `samsclub/` — Playwright with `playwright-extra` + stealth, browser context per profile, persistent storage state, canvas/WebGL fingerprint per profile.
- [ ] New: `amazon/`, `bestbuy/`, `pokemoncenter/` (US). Best Buy first (Akamai-light, easiest win). Amazon last (hardest, needs Turnstile + PDP-to-cart replay).
- [ ] **Stagehand integration** on one worker (Amazon) to explicitly demonstrate the framework. Compare success rate vs vanilla Playwright over a week.
- [ ] Form-fill accuracy layer: `ts/checkout/formfill/` — schema-driven, per-retailer form maps in Postgres (`retailer_forms` table), with structured injection + validation. When a form field goes missing/moves, the failure lands in bucket `parser_regression` and pages.
- [ ] Captcha layer: 2Captcha + CapMonster drivers behind `ts/checkout/captcha/solver.ts`. Every solve writes to `captcha_attempts`. Cost kill-switch: <5% success/24h on a retailer auto-disables it.
- [ ] **Vision-model captcha fallback** (Python): `py/vision/captcha_classify.py` for cheap image-select captchas (bicycles/traffic-lights). Called via subprocess; results feed into the same solver interface.
- [ ] Dry-run canaries per retailer.

**Must-haves hit:** browser automation (Playwright/Stagehand), captcha engineering (commercial solvers + vision fallback), form-fill/data-injection accuracy layer, adversarial web navigation.

**Ship-criterion:** 7 retailer checkout workers, all dry-run canaries green, at least one successful live order under observation, and the captcha kill-switch verified end-to-end (force a solver failure loop → retailer auto-disables in <5 minutes).

---

## Phase 4 — Signals, Discord + Twitter + Reddit (day 8)

**Goal:** sub-2s drop-to-event latency by adding Discord ingestion. Twitter/Reddit continue to work in the background.

- [ ] Port Hoard's Twitter syndication poller to `ts/signals/twitter/`. Zero logic changes; adapt to Postgres event bus.
- [ ] **Discord ingester** (new): `ts/signals/discord/` — WebSocket gateway client with self-bot fallback (operator-approved account only), listens on PokeDeals / AlertBots / BotBroker channels. Deduped, URL-resolved, verified against `sku_allowlist`, published as `drop-detected`.
- [ ] Reddit `r/PokemonTCGDeals` new-post stream via public JSON API + non-default UA (per TOOLS.md Reddit note).
- [ ] Prompt-injection sanitization on ALL scraped text — required by operator rule.
- [ ] Signal-source scoring: `sources` table tracks per-source latency + true-positive rate. Discord should dominate; if not, we have a bug.

**Ship-criterion:** signal-to-tracker-confirmation median latency ≤ 3s across a 24h window, with Discord as the fastest source ≥ 70% of the time.

---

## Phase 5 — Adversarial hardening + geo (days 9–10)

**Goal:** the "adversarial web navigation" bullet, in production.

- [ ] Bright Data + Oxylabs adapter behind the same `internal/proxy/` interface. Config-driven; either provider swappable at runtime.
- [ ] Geo-gating workarounds: per-SKU region requirements in `sku_allowlist.regions[]`. Tracker refuses to poll a US-only SKU through a JP proxy, and vice versa.
- [ ] TLS-fingerprint rotation (utls) + JA3 diversity metrics per retailer.
- [ ] Session-stall diagnosis harness: `spotter-cli diagnose <session_id>` replays the last N events + Playwright trace + proxy history + captcha calls for a stalled session. Outputs a bucket recommendation for the classifier.
- [ ] Anti-bot research doc: `docs/anti-bot.md` — current defenses per retailer, our counter, last known good technique, next hypothesis. Updated every time a retailer flips a defense.

**Green-flag hit:** Bright Data / Oxylabs, geo-gating workarounds, sneaker-bot patterns.

**Ship-criterion:** all 7 US retailers reachable from Mac Mini (Manaus) at ≥90% success rate on read-only polls for 24h.

---

## Phase 6 — Operator surfaces + observability (day 11)

- [ ] Telegram alerts (drop detected, checkout succeeded, checkout failed with bucket, retailer auto-disabled, daily digest).
- [ ] `spotter-cli` subcommands: `status`, `digest`, `diagnose`, `sku add|list|allow`, `profile list`, `retailer disable|enable`, `replay <attempt_id>`.
- [ ] Grafana dashboards (local, LAN-only) reading Prometheus metrics: per-retailer success, proxy pool health, captcha cost, failure-bucket histogram.
- [ ] Structured logs (`slog` Go, `pino` TS) piped to a single Postgres `logs` table with a 30-day retention job.

**Ship-criterion:** every domain event visible in one of Telegram / `spotter-cli status` / Grafana within 5 seconds of it happening.

---

## Phase 7 — Portfolio polish (day 12)

- [ ] `docs/architecture.md` — the diagram the hiring manager will screenshot.
- [ ] `docs/failure-taxonomy.md` — the failure-bucket catalog with real production examples.
- [ ] `docs/anti-bot-case-studies.md` — three write-ups: one retailer we cracked, one we're losing on, one where the defense flipped and we adapted in <24h.
- [ ] Clean commit history via `scripts/git-safe-commit.sh` throughout (no `--no-verify`).
- [ ] Optional public sibling repo: `spotter-public-notes` — a *rewritten* subset of the anti-bot case studies + architecture write-ups, scrubbed by the leak scanner, suitable for linking on a resume.

---

## Cross-cutting rules (enforced from commit 1)

- **Postgres is the seam.** No direct Go↔TS function calls. Ever.
- **Event schema in Zod, generated to Go.** One source of truth.
- **No `git commit --no-verify`.** Use the operator's `git-safe-commit.sh` wrapper.
- **Vendored `code-standards.md` + `.leak-terms.json` synced from the operator's canonical rules workspace.** `make sync-rules` verifies drift.
- **Every retailer has a canary before it has a checkout worker.**
- **Dry-run default until first successful live order under observation.**
- **Failure bucket on every failed attempt, no exceptions.**
- **Retry policy is data, not code.**

## Cross-repo boundary compliance

- Repo registered in the operator's cross-repo manifest as `visibility: private`.
- `~/.local-rules/spotter/.leak-terms.json` gets the tier-2 sidecar wordlist.
- The operator's leak scanner runs `--staged` on every commit via git hook.
- Any operator-facing prose (README, docs/) uses "the operator" and "an operator" rather than internal identities.
- Internal workspace/assistant names are never referenced in-tree — enforced by the scanner.

## Deferred / explicit non-goals

- Not building a UI. Zero front-end code. All operator surfaces are CLI + Telegram.
- Not building reseller listing automation.
- Not chasing Pokémon Center US auto-checkout (cancellation rate too high per Hoard's non-goals list). We monitor but don't checkout.
- Not building our own captcha model — commercial solvers + narrow vision-model fallback only.
