# Legal & Responsible-Use Posture

This document is required reading before contributing. It exists because "adversarial web navigation" without a stated posture reads as recklessness, and because the operator does not want to build a project that cannot be discussed openly in an interview.

## What Spotter is and is not

Spotter is a **buy-side purchase assistant** operated by, and used only by, the project owner against consumer accounts owned by the project owner. It automates a workflow the operator would otherwise perform manually: watching a small set of retailer product pages, opening the site the moment a product returns to stock, and filling in a saved shipping + payment profile before completing checkout.

Spotter is **not**:

- A resale/scalping operation targeting other buyers. Purchase caps are enforced per drop.
- A service offered to third parties. There is no multi-tenant surface.
- A denial-of-service tool. Poll rate is bounded per retailer and adapts to server signal (see `retailers.rate_limit_hint` in Postgres).
- A price-scraping data product. Observations exist to detect the operator-relevant transitions (in-stock, price change) and are retained ≤30 days.

## Rules of engagement (per-target)

Every retailer target has a written posture in `docs/retailers/<name>.md` covering:

1. **Terms-of-Service reading** as of a dated snapshot. If checkout automation is expressly prohibited, we do not build a checkout worker; the retailer stays as a monitor/alert-only target.
2. **`robots.txt` compliance** for read-only monitor endpoints. If a path is disallowed, we do not poll it; we find a public API or drop the retailer.
3. **Rate ceiling** below the retailer's published guidance where one exists; below 1 request/second per IP where it does not.
4. **Account ownership** — checkout uses only the operator's own accounts and payment methods. No account rental, no synthetic accounts, no shared credentials.

## What we will not do

These are hard invariants, enforced at code level where possible and by review where not:

- **No self-bot on Discord.** All Discord ingestion uses a bot account in servers that have opted into bot presence, or public JSON endpoints. User-account automation is off the table because it violates Discord ToS regardless of intent.
- **No credential stuffing or unauthorized account access.** The profile store contains only accounts owned by the operator and demonstrably tied to the operator's identity.
- **No purchase without allowlist.** A SKU must exist in `sku_allowlist` with `auto_checkout = true` before a checkout worker will submit. New allowlist entries require explicit operator approval (see AGENTS.md safeguards).
- **No PII beyond the operator.** No third-party data enters the profile store, ever.
- **No captcha-farm reselling.** Solvers are called for our own checkout attempts. We do not resell solves or expose the solver interface externally.
- **No CVV persistence.** CVVs are entered by the operator per-attempt via a short-lived TTY prompt, streamed into the browser context, and never written to disk. Payment tokenization (Stripe Elements-style flows where the retailer supports it) is preferred.

## Redaction contract

Every sink (logs, metrics, event payloads, database columns visible to non-privileged roles, error traces sent to any LLM) applies a redaction layer that strips: account credentials, session cookies, CVVs, full PANs (masked to last-4), TOTP seeds, proxy credentials, shipping-address street lines, and personal email addresses. Redaction is verified by a dedicated test suite (`tests/redaction/`); any new field added to a redactable payload requires a matching redaction rule and test.

## LLM boundary

An LLM is called for *classification suggestions* on `unclassified` failure signatures only, and only after redaction. Its output is advisory: it may propose a bucket + confidence, but it may not modify state, and no retry policy triggers off an LLM output alone. A human operator promotes an LLM-proposed bucket to a real one via `spotter-cli triage promote`. Signatures without a promoted bucket stay `unclassified` and appear in the daily digest until reclassified.

## When we disagree with a target

If a retailer flips a defense and we cannot bypass it within our posture, the correct answer is "we can't automate that retailer right now." Not "let's try a technique we would be uncomfortable describing to an interviewer." The `docs/anti-bot.md` case-study log records both wins and walk-aways.

## Portfolio publication

Public artifacts (resume-linked notes, conference-talk-shaped write-ups) are drawn from this repo only after:

1. **Manual redaction pass** by the operator.
2. **Leak scanner** run against the redacted draft using the operator's leak-check tool.
3. **Second-opinion review** — a colleague, an LLM (Codex or equivalent), or both, checking for anything the operator would not want a hiring manager, retailer counsel, or the operator's future employer to read.

Sensitive adversarial techniques stay in the private repo. What ships publicly is architecture, engineering judgment, and failure-taxonomy learnings — not exploits.
