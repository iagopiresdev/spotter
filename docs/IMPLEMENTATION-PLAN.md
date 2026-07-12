# Spotter Monitoring Roadmap

## Mission

Build a reliable, single-operator Pokemon product monitor that answers four questions quickly:

1. Is the monitor itself healthy?
2. Is an explicitly selected product available?
3. Is the observed price within the operator's configured ceiling?
4. What official retailer page should the operator open manually?

Pokemon Center US is the primary integration. Target US is secondary and must fail independently.

## Product Boundary

Spotter monitors, persists health, alerts, and presents official links. It does not control retailer UI or complete purchases.

The roadmap excludes:

- Automated login, cart actions, form filling, checkout, payment, or order submission.
- CAPTCHA solving or outsourcing.
- Queue, waiting-room, rate-limit, or purchase-limit bypass.
- Browser stealth, fingerprint spoofing, identity rotation, or proxy evasion.
- Account or payment profile storage.
- Resale listing automation or a multi-user service.

CAPTCHAs, queues, login, cart changes, checkout, and payment remain manual operator actions in the retailer's normal visible interface.

## Current Capability

| Area | State | Contract |
| --- | --- | --- |
| Postgres foundation | Implemented | Goose migrations, transactional events, durable offsets, retries, and dead letters |
| Pokemon Center US | Implemented | Exact-SKU public catalog parsing, restart-safe shared pacing, `Retry-After`, challenge backoff, and official product URLs |
| Target US | Implemented | Read-only Redsky parsing and official product URLs; missing Target configuration degrades Target only |
| Monitor state | Implemented | Last attempt, last success, stable failure code, consecutive failures, next poll, trace ID, and freshness |
| Dynamic allowlist | Implemented | Running tracker reconciles SKU add, enable, and disable changes within five seconds |
| Process ownership | Implemented | PostgreSQL session locks enforce one tracker and one instance of each durable consumer |
| Process health | Implemented | Append-only tracker and alert relay runs persist 15-second heartbeats, clean stops, stable failure codes, and unclean replacement history |
| Operator CLI | Implemented | Health status, audited SKU lifecycle, stable JSON, and guarded official-link handoff |
| Alert relay | Implemented | Durable stdout or Telegram notifications with price-gated links |
| macOS service management | Implemented | User LaunchAgents with persistent enable and disable state, relay-first startup, persisted-health checks, versioned releases, rollback, and private logs |
| Retailer interaction | Manual | Operator opens the official link and handles all retailer UI steps |

The deterministic failure-classifier package and earlier checkout-shaped database tables remain in the repository as experimental foundation. They are not wired into an executable purchase path and are not part of the current product claim.

## Current Release Slice

The current release is complete only when all of the following remain true:

- [x] `monitor_state` persists success and failure state per SKU.
- [x] Poll failures use stable redacted codes rather than raw response bodies.
- [x] Backoff schedule survives scheduler restarts.
- [x] Allowlist changes reconcile without restarting the tracker.
- [x] Missing `TARGET_REDSKY_KEY` marks only Target SKUs degraded.
- [x] `spotter-cli status` reports SKU freshness, failures, consumer lag, and dead letters.
- [x] Status requires a `spotter.alert-relay.v1` heartbeat newer than one minute whenever a SKU is enabled.
- [x] `spotter-cli sku add|list|enable|disable` uses retailer-scoped identity and audited transactions.
- [x] `sku add` requires a positive maximum acceptable price and leaves purchase automation disabled.
- [x] `spotter-cli handoff` blocks disabled, pending, degraded, stale, unavailable, unknown-price, and above-ceiling states.
- [x] `spotter-cli handoff` prints only an official retailer URL; explicit `--open` launches that validated URL in the normal visible browser without page interaction.
- [x] `spotter.alert-relay.v1` consumes through a distinct durable offset.
- [x] Actionable alerts use the latest monitor-certified available observation and include a link only when the SKU remains enabled, health is fresh, and current price is within the ceiling.
- [x] Current available state becomes a linkless watch alert for disabled, degraded, stale, missing-price, missing-ceiling, or above-ceiling conditions; events superseded by unavailable state are dropped.
- [x] Telegram reads its token from a bounded private file, not an environment value or command argument.
- [x] Offline tests cover status, SKU lifecycle, handoff guards, alert enrichment, notifier failures, retries, and replay behavior.
- [x] `make verify` passes without contacting a retailer or Telegram.
- [x] Retailer request deadlines and challenge failures survive tracker restarts and overlapping process starts.
- [x] A second tracker exits with a stable failure code while the current owner remains healthy.
- [x] `spotter-cli status` exposes persisted retailer request deadlines and challenge state.
- [x] Tracker and alert relay runs persist start, heartbeat, stop, and unclean replacement history.
- [x] `spotter-cli status` exposes both required process rows, lifecycle counts, latest instance state, and one-minute staleness.
- [x] Missing, stopped, or stale runtime processes degrade status when a SKU is enabled while an empty allowlist remains `idle`.
- [x] macOS user LaunchAgents install disabled and unarmed, start relay before tracker, persist stop across GUI logins, and validate process health.
- [x] Local service upgrades and rollback require stopped agents and retain only current and previous versioned releases.

