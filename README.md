# Spotter

High-throughput retail-drop tracking + resilient checkout automation service.

Polyglot by design: Go for the tracker mesh, TypeScript for browser-driven checkout + signals, Python for vision/CV assistance, Postgres for state and failure taxonomy.

## What this is

A permanent-fix agent-reliability engine for scraping, form-filling, and adversarial web navigation against retailer sites (Target, Walmart, Amazon, Best Buy, GameStop, Sam's Club, Pokémon Center, plus JP: Pokémon Center JP, Rakuten, Yodobashi).

Three responsibilities:

1. **Track** — poll retailer surfaces (JSON APIs, HTML, GraphQL) at high fan-out with proxy rotation and per-retailer affinity. Emit stock/price transitions to the event bus.
2. **Act** — take a transition event plus a profile plus a proxy and land the order. Playwright/Stagehand at captcha walls, stealth HTTP everywhere else.
3. **Learn** — every attempt lands in Postgres with a failure bucket. Retry policy is a first-class table, not a constant. Session stalls get diagnosed, classified, and permanently patched.

## Non-goals

- Reselling tooling (eBay/TCGplayer listing automation). Separate concern.
- Front-end. Zero UI code. All operator surfaces are CLI or Telegram.
- Free-tier proxy support. ISP/residential only.

## Layout

```
cmd/                    # Go entrypoints (spotter-tracker, spotter-cli)
internal/               # Go internal packages (private, non-importable)
  tracker/              # Per-retailer pollers, one goroutine per SKU×retailer
  eventbus/             # NATS/Postgres LISTEN bridge to TS workers
  proxy/                # Pool + affinity rotation
  store/                # Postgres access layer (sqlc-generated)
pkg/                    # Go public packages (event schemas mirroring TS Zod)
ts/                     # TypeScript workspace
  checkout/             # Per-retailer Playwright/Stagehand workers
  signals/              # Twitter/Discord/Reddit ingestors
  profiles/             # Encrypted profile store (column-level AES-256-GCM)
  events/               # Zod schemas — source of truth, generates Go structs
py/                     # Python workspace (vision, captcha assist, CV)
migrations/             # Postgres schema migrations (goose)
config/                 # SKUs, signals, limits, proxies
scripts/canaries/       # Real-world probes, read-only by default
docs/                   # Architecture + retailer notes + anti-bot research
tests/                  # Cross-language integration tests
```

## Quick start

```sh
# One-time
brew install go postgresql@17
brew services start postgresql@17
createdb spotter_dev
make setup

# Dev
make dev            # tracker + event-bus bridge + TS checkout workers
make verify         # go test ./... + bun run verify + pytest
```

## License

Private.
