# Pokemon Center US Posture

Posture updated: 2026-07-11

Monitoring mode: primary, explicit SKU allowlist

Handoff mode: operator-invoked official product page in the normal visible browser

Offline contract tests: implemented; redacted live replay fixture: pending

## Sources

- [Pokemon Center Terms of Use](https://www.pokemoncenter.com/terms-of-use), reviewed 2026-07-10.
- [Pokemon Center robots.txt](https://www.pokemoncenter.com/robots.txt), retrieved 2026-07-10.
- [Pokemon Center Virtual Queue](https://support.pokemoncenter.com/hc/en-us/articles/37286495522452-Pok%C3%A9mon-Center-Virtual-Queue), reviewed 2026-07-10.
- [How do I find my SKU number?](https://support.pokemoncenter.com/hc/en-us/articles/4413522151700-How-do-I-find-my-SKU-number), reviewed 2026-07-10.
- Pokemon Center storefront public catalog contract, inspected 2026-07-10. Build-specific asset names are not treated as stable URLs.

## Monitored Interface

The storefront opens a public `CATALOG_BROWSER` session and reads an allowlisted product from `/tpci-ecommweb-api/product/<SKU>`. Spotter uses that catalog path with the same locale and scope headers as the storefront. It keeps public session cookies in memory and sends no retailer account credentials or synthesized authorization token.

The reviewed `robots.txt` disallows lower-level availability, item, price, resource API, cart, account, and checkout paths. Spotter does not call those paths. The public catalog path not being listed as disallowed is not evidence of authorization or approval.

## Request Floor

- Poll only enabled Pokemon Center SKUs in `sku_allowlist`.
- Serialize all Pokemon Center catalog requests through one retailer-wide gate.
- Leave at least 30 seconds between requests across all SKUs and public sessions.
- Honor longer server `Retry-After` instructions.
- Use exponential retailer-wide challenge backoff up to 15 minutes.
- Adding SKUs must not multiply aggregate Pokemon Center request rate.

## Fail-Closed Rules

- Verify the exact requested variant. A sibling SKU cannot supply status or price.
- Treat missing fields, unknown availability, HTML, incident payloads, SKU mismatches, and malformed JSON as unknown or failed observations.
- Never convert a challenge or parser failure into out of stock.
- Persist stable health codes and redacted trace IDs, not response bodies, cookies, or incident details.
- Keep public-session cookies in memory only.

## Official-Link Handoff

The only handoff URL is the validated HTTPS form:

```text
https://www.pokemoncenter.com/product/<SKU>/
```

Spotter may print that URL or open it after the operator explicitly runs `spotter-cli handoff --open` and health, freshness, availability, and price-ceiling checks pass.

Once the page opens, Spotter performs no browser interaction. The operator manually handles any virtual queue, CAPTCHA, sign-in, cart, quantity, checkout, payment, and order-submission step. Spotter does not refresh around a queue, find alternate paths, solve a challenge, or bypass displayed purchase limits.

## Current Limitation

The adapter and parser are implemented, but catalog reachability depends on the operator's network. Direct probes from the development network received a challenge response on 2026-07-10.

A `403` or detected challenge causes shared backoff and degraded monitor health. It does not produce an actionable link. The operator may open the normal product page manually, but monitoring does not attempt to change identity, transport fingerprint, or network path to evade the response.

## Reconsideration Trigger

Re-review this posture if Pokemon Center changes the public catalog contract, official product URL form, robots guidance, terms, virtual queue behavior, availability vocabulary, or request controls.
