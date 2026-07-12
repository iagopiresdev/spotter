# Spotter Operator Runbook

This runbook covers the implemented Pokemon Center-first monitor, durable alerts, safe SKU lifecycle, status inspection, and manual official-link handoff. It does not describe planned purchase automation because Spotter has none.

## Safety Boundary

Spotter may monitor an allowlisted SKU, compare its observed price with a configured ceiling, notify the operator, and open a validated official product page after an explicit `handoff --open` command.

Spotter does not interact with that page. The operator manually handles every retailer queue, CAPTCHA, waiting room, login, cart change, quantity selection, form, checkout step, payment step, and order submission in the normal visible browser.

If monitoring encounters a challenge, it backs off and records degraded health. Do not use alternate endpoints, browser fingerprint changes, proxy evasion, or automated challenge solving to continue.

## Initial Setup

Prerequisites:

- Go 1.26.4
- Node.js 22 or newer
- PostgreSQL 17
- `make`

Create and configure the local database:

```sh
createdb spotter_dev
cp .env.example .env
make setup
make migrate
make verify
```

`make verify` is the complete retailer-offline gate. It validates Go and TypeScript, checks generated event contracts and migrations, runs disposable-Postgres tests, exercises relay delivery and persisted process lifecycle behavior, and cleans up.

Make targets load `.env`. Direct `go run` commands do not, so load it once in each operator shell:

```sh
set -a
. ./.env
set +a
```

Every database-backed CLI command requires an explicit `DATABASE_URL`. Status, digest, SKU operations, and handoff never guess a default database when that variable is absent.

## Configuration

Required for normal local operation:

```dotenv
DATABASE_URL=postgres:///spotter_dev?host=/tmp
SPOTTER_ACTOR=local-operator
SPOTTER_ALERT_DRIVER=stdout
```

Pokemon Center needs no account credentials. `POKEMONCENTER_US_USER_AGENT` is an optional override.

Target SKUs require `TARGET_REDSKY_KEY`. `TARGET_STORE_ID` defaults to `2069`, and `TARGET_USER_AGENT` is optional. If the key is absent, enabled Target SKUs become degraded with `retailer_configuration_missing`; Pokemon Center continues running.

### Telegram

Set:

```dotenv
SPOTTER_ALERT_DRIVER=telegram
TELEGRAM_BOT_TOKEN_FILE=/absolute/private/path/to/telegram-bot-token
TELEGRAM_CHAT_ID=your-private-chat-id
```

Create the token file outside the repository with mode `0600`. Put only the bot token in that file, with optional surrounding whitespace. Do not place the token itself in `.env`, shell history, command arguments, logs, screenshots, or test fixtures.

The relay rejects a missing, empty, oversized, or unreadable token file. Use a dedicated operator-owned test chat for a controlled live verification.

## Start The Runtime

Start the tracker and alert relay under one foreground supervisor:

```sh
make dev
```

Run only the alert relay when the tracker is managed separately:

```sh
make alerts
```

The alert driver defaults to stdout. `make dev` supervises both required processes and stops the remaining child if either exits. `make dev` and `make alerts` are foreground development processes. They do not install launchd services or promise automatic restart after logout, crash, or reboot.

For restart-managed operation after macOS GUI login, follow [macOS launchd deployment](./deployment/launchd.md). The user agents persist enable and disable state, start the relay before the tracker, and wait for current persisted process health. They do not run before login, while logged out, or during sleep.

Use `Ctrl-C` for normal shutdown. The tracker preserves monitor state, the alert relay preserves its durable consumer offset, and both processes attempt to record a stable clean stop in Postgres.

## Add A SKU

Use the CLI, not ad hoc SQL:

```sh
go run ./cmd/spotter-cli sku add \
  --retailer pokemoncenter_us \
  --sku 10-10377-109 \
  --label "Pokemon Center product" \
  --max-price 59.99
```

The command:

- Validates the retailer and SKU format.
- Requires a nonempty label and positive maximum price.
- Upserts the exact `(retailer, external_sku)` identity.
- Enables monitoring and forces `auto_checkout = false`.
- Writes a redacted `sku.upsert` audit event.

The running tracker reconciles allowlist changes every five seconds.

## List, Disable, Or Enable

