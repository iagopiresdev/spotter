# Target US Posture

Posture updated: 2026-07-11

Monitoring mode: secondary, explicit SKU allowlist and operator configuration

Handoff mode: operator-invoked official product page in the normal visible browser

Offline fixture and replay tests: implemented

## Sources

- [Target Terms And Conditions](https://www.target.com/c/terms-conditions/-/N-4sr7l), last-updated date recorded as 2026-04-15 during the 2026-07-09 review.
- [Target robots.txt](https://www.target.com/robots.txt), retrieved 2026-07-09.

## Findings

The reviewed Target terms treat crawler, robot, browser-automation, and data-extraction activity as use of the site. They restrict automated navigation and unapproved buying agents, and reserve the right to limit quantities and reseller purchases.

The reviewed `robots.txt` disallows checkout, cart, account, and related paths. Product-page sitemap entries do not override the broader terms.

Spotter has no written Target authorization or evidence that it is an approved commerce agent. This posture records operator awareness and engineering boundaries. It must not be presented as Target approval.

## Monitored Interface

Spotter uses the configured read-only Redsky product response for an enabled numeric TCIN. It sends no retailer account credentials and calls no cart, account, checkout, or order endpoint.

Target monitoring is optional. Enabled Target SKUs require `TARGET_REDSKY_KEY`. When the key is missing, those SKUs are marked degraded with `retailer_configuration_missing`; Pokemon Center continues running.

## Request Floor

- Poll only enabled Target SKUs in `sku_allowlist`.
- The current floor is eight seconds per enabled SKU.
- Reject configured intervals below five seconds.
- Honor `Retry-After` and exponential failure backoff up to 15 minutes per SKU.
- Keep the Target allowlist deliberately small because a retailer-wide serialization gate is not yet implemented.
- Do not use concurrency or retries intended to degrade Target availability or crowd out normal use.

## Fail-Closed Rules

- Require a numeric TCIN and exact payload parsing.
- Preserve `preorder` and `unknown` rather than flattening new states.
- Treat HTTP errors, missing availability, malformed JSON, and size-limit violations as failed polls.
- Persist stable health codes and redacted trace IDs, not response bodies or request keys.
- Never turn a defense response into an availability observation.

## Official-Link Handoff

The only handoff URL is the validated HTTPS form:

```text
https://www.target.com/p/-/A-<TCIN>
```

Spotter may print that URL or open it after the operator explicitly runs `spotter-cli handoff --open` and health, freshness, availability, and price-ceiling checks pass.

Once the page opens, Spotter performs no browser interaction. The operator manually handles any queue, CAPTCHA, sign-in, cart, quantity, checkout, payment, and order-submission step. Spotter does not automate buying, bypass a challenge, evade a purchase limit, or use alternate paths around retailer controls.

## Data Boundary

Store only normalized observations and operational state needed for transition detection, health, alerts, and audit. The intended retention window is 30 days, but automated pruning is not implemented and must not be claimed as enforced.

## Reconsideration Trigger

Re-review this posture if Target provides an official inventory or commerce API, approves Spotter for an automation program, materially changes its terms or robots guidance, changes Redsky response contracts, changes official product URLs, or changes request controls.
