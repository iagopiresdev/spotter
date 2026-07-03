# Spotter

Retail-drop tracking + resilient checkout automation.

A polyglot service. Go for the tracker mesh, Node.js/TypeScript for browser-driven checkout + signals, Python for vision/CV assistance, Postgres for durable state, event log, failure taxonomy, and evidence.

## What this is

A permanent-fix agent-reliability engine for scraping, form-filling, and adversarial web navigation. **Scope in v2: one retailer end-to-end (Target US)**; other retailers exist as monitor-only targets and only after a written posture doc lands in `docs/retailers/`.

Read [`docs/legal-posture.md`](./docs/legal-posture.md) before contributing. It is not optional.

Three responsibilities:

1. **Track** — poll retailer surfaces (JSON APIs, HTML) at bounded fan-out with proxy rotation, per-retailer affinity, TLS/HTTP/2 fingerprint parity, and rate ceilings that respect the retailer's published guidance. Emit stock/price transitions through a durable outbox.
2. **Act** — take a transition event plus a profile plus a proxy and land the order. Playwright + Stagehand at hydration-heavy checkout flows and captcha walls; stealth HTTP everywhere else. Every attempt captures a full evidence bundle (trace, HAR, DOM snapshot, screenshot, proxy history).
3. **Learn** — every attempt lands in Postgres with a bucket, an evidence bundle, a classifier version + confidence, and a remediation outcome. Retry policy is a first-class table. LLM classification is advisory-only, redacted, and human-promoted. Session stalls are replayable via `spotter-cli diagnose`.

## Non-goals

- Reselling tooling. Separate concern.
- Front-end. Zero UI code. All operator surfaces are CLI or Telegram.
- Datacenter proxies. ISP or residential only.
- Self-bot Discord ingestion, ever.

## Layout

```
cmd/                    # Go entrypoints (spotter-tracker, spotter-cli)
internal/               # Go internal packages (private, non-importable)
  tracker/              # Per-retailer pollers, one goroutine per SKU×endpoint×proxy
  eventbus/             # Durable outbox + LISTEN/NOTIFY relay + dead-letter
  triage/               # Failure classifier + retry engine
  proxy/                # Provider-agnostic pool (Webshare + Bright Data adapters)
  store/                # Postgres access layer (sqlc-generated)
pkg/                    # Go public packages (event schemas generated from Zod)
ts/                     # Node/TypeScript workspace (runtime: node + tsx)
  checkout/target/      # Target Playwright + Stagehand worker (v2 scope)
  checkout/formfill/    # Iframe, shadow DOM, hydration, form-fill accuracy
  checkout/captcha/     # 2Captcha + CapMonster drivers + vision fallback
  signals/twitter/      # Syndication poller ported from prior baseline
  signals/discord/      # Bot-account ingestion (no self-bot)
  signals/reddit/       # Public JSON API ingestion
  profiles/             # Encrypted profile store (column-level AES-256-GCM)
  events/               # Zod schemas — source of truth, generates Go structs
py/                     # Python workspace (vision, captcha assist)
migrations/             # Postgres schema migrations (goose)
config/                 # Non-sensitive config (retailer rate hints, redaction rules)
scripts/canaries/       # Real-world probes, read-only by default
docs/                   # legal-posture.md + architecture + retailer posture docs + failure-taxonomy + anti-bot case studies
tests/redaction/        # Verifies every payload passes the redaction contract
```

## Quick start

```sh
# One-time
brew install go postgresql@17 node uv
brew services start postgresql@17
createdb spotter_dev
make setup         # sqlc + goose + npm install + uv sync + generate event structs

# Dev
make dev            # tracker + event-bus relay + Node checkout workers + Python vision daemon
make verify         # go vet + go test ./... + npm run verify + pytest + goose validate + redaction tests
```

## License

Private.