```sh
go run ./cmd/spotter-cli sku list
go run ./cmd/spotter-cli sku list --retailer pokemoncenter_us --json

go run ./cmd/spotter-cli sku disable \
  --retailer pokemoncenter_us \
  --sku 10-10377-109

go run ./cmd/spotter-cli sku enable \
  --retailer pokemoncenter_us \
  --sku 10-10377-109
```

Disable preserves observations, monitor state, events, and audit history. Always provide both retailer and SKU so an identifier from another retailer cannot be changed accidentally.

## Inspect Status

```sh
go run ./cmd/spotter-cli status
go run ./cmd/spotter-cli status --json
```

Top-level states:

| State | Meaning |
| --- | --- |
| `healthy` | Every enabled SKU is fresh, both required process heartbeats and the required alert consumer heartbeat are current, and no durable consumer has an active failure or dead letter from the last 15 minutes |
| `starting` | At least one enabled SKU is waiting for its first attempt and no degradation condition exists |
| `degraded` | A SKU is failing or stale; a required runtime process or alert consumer is missing or stale; or a durable consumer has an active failure or recent dead letter |
| `idle` | No SKU is enabled; process state remains visible but does not change the top-level state |

The report includes:

- Last known status and price.
- Last observation, attempt, and success times.
- Stable last failure code and consecutive failure count.
- Next poll time and trace ID.
- Staleness.
- Tracker and alert relay start counts, observed restart counts, unclean restart counts, latest start, latest heartbeat, and stable stop code.
- Process instance ID, latest unclean restart marker, stop state, and stop time in JSON output.
- Each consumer's offset, event lag, retry state, and dead-letter count.
- Whether the required `spotter.alert-relay.v1` consumer is missing or its heartbeat is older than one minute.

`status` still prints its report when degraded, then returns a nonzero exit status. Automation should parse `--json` and treat that exit as an operational alert.

Dead-letter counts remain visible for historical diagnosis. A dead letter affects top-level health for 15 minutes rather than pinning the service degraded forever; investigate the event ID and stable failure code during that window.

The tracker and alert relay update their process heartbeats every 15 seconds. With at least one enabled SKU, a required process that never started, stopped, or has not updated its heartbeat for more than one minute degrades status. The relay process heartbeat shows when the relay runtime last updated its lifecycle row. The separate `spotter.alert-relay.v1` consumer heartbeat shows when durable event consumption last advanced or polled.

An observed restart is any recorded start after the first one. It does not prove that a service manager restarted the process. An unclean restart means the new instance found the prior latest run without a recorded stop and fenced it as `process_replaced_unclean`. Correlate the new instance ID with host logs, then confirm that both process and consumer heartbeats become current. A `tracker_process_health_unavailable` or `alert_relay_process_health_unavailable` stop code means the database heartbeat failed and the runtime stopped rather than continuing without observable health.

## Understand Monitor Failures

Common stable codes:

| Code | Operator action |
| --- | --- |
| `retailer_configuration_missing` | Configure the optional retailer dependency or disable that retailer's SKU |
| `retailer_401`, `retailer_403`, `retailer_418`, `retailer_429` | Leave backoff in place; inspect retailer posture and do not bypass the response |
| `retailer_404` | Verify the public SKU and official product page |
| `retailer_5xx` | Wait for scheduled retry and confirm retailer recovery |
| `request_timeout`, `dns_failure`, `transport_failure` | Check local network and retry schedule |
| `response_io_failure`, `fetch_failed` | Inspect trace-correlated redacted logs and run the explicit canary if approved |

Raw retailer response bodies, cookies, incident details, Telegram tokens, and connection strings must not be copied into issues or shared evidence.

## Alert Behavior

The consumer `spotter.alert-relay.v1` handles:

- `stock-transition` to `in_stock`.
- `stock-transition` to `preorder`.
- Every `price-drop` event.

It ignores out-of-stock transitions and unrelated event types.

The first healthy in-stock or preorder observation after adding a SKU intentionally emits an `unknown` transition and can alert immediately. Initial out-of-stock or unknown observations remain silent.

An actionable **READY** alert includes the official product URL only when the SKU remains enabled, monitor health certifies the latest observation, current availability remains actionable, and current price is known and at or below the SKU ceiling.

