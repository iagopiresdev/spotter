# Pokemon Center US Posture

Status reviewed: 2026-07-10

Project monitoring mode: primary, enabled with an explicit SKU allowlist

Operator checkout policy: not implemented

Offline mocked contract tests: enabled; captured live fixture and replay mode: pending

## Sources

- [Pokemon Center Terms of Use](https://www.pokemoncenter.com/terms-of-use), reviewed 2026-07-10.
- [Pokemon Center robots.txt](https://www.pokemoncenter.com/robots.txt), retrieved 2026-07-10.
- [Pokemon Center Virtual Queue](https://support.pokemoncenter.com/hc/en-us/articles/37286495522452-Pok%C3%A9mon-Center-Virtual-Queue), reviewed 2026-07-10.
- [How do I find my SKU number?](https://support.pokemoncenter.com/hc/en-us/articles/4413522151700-How-do-I-find-my-SKU-number), reviewed 2026-07-10.
- Pokemon Center storefront bundle public catalog contract, inspected 2026-07-10. The build-specific asset name is intentionally not treated as a stable URL.

## Findings

The current storefront opens a public `CATALOG_BROWSER` session and reads an allowlisted product from `/tpci-ecommweb-api/product/<SKU>`. Spotter uses that first-party catalog path with the same locale and scope headers as the storefront. It preserves session cookies and does not send account credentials or synthesize an authorization token.

The current `robots.txt` disallows lower-level availability, item, price, resource API, cart, account, and checkout paths. Spotter does not call those paths. The public catalog BFF is not listed as disallowed, but that is not evidence of authorization or approval.

Pokemon Center uses Imperva and a virtual queue. Direct catalog and product-page probes from the current development network were blocked on 2026-07-10. The virtual-queue guidance warns against refresh loops, alternate-link workarounds, VPN use, and exceeding displayed purchase limits. Spotter does not attempt to solve or bypass a storefront challenge or queue.

## Monitoring Boundaries

- Poll only SKUs explicitly present in `sku_allowlist`.
- Space all Pokemon Center requests by at least 30 seconds across HTTP clients and public sessions, with exponential retailer-wide backoff up to 15 minutes after defense responses.
- Serialize retailer traffic; adding SKUs does not multiply the aggregate request rate.
- Preserve cookies in memory only. Do not persist public-session or defense cookies.
- Treat missing fields, new availability states, HTML challenges, incident responses, and malformed JSON as unknown or failed observations. Never flatten them into out of stock.
- Stop treating the adapter as live-ready when the real canary cannot reach the catalog from the configured network.
- Do not call cart, account, order, checkout, price, item, availability, or resource API paths from the monitor.
- Enforce displayed purchase limits if a separate checkout worker is ever proposed.

## Current Limitation

The adapter and parser are implemented, but network access is not guaranteed. A 403 or challenge response is reported to proxy health and causes tracker backoff. No challenge-solving or browser-fingerprint work is part of this monitor.

## Reconsideration Trigger

Re-review this posture if Pokemon Center changes the public catalog contract, changes its robots guidance, publishes an official inventory API, materially changes its terms, or changes its virtual-queue behavior.
