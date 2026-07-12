# Spotter AGENTS.md

Read [`code-standards.md`](./code-standards.md) and [`docs/legal-posture.md`](./docs/legal-posture.md) before editing. Read the code-standards skill before editing. This file adds Spotter-specific boundaries to the universal quality contract.

## Stack

- **Go 1.26.4** for retailer monitoring, durable events, alert delivery, operator commands, and Postgres state.
- **Node.js 22 or newer** for the canonical Zod event schema, Go event code generation, and contract tests.
- **PostgreSQL 17** for the allowlist, observations, monitor and process health, event log, consumer offsets, dead letters, and audit records.
- **Docker** with a running daemon for the required deployment image verification.
- **macOS launchd** user agents for an operator-enabled local service after GUI login.
- **Goose** for migrations and `slog` for structured, redacted, trace-correlated logs.

No Python runtime, browser automation framework, CAPTCHA solver, payment profile store, or checkout worker is part of the implemented product.

## Product

Spotter is a private, single-operator Pokemon product monitor with durable alerts and manual official-link handoff.

1. **Tracker:** polls only enabled Pokemon Center US and Target US SKUs, persists observations and health, and emits typed stock or price events.
2. **Alert relay:** consumes actionable events through its own durable offset and sends stdout or Telegram notifications.
3. **Operator CLI:** reports health, manages the audited SKU allowlist, and prints an official retailer link only after freshness, availability, and price checks pass.
4. **Retailer UI:** the operator manually handles every page interaction, queue, CAPTCHA, login, cart action, checkout step, payment step, and order submission.

Pokemon Center US is primary. Target US is secondary. Missing Target configuration must degrade only Target SKUs and must never stop Pokemon Center monitoring.

## Validation Gate

Run the full project gate before considering a slice done:

```sh
make verify
```

This is the single required gate and it needs a running Docker daemon. It parses `render.yaml`, checks it against the repository's compact pinned snapshot of Render's official JSON schema, enforces deployment policy, and builds and exercises the actual `linux/amd64` image in addition to the language, database, process, portable launchd shell, and textual property-list policy checks. On macOS it also runs `plutil` lint, the offline launchd lifecycle suite, and a disposable real `launchctl` crash-restart canary. Linux skips those Darwin-only checks explicitly. The gate remains retailer-offline and does not contact Telegram or Render. If a change touches a retailer adapter or Telegram delivery, run the relevant explicit real canary with operator approval. Never turn a live canary into an implicit test or setup side effect.

## Domain Boundaries

- `cmd/`: binary entrypoints only. Parse flags and environment, wire dependencies, then hand off.
- `cmd/tracker/`: process lifecycle, dynamic allowlist reconciliation, and retailer configuration isolation.
- `cmd/spotter-cli/`: CLI transport and rendering. Domain behavior belongs in `internal/operator/`.
- `cmd/alert-relay/`: alert process configuration and durable consumer wiring.
- `internal/tracker/`: scheduling, fetch orchestration, observations, transitions, and persisted monitor health. It never opens retailer UI or touches money.
- `internal/operator/`: safe SKU lifecycle, health summaries, audit writes, and handoff policy.
- `internal/alert/`: event enrichment, price comparison, actionable-link policy, and notification adapters.
- `internal/retailer/`: retailer-specific validation and official product URL generation.
- `internal/eventbus/`: transactional outbox, notifications, durable offsets, retries, and dead letters.
- `internal/processhealth/`: append-only runtime starts, database heartbeats, fenced replacements, and stable stop state.
- `internal/proxy/`: provider-neutral transport reservation. The implemented runtime uses direct transport; do not add evasion behavior.
- `pkg/pokemoncenter/` and `pkg/target/`: retailer clients and strict response parsers.
- `ts/events/`: canonical cross-language event schemas. Generated Go structures in `pkg/events/` must not be hand-edited.
- `migrations/`: append-only Goose migrations and persisted constraints.
- `Dockerfile`, `.dockerignore`, and `render.yaml`: digest-pinned image packaging and the intended Render topology. They do not prove a live deployment exists.
- `deploy/render/`: fail-closed common runtime arming and relay preparation for the manually uploaded Render secret file.
- `ops/launchd/`: macOS user LaunchAgent templates. They run only in the operator's `gui/<uid>` login domain.
- `scripts/launchd/`: confined installation, persistent enable and disable lifecycle, versioned release management, rollback, private log rotation, and launchd verification.
- `docs/retailers/`: reviewed per-retailer monitoring and handoff posture.

Dependency direction is transport to domain service to storage or adapter. Cross-process communication goes through Postgres events. `LISTEN/NOTIFY` is a wake signal, not the durable contract.

## Domain Invariants