A **WATCH** alert preserves visibility when current availability remains actionable but omits the link when state is disabled, degraded, stale, missing a ceiling, missing a price, or above the ceiling. Delayed events are enriched from the latest certified observation; events superseded by unavailable state are dropped so a retry or replay cannot present obsolete availability.

Delivery is at-least-once. Failures use stable codes, retry through the durable consumer, and eventually appear in `event_dead_letter`. The canonical stock event remains unchanged. A process failure after Telegram or stdout accepts a message but before the offset transaction commits can produce a duplicate with the same event ID.

The event consumer refreshes its Postgres heartbeat on each idle poll. This is independent from the alert relay process heartbeat. When any SKU is enabled, `spotter-cli status` requires both to be present and no older than one minute. Start the relay through the selected foreground or managed deployment path before relying on notifications.

## Manual Handoff

Print a guarded handoff result:

```sh
go run ./cmd/spotter-cli handoff \
  --retailer pokemoncenter_us \
  --sku 10-10377-109
```

Open the validated official page in the normal visible browser only after the same checks pass:

```sh
go run ./cmd/spotter-cli handoff \
  --retailer pokemoncenter_us \
  --sku 10-10377-109 \
  --open
```

The `--open` flag is an explicit operator action. It accepts only HTTPS URLs on `www.pokemoncenter.com` or `www.target.com`, launches the operating system's normal browser handler, and performs no page interaction.

Handoff blocks with a stable reason when state is not safe:

| Reason | Meaning |
| --- | --- |
| `sku_disabled` | Monitoring is disabled for this exact SKU |
| `monitor_not_ready` | No healthy monitor attempt is available yet |
| `monitor_degraded` | The latest poll or configuration is unhealthy |
| `monitor_observation_stale` | Latest observation is not the one certified by current monitor state |
| `observation_stale` | The last attempt is outside the freshness window |
| `no_observation` | No normalized stock observation exists |
| `not_available` | Latest status is neither in stock nor preorder |
| `price_ceiling_missing` | No safe maximum price is configured |
| `price_ceiling_invalid` | The stored maximum price is non-finite or non-positive; repair the SKU through an audited upsert |
| `price_unknown` | The latest observation has no usable price |
| `price_invalid` | The latest stored price is negative or non-finite and cannot authorize a handoff |
| `price_above_ceiling` | Observed price exceeds the configured maximum |

After the official page opens, manually handle any queue, CAPTCHA, login, cart, quantity, checkout, and payment step. Do not add scripts that take over from the handoff.

## Migrations

Before applying migrations to retained operator state:

1. Stop tracker and alert consumers.
2. Confirm `DATABASE_URL` points to the intended database.
3. Take a backup.
4. Run `SPOTTER_SKIP_DOTENV=1 make migrate-status`.
5. Run `SPOTTER_SKIP_DOTENV=1 make migrate`.
6. Restart processes and inspect `spotter-cli status`.

Do not run `make migrate-down` as a routine recovery step. Operational migrations intentionally preserve state on down paths, and destructive rollback requires explicit approval.

`SPOTTER_SKIP_DOTENV=1` prevents repository `.env` from replacing the `DATABASE_URL` confirmed in step 2. Use ordinary `make migrate` only when repository `.env` is intentionally the database source.

Migration `00003` requires a maintenance window because it validates event history and changes delivery ordering under exclusive locks. Follow its in-file notes before applying it to a database that already contains retained events.

## Live Canaries

Pokemon Center, one explicit SKU:

```sh
POKEMONCENTER_US_SKU=<sku> \
  go run ./scripts/canaries/tracker-pokemoncenter-us
```

Target, configured allowlist:

```sh
go run ./scripts/canaries/tracker-target
```

Canaries are read-only and operator-invoked. A typed Pokemon Center challenge failure is a valid fail-closed result. It is not an out-of-stock result and does not justify challenge bypass.

## Retention And Recovery

The intended observation-retention window is 30 days, but automated pruning is not implemented. Monitor database growth manually and do not claim enforced expiry until a tested retention command lands.

The [production setup guide](./production-setup.md) documents manual logical backup, validation, and restore drills plus provider recovery. The repository includes a [macOS launchd service manager](./deployment/launchd.md), but automated logical backups, automated restore drills, and retention automation remain roadmap work.
