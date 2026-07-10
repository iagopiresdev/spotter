# Target US Posture

Status reviewed: 2026-07-09

Project monitoring mode: enabled with bounded rates and operator configuration

Operator checkout policy: enabled despite documented terms risk, not yet implemented

Offline fixture and replay mode: enabled

## Sources

- [Target Terms & Conditions](https://www.target.com/c/terms-conditions/-/N-4sr7l), last updated 2026-04-15.
- [Target robots.txt](https://www.target.com/robots.txt), retrieved 2026-07-09.

## Findings

Target's current terms treat crawler, robot, browser-automation, and data-extraction activity as use of the site. They restrict automated navigation to Target-provided search, ordinary public browsers, or an agent approved by both the user and Target. The terms separately prohibit unapproved buying agents, scraping and systematic product-data collection, and commercial exploitation of site access. Target also reserves the right to limit quantities and prohibit purchases by resellers.

The current `robots.txt` disallows checkout, `/co-`, cart, and account paths. Its product-page sitemaps do not override the broader terms.

Spotter has no evidence that it is an approved Target Agentic Commerce Agent and has no written Target authorization for automated monitoring or checkout. The operator accepts the resulting account, cancellation, and contractual risk for this internal noncommercial project. This file must not be presented as evidence of Target approval.

## Operational Boundaries

- Use only operator-owned accounts, addresses, and payment methods.
- Enforce Target's item quantity limits and Spotter's stricter per-drop caps.
- Keep aggregate traffic bounded, honor `Retry-After`, and stop on sustained error or ban signals.
- Never use concurrency intended to degrade Target availability or crowd out normal site operation.
- Never claim Target approval or expose the bot as a service to third parties.
- Keep live checkout behind the allowlist, spend ceilings, global kill switch, idempotency key, and explicit operator arming.
- Store only the minimum product observations needed for transition detection and expire them within 30 days.

## Reconsideration Trigger

Re-review this posture if Target approves Spotter as an Agentic Commerce Agent, provides an official automation API, materially changes its terms, or changes the paths and controls used by the integration.