## Operator Commands

| Command | Purpose |
| --- | --- |
| `spotter-cli status [--json]` | Inspect monitor freshness, durable consumer lag, and dead letters |
| `spotter-cli sku add` | Add or update one retailer-scoped SKU with label and maximum price |
| `spotter-cli sku list [--retailer] [--json]` | List allowlist and latest persisted monitor state |
| `spotter-cli sku enable` | Resume one exact retailer and SKU identity |
| `spotter-cli sku disable` | Stop one exact retailer and SKU identity without deleting history |
| `spotter-cli handoff` | Validate health, freshness, availability, and price before printing an official link |
| `spotter-cli digest` | Inspect the experimental failure-attempt taxonomy when such rows exist |
| `spotter-cli classify` | Reproduce a deterministic evidence classification from stdin without changing state |

Human output supports direct use. JSON is the stable automation contract. Degraded status and blocked handoff return nonzero exit codes.

## Data Model

| Table | Current role |
| --- | --- |
| `retailers` | Retailer slug, region, pacing hint, and posture reference |
| `sku_allowlist` | Exact monitored products, enabled state, label, and price ceiling |
| `observations` | Append-only successful normalized observations |
| `monitor_state` | Current per-SKU health and retry schedule |
| `retailer_request_state` | Retailer-wide request deadline, challenge failure count, and stable failure code |
| `runtime_process_runs` | Append-only tracker and alert relay starts, heartbeats, stop state, and unclean replacement history |
| `event_log` | Canonical typed event stream |
| `consumer_offsets` | Per-consumer durable position and failure state |
| `event_dead_letter` | Poison events that exceeded delivery retries |
| `audit_log` | Redacted operator mutation history |

Historical experimental tables are not evidence that their associated runtime exists. Any future schema cleanup must preserve operational history and use a separately reviewed migration.

## Next Priorities

### 1. Host Recovery Drills

- Exercise a real Mac logout and login with the agents enabled.
- Exercise a reboot followed by GUI login and verify persisted process history and durable alert offsets.
- Confirm sleep and wake behavior is understood and monitoring resumes without unsafe state.
- Record recovery evidence without secrets, hostnames, or private configuration.

Ship criterion: after real host transitions, monitoring resumes only in the documented GUI-login scope, durable alert offsets continue, any at-least-once duplicate retains the same event ID, and `status` reports the recovery.

### 2. Retention And Recovery

- Add a tested 30-day observation-retention command.
- Preserve the latest observation referenced by current monitor state.
- Add backup and restore procedures for allowlist, audit records, monitor health, and consumer offsets.
- Report retention failures through status rather than relying on terminal output.

Ship criterion: a disposable database can be backed up, pruned, restored, and verified without losing current SKU identity or replay correctness.

### 3. Alert Operations

- Add a controlled Telegram canary for a dedicated operator-owned test chat.
- Add delivery-health summary and last successful notification time to `status`.
- Add configurable quiet presentation without suppressing durable event capture.
- Add bounded reminder policy for long-lived actionable stock without notification storms.

Ship criterion: one controlled Telegram message succeeds, a forced failure retries and dead-letters with a stable code, and no secret appears in logs or evidence.

### 4. Retailer Adapter Hardening

- Maintain strict redacted fixtures for every accepted response shape.
- Record contract-review dates and reconsideration triggers in each retailer posture file.
- Improve typed distinction between network, challenge, parser, and configuration failures.
- Keep aggregate request floors independent of SKU count.

Ship criterion: each live canary returns either a valid observation or a typed fail-closed error, with no false stock transition recorded.

### 5. Additional Retailers

Add a retailer only when the operator explicitly requests it and all of these exist first:

- A reviewed `docs/retailers/<slug>.md` posture.
- A stable official product URL function.
- Strict parser fixtures and fail-closed unknown-state handling.
- Retailer-wide pacing and `Retry-After` behavior.
- A read-only explicit canary.
- Status, alert, and handoff coverage.

Retailer expansion does not change the manual acquisition boundary.

## Validation

The single validation entrypoint is:

```sh
make verify
```

It must remain retailer-offline and Telegram-offline. Live retailer and notification checks are separate, explicit, operator-approved canaries.

Every implementation slice should answer:

1. What state is persisted?
2. What stable event or failure code is emitted?
3. What does `spotter-cli status` show afterward?
4. Can a notification failure be retried without duplicating the canonical event?
5. Can the operator act manually without Spotter controlling retailer UI?