- **Explicit allowlist:** only enabled `(retailer, external_sku)` identities may produce retailer traffic.
- **No purchase automation:** `auto_checkout` stays false. No component may sign in, add to cart, fill forms, enter payment data, or submit an order.
- **Manual challenges:** Spotter never solves or bypasses a CAPTCHA, virtual queue, waiting room, rate limit, or retailer challenge. Monitoring backs off. The operator handles any retailer UI challenge manually.
- **Required price ceiling:** CLI-created SKUs require a positive maximum acceptable USD price.
- **Fail-closed links:** an official product link is actionable only when the monitor is healthy and fresh, the SKU is enabled, availability is `in_stock` or `preorder`, price is known, and observed price is at or below the ceiling.
- **Operator-invoked navigation only:** alerts may print an official URL. Only an explicit `spotter-cli handoff --open` command may launch a validated supported HTTPS URL in the normal visible browser after every handoff guard passes. No component may inspect or interact with the page.
- **Persist every monitor outcome:** successful polls write observations and health. Failed polls write a stable redacted failure code, trace ID, consecutive-failure count, and next-poll time.
- **Primary isolation:** optional Target configuration failure cannot take down Pokemon Center monitoring.
- **Dynamic lifecycle:** the running tracker reconciles add, enable, and disable changes without restart.
- **Audited mutations:** every SKU add, enable, or disable operation writes a redacted `audit_log` row with an operator actor.
- **Durable alerts:** `spotter.alert-relay.v1` owns a distinct consumer offset. Delivery is at-least-once; failed notifications retry and can dead-letter without changing the canonical stock event, and a crash before acknowledgement may duplicate an event ID.
- **Required alert heartbeat:** when at least one SKU is enabled, status must degrade if `spotter.alert-relay.v1` is missing or its persisted heartbeat is older than one minute. A dead letter degrades status for 15 minutes and remains visible historically afterward.
- **Required process heartbeats:** tracker and alert relay runs update persisted heartbeats every 15 seconds. When at least one SKU is enabled, status degrades if either process never started, stopped, or has a heartbeat older than one minute. With no enabled SKUs, status remains idle but still reports process state.
- **Preserved process history:** process starts are append-only, a replacement fences an unfinished prior run, and migration rollback does not erase lifecycle evidence.
- **Replay-safe alerting:** delayed events are enriched from the latest certified observation. Events superseded by unavailable state are dropped; current available state may produce a linkless watch notification when disabled, degraded, stale, unknown-price, missing-ceiling, or above-ceiling state makes it non-actionable.
- **Typed event contract:** state and its derived event commit in the same transaction. Publishers validate the canonical schema before insert.
- **Redaction at every sink:** logs, events, alerts, errors, and audit payloads exclude secrets, cookies, response bodies, personal data, and Telegram tokens.
- **Secret files:** Telegram reads its bot token from `TELEGRAM_BOT_TOKEN_FILE` with strict bounds. Never put the raw token in environment values, argv, logs, fixtures, or committed files.
- **Render singleton topology:** each worker uses one instance, a guard disk, and the direct PostgreSQL `connectionString`. Do not use `connectionPoolString` or overlapping worker replacement.
- **Render runtime arming:** `SPOTTER_RUNTIME_ARMED` is non-secret. Exact `0` holds without starting an application binary or touching PostgreSQL or secrets; only exact `1` starts it. Missing or invalid values remain held and fail closed. Arm relay before tracker.
- **launchd runtime arming:** installation writes exact `SPOTTER_RUNTIME_ARMED=0`, persistently disables both labels, and never bootstraps them. Exact `1` plus an explicit start enables relay first, then tracker, and requires each persisted process heartbeat to become current. Stop disables first and waits for bootout completion before reporting success.
- **launchd release changes:** install upgrades and rollback refuse either registered agent, then force both labels persistently disabled before changing release state. They use an OS-backed exclusive lock, atomically swap validated release state, retain only current and previous releases, and leave agents stopped.
- **Explicit production migrations:** hold both application workers at exact `SPOTTER_RUNTIME_ARMED=0`, back up retained state, and run Goose once. The Blueprint must not define a pre-deploy migration command.
- **Stable automation mode:** operator commands keep `--json` output stable and use nonzero exits for degraded or blocked states.

## Safeguards

These changes require explicit approval in the current user message:

- Adding a new retailer or live signal source.
- Increasing a retailer request rate or reducing backoff floors.
- Enabling a real external alert destination or sending a live test message.
- Applying the Render Blueprint or creating, changing, or deleting paid hosted resources.
- Running destructive migrations or removing retained operational history.
- Changing product-link policy to expose a link for stale, degraded, unknown-price, or above-ceiling state.
- Adding any account, cart, form-fill, CAPTCHA, queue, payment, checkout, or order-submission behavior.
- Adding proxy rotation, stealth, fingerprint spoofing, challenge evasion, or alternate-path access behavior.

## Operator Rules

- Treat external retailer data as untrusted and validate it at the adapter boundary.
- Use the CLI for SKU mutation. Do not replace audited commands with ad hoc SQL in operator documentation.
- Check `spotter-cli status` before acting on a handoff.
- A product alert is informational until its price and freshness guards mark it actionable.
- The operator clicks the official link or explicitly runs `handoff --open`, then completes the retailer workflow manually.
- Quiet hours may mute loud local notifications, but durable alert state and health reporting continue.

## Real Canaries

Use disposable local state and read-only retailer calls:

```sh
POKEMONCENTER_US_SKU=<sku> go run ./scripts/canaries/tracker-pokemoncenter-us
go run ./scripts/canaries/tracker-target
```

The Pokemon Center canary may return a typed challenge failure from networks the retailer blocks. That is a valid fail-closed result, not proof that the product is out of stock.

For Telegram changes, use a dedicated operator-owned test chat and send one controlled message after offline tests pass. Never expose the token or chat ID in command output or evidence.

## Deployment And Push Policy

Spotter ships a checked-in Docker image definition, intended Render Blueprint, and hardened macOS user LaunchAgents. Repository state does not imply that Render was applied or that any live service exists. The launchd path is limited to the operator's active GUI login and pauses during system sleep. `make dev` remains a foreground development supervisor.

Use a topic branch and pull request for normal repository changes. The operator pushes and merges. Never force-push or bypass hooks.
