# Legal And Responsible-Use Posture

This document is required reading before contributing. It records the operator's boundaries for retailer monitoring, notifications, and manual product-page handoff.

## Purpose

Spotter helps one operator watch a bounded set of Pokemon products for personal purchase at a configured maximum price. It records stock observations, reports monitor health, sends durable restock alerts, and presents an official retailer product link after safety checks pass.

Spotter is not offered as a service, does not buy products for third parties, and does not automate resale listings or commercial product-data collection.

## Implemented Boundary

Spotter may:

- Poll explicitly allowlisted public product or catalog interfaces at a bounded retailer-wide rate.
- Persist normalized availability, observed price, monitor health, and redacted operational metadata.
- Notify the operator about in-stock, preorder, and price-drop events.
- Present an official retailer product URL when the latest monitor state is healthy, fresh, available, and at or below the configured price ceiling.

Spotter does not:

- Sign in to a retailer account.
- Open a retailer page without an operator action.
- Add an item to a cart or reserve inventory.
- Fill shipping, account, payment, or checkout forms.
- Store payment cards, addresses, passwords, sessions, or CVVs.
- Solve or outsource CAPTCHAs.
- Bypass a queue, waiting room, rate limit, challenge page, or purchase limit.
- Spoof browser fingerprints, rotate identities, or use proxy evasion to defeat retailer controls.
- Submit an order or confirm a purchase.

## Manual Retailer Handoff

An actionable alert or `spotter-cli handoff` result is only a pointer to the retailer's official product page. The operator chooses whether to click it or explicitly run `spotter-cli handoff --open`.

The `--open` flag launches only a validated HTTPS URL on a supported official retailer host through the operating system's normal visible-browser handler. It performs no page inspection or interaction.

After opening the link, every retailer interaction remains manual in the normal visible UI. This includes queue participation, CAPTCHA completion, login, cart changes, quantity selection, address entry, payment entry, checkout review, and order submission. Spotter does not inspect or control that browser session.

If the retailer presents a challenge or queue to the monitor, automated traffic backs off and monitor health becomes degraded. The software does not search for alternate paths or attempt to continue through the challenge.

## Per-Retailer Review

Every supported retailer has a dated posture file under `docs/retailers/` that records:

1. The monitored interface and its intended data boundary.
2. Terms and `robots.txt` review for operator awareness.
3. Aggregate request floors, `Retry-After` handling, and challenge backoff.
4. Official product-link construction.
5. Conditions that force monitoring to fail closed.

Terms, access rules, and retailer behavior can change. A posture file records a dated engineering decision; it is not retailer approval.

## Traffic Rules

- Only enabled retailer and SKU pairs may produce requests.
- Pokemon Center traffic is serialized behind a retailer-wide minimum interval.
- Retailer responses can lengthen backoff but cannot shorten configured safety floors.
- Unknown availability, malformed data, mismatched SKUs, HTML, incident payloads, and challenge responses never become in-stock or out-of-stock observations.
- Missing optional Target configuration degrades Target only. It must not increase traffic or stop Pokemon Center monitoring.
- A new retailer requires an explicit posture review and operator approval before code lands.

## Price And Quantity

Every CLI-created SKU requires a positive maximum acceptable USD price. Spotter compares the latest observed price with that ceiling before presenting an actionable official link.

When price is missing, the ceiling is missing, or observed price is above the ceiling, an alert may describe the event but omits the link and remains watch-only. Final price, tax, shipping, quantity, availability, and purchase-limit review remain the operator's responsibility in the retailer UI.

## Data And Secrets

The current monitor stores product identifiers, operator labels, stock status, price, timestamps, stable failure codes, trace IDs, event offsets, dead letters, and redacted audit records. It also stores non-secret process instance UUIDs, lifecycle timestamps, stable stop codes, and unclean replacement markers. Status derives observed restart counts from those append-only starts. Spotter does not need retailer account credentials or payment data.

Telegram delivery uses a bot token read from the private file named by `TELEGRAM_BOT_TOKEN_FILE`. The raw token must never appear in `.env`, argv, logs, alerts, tests, committed files, or shared evidence. Telegram requires it in the HTTPS Bot API request path, so the notifier constructs that URL only during send, disables redirects and custom transports, and does not retain a printable token-bearing endpoint. The destination chat ID is configuration, but should still be treated as private operator metadata.

The intended observation-retention window is 30 days. Automated pruning is not yet part of the implemented runtime, so the operator must not claim that expiry is enforced until a tested retention job lands.

## Audit And Publication

SKU add, enable, and disable commands write redacted `audit_log` rows. Direct SQL mutation is reserved for recovery and migration work because it bypasses the normal operator audit path.

Before sharing any artifact derived from this private repository:

1. Remove local configuration, database exports, logs, alert destinations, and operational evidence.
2. Run the repository leak scanner against the staged artifact.
3. Perform a manual review for private identifiers and live retailer details.
4. Obtain an independent second-opinion review.

Public material may describe architecture, fail-closed parsing, durable events, and operator controls. It must not contain secrets, personal data, or techniques intended to defeat retailer controls.
