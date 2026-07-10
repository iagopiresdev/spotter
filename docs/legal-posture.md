# Legal & Responsible-Use Posture

This document is required reading before contributing. It records the operator's boundaries for automation that retailers may detect, block, or reject.

## What Spotter is and is not

Spotter is a **single-operator retail scalping bot** for acquiring scarce Pokemon products at MSRP. In this project, scalping means fast automated acquisition for the owner's personal collection and use, not resale. It uses only consumer accounts and payment methods owned by the project owner. It automates a workflow the operator would otherwise perform manually: watching a bounded set of product pages, opening the site when a product returns to stock, and completing checkout within configured quantity and price limits. It is not used for bot sales, managed purchasing, or commercial product-data collection.

"Internal only" describes the bot's operation and source code: it is not exposed as a product or service. Separately prepared, redacted architecture notes may still be published without exposing operational techniques or personal data.

Spotter is **not**:

- A service offered to third parties. There is no multi-tenant surface.
- A denial-of-service tool. Poll rate is bounded per retailer and adapts to server signal (see `retailers.rate_limit_hint` in Postgres).
- A price-scraping data product. Observations exist to detect the operator-relevant transitions (in-stock, price change) and are retained for at most 30 days.

## Rules of engagement (per-target)

Every retailer target has a written posture in `docs/retailers/<name>.md` covering:

1. **Terms-of-Service reading** as of a dated snapshot. Restrictions, account-ban risk, and cancellation risk are documented for operator awareness. They do not by themselves veto an internal personal-use implementation.
2. **`robots.txt` review** for monitor and checkout paths. Disallowed paths are documented and traffic is minimized, but `robots.txt` is treated as crawler guidance rather than an authorization boundary.
3. **Rate ceiling** configured per retailer, with bounded aggregate concurrency, `Retry-After` handling, and automatic stops on sustained error or ban signals.
4. **Account ownership:** checkout uses only the operator's own accounts and payment methods. No account rental, no synthetic accounts, no shared credentials.

## What we will not do

These are hard invariants, enforced at code level where possible and by review where not:

- **No self-bot on Discord.** All Discord ingestion uses a bot account in servers that have opted into bot presence, or public JSON endpoints. User-account automation is off the table because it violates Discord ToS regardless of intent.
- **No credential stuffing or unauthorized account access.** The profile store contains only accounts owned by the operator and demonstrably tied to the operator's identity.
- **No purchase without allowlist.** A SKU must exist in `sku_allowlist` with `auto_checkout = true` before a checkout worker will submit. New allowlist entries require explicit operator approval (see AGENTS.md safeguards).
- **No PII beyond the operator.** No third-party data enters the profile store, ever.
- **No captcha-farm reselling.** Solvers are called for our own checkout attempts. We do not resell solves or expose the solver interface externally.
- **No CVV persistence.** CVVs are entered by the operator per-attempt via a short-lived TTY prompt, streamed into the browser context, and never written to disk. Payment tokenization (Stripe Elements-style flows where the retailer supports it) is preferred.

## Redaction contract

Every future sink that can carry operator data must apply a redaction layer that strips account credentials, session cookies, CVVs, full PANs, TOTP seeds, proxy credentials, shipping-address street lines, and personal email addresses. The current repository contains the redaction rules schema but not runtime application or a complete payload test suite. Checkout cannot be considered ready until that gap is closed.

## Planned LLM boundary

When advisory classification is implemented, an LLM may be called for suggestions on `unclassified` failure signatures only and only after redaction. Its output may not modify state or trigger retry policy. Human promotion and the daily digest are also planned; neither workflow is implemented yet.

## When we disagree with a target

Retailer defenses may be handled only within the remaining hard boundaries: operator-owned accounts, no credential attacks, no purchase-limit bypass, no service degradation, and no third-party data. Terms conflicts are recorded as account and cancellation risk rather than described as retailer approval.

## Portfolio publication

Public artifacts (resume-linked notes, conference-talk-shaped write-ups) are drawn from this repo only after:

1. **Manual redaction pass** by the operator.
2. **Leak scanner** run against the redacted draft using the operator's leak-check tool.
3. **Second-opinion review:** a colleague, an LLM (Codex or equivalent), or both, checking for anything the operator would not want a hiring manager, retailer counsel, or the operator's future employer to read.

Sensitive adversarial techniques stay in the private repo. Public material covers architecture, engineering judgment, and failure-taxonomy learnings, not exploits.
