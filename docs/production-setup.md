# Spotter Production Setup

This guide takes the current private, single-operator Spotter repository from a clean Mac to a continuously running deployment. It covers the accounts, costs, credentials, commands, process topology, recovery steps, and remaining operational gaps.

Spotter monitors only explicitly enabled SKUs. Pokemon Center US is the primary monitor. Target US is optional and stays disabled unless the operator has a legitimately provisioned Redsky key that they are authorized to use.

Spotter stops at an official product link. Login, retailer queues, CAPTCHA completion, cart changes, quantity selection, address entry, payment, checkout review, and order submission are manual actions in the retailer's normal visible interface. Spotter does not need or support a CAPTCHA solver, proxy network, retailer password, payment card, or checkout automation service.

Prices in this document were checked on **2026-07-11** and are in USD before tax. Provider pricing and product limits can change, so confirm the linked primary sources before purchasing.

## Recommended Shape

The recommended hosted deployment is:

1. One paid Render background worker running `tracker`.
2. One paid Render background worker running `alert-relay`.
3. One paid Render PostgreSQL 17 primary database.
4. One 1 GB persistent disk on each worker as a deployment serialization guard.
5. Telegram alerts to a private operator chat.
6. An optional hourly Render cron job running `spotter-cli status --json`.

The two workers must each have exactly one replica. Do not enable horizontal autoscaling. The disks are not application storage. Spotter persists all state in PostgreSQL. They are attached because [Render normally starts a replacement worker before stopping the old worker](https://render.com/docs/deploys), while Spotter uses singleton database locks and rejects a concurrent replacement. A [persistent disk disables Render's zero-downtime overlap](https://render.com/docs/disks), which gives this application the required stop-before-start behavior.

The checked-in Docker and Blueprint procedure is documented in [Render deployment](./deployment/render.md). Repository configuration does not claim that the Blueprint was applied or that any live Render resource exists.

The repository also ships hardened macOS user LaunchAgents for a dedicated operator Mac. They restart processes while the user remains logged in, but they are not pre-login system daemons and monitoring pauses during sleep. See [macOS launchd deployment](./deployment/launchd.md) for the complete local service procedure. Render remains the recommended continuously available path.

## Accounts, Subscriptions, And Cost

| Item | Required | Current cost | Purpose and caveat |
| --- | --- | --- | --- |
| GitHub personal account | For the recommended host | $0 | [GitHub Free includes unlimited private repositories](https://docs.github.com/en/get-started/learning-about-github/githubs-plans). Keep the repository private and enable 2FA. |
| Render Hobby workspace | For the recommended host | $0 plus resources | One operator seat is enough. A payment method is required for paid resources. |
| Two Render Starter background workers | Yes on Render | $14/month total | Two workers at $7/month each. Render's Free deployment docs exclude background workers from the Free instance type, so budget for Starter. See [Render pricing](https://render.com/pricing) and [free instance limits](https://render.com/docs/free). |
| Render PostgreSQL Basic-256mb | Yes on Render | $6/month | Lowest paid database compute tier. It has less headroom than Basic-1gb. |
| Render PostgreSQL storage | Yes on Render | $0.30/month for 1 GB | Storage is billed separately at $0.30/GB/month and cannot be reduced in place. See [flexible Postgres plans](https://render.com/docs/postgresql-refresh). |
| Two 1 GB Render worker disks | Recommended on Render | $0.50/month total | $0.25/GB/month per worker. If the dashboard requires a different minimum, multiply its configured GB by $0.25 for each worker. These disks serialize deploys; Spotter does not store data on them. |
| Render hourly health cron | Optional | $1/month minimum | Cron is $0.00016/minute on Starter with a $1/month minimum and includes failure notifications. |
| Telegram account and bot | Recommended | $0 | The [Telegram Bot Platform is free](https://core.telegram.org/bots). Use one private operator chat. |
| Pokemon Center account | Not needed for monitoring | $0 | Spotter accepts no Pokemon Center account credential. An account can be used manually after handoff, but it is outside Spotter. |
| Target Redsky access | Optional | No public price or signup | Target describes Redsky as an [internal web and app client platform](https://tech.target.com/blog/empowering-clients-api). Enable Target only with a key legitimately provisioned to you and authorized for this use. Do not copy a key from a browser session or buy one from a third party. |
| Homebrew, Go, Node.js, PostgreSQL | Required on the operator Mac | $0 | PostgreSQL uses the [PostgreSQL License](https://www.postgresql.org/about/licence/). Homebrew documents its supported install path in the [Homebrew installation guide](https://docs.brew.sh/Installation). |
| macOS launchd service | Optional Render alternative | $0 incremental software cost | The operator supplies and maintains the Mac, power, internet, and PostgreSQL availability. It does not run while logged out or asleep. |

The minimum recommended Render total is **$20.80/month**:

```text
2 Starter workers       $14.00
Basic-256mb Postgres      $6.00
1 GB Postgres storage     $0.30
2 x 1 GB worker disks     $0.50
                         ------
Total                    $20.80/month
```

Using Basic-1gb database compute at its current $19/month price raises the total to **$33.80/month**. The optional health cron raises either total by at least $1/month. The Hobby workspace includes 5 GB of outbound bandwidth, then Render currently charges $0.15/GB. Taxes, extra storage, bandwidth, build usage, and future price changes are not included.

Do not use a free Render database for retained production state. [Free databases expire after 30 days and have no backups](https://render.com/docs/free).

## Items You Do Not Need

| Item | Cost to budget | Why it is not needed |
| --- | --- | --- |
| Domain, DNS, or TLS certificate | $0 | Both workers and the optional cron are headless. Spotter exposes no web endpoint. |
| Web server or public dashboard | $0 | Operator access is through Telegram and `spotter-cli`. |
| Proxy, VPN, rotating IP, or residential network | $0 | Spotter uses direct transport and does not implement identity or network evasion. |
| CAPTCHA solving subscription | $0 | A monitor challenge degrades health and lengthens backoff. A browser challenge is completed manually. |
| Browser automation subscription | $0 | Handoff opens a normal browser only after an explicit local command and does not control it. |
| Retailer credential service | $0 | The runtime stores no retailer password, session, shipping address, or payment data. |
| Redis or hosted queue | $0 | PostgreSQL stores the event log, consumer offsets, retries, and dead letters. |
| Payment processor account | $0 | Spotter never submits an order or processes a payment. |

Some legacy database table names refer to proxies, CAPTCHAs, attempts, profiles, and orders. The current runtime has no executable path that uses those tables for acquisition. Do not populate them.

## PostgreSQL Requirements

Use PostgreSQL **17** on one writable primary. Both workers and every operator command must point to the same database.

`DATABASE_URL` must be a direct, session-preserving PostgreSQL connection:

- Use port `5432`.
- On Render, use the **internal direct URL** for Render workers in the same account and region.
- Use the external direct URL only from the operator Mac, restricted to the operator's current IP.
- Do not use a PgBouncer transaction-pool URL on port `6432`.
- Do not route either process to a read replica.

The relay owns a native PostgreSQL session for `LISTEN` and a session advisory lock. The tracker owns a different session advisory lock for its whole lifetime. PostgreSQL documents that [`LISTEN` registration belongs to a session](https://www.postgresql.org/docs/17/sql-listen.html) and that [session advisory locks last until release or session end](https://www.postgresql.org/docs/17/explicit-locking.html). Render's [transaction pooling limitations](https://render.com/docs/postgresql-connection-pooling) make a port `6432` pool incompatible with both requirements.

PostgreSQL notifications reduce alert latency, but the durable event log remains authoritative. This does not make transaction pooling safe for Spotter because singleton ownership still depends on session identity.

## Configuration Inventory

Local `.env` and `.env.production` files are ignored by Git. The installed launchd `runtime.env` also remains outside the checkout. Give each file mode `0600`, and keep the Telegram token in its separate token file rather than any environment file. Render environment values belong in the dashboard, not in the repository. Never paste a connection URL, Target key, Telegram token, or deploy hook into an issue, log, screenshot, README, or command argument.

### Runtime Variables

| Variable | Process | Required | Meaning |
| --- | --- | --- | --- |
| `DATABASE_URL` | Tracker, relay, CLI, cron | Yes | Direct PostgreSQL 17 connection string for the shared writable primary. |
| `POKEMONCENTER_US_USER_AGENT` | Tracker | No | Overrides the built-in Pokemon Center request user agent. Leave unset unless a reviewed posture change requires it. |
| `TARGET_REDSKY_KEY` | Tracker | Only for enabled Target SKUs | Authorized Target Redsky request key. Treat as a secret. |
| `TARGET_STORE_ID` | Tracker | No | Target store context. Defaults to `2069`. Set the intended local store before enabling Target. |
| `TARGET_USER_AGENT` | Tracker | No | Overrides the built-in Target request user agent. |
| `SPOTTER_ALERT_DRIVER` | Relay | No | `stdout` by default. Set `telegram` for unattended operator alerts. |
| `TELEGRAM_BOT_TOKEN_FILE` | Relay | For Telegram | Absolute path to the private local file or prepared runtime copy consumed by the relay binary; no group or other permission bits. |
| `TELEGRAM_CHAT_ID` | Relay | For Telegram | Nonzero numeric destination chat ID. Treat it as private operator metadata. |
| `SPOTTER_ACTOR` | CLI | For SKU mutations | Redacted operator label written to `audit_log`. Example: `primary-operator`. |
| `SPOTTER_RUNTIME_ARMED` | Render and launchd service control | Yes for managed processes | Non-secret exact-value gate. Only exact `1` permits application startup. Installation and migration maintenance use exact `0`. |

### Canary And Contributor Variables

| Variable | Scope | Meaning |
| --- | --- | --- |
| `POKEMONCENTER_US_SKU` | Pokemon Center canary | One explicit public SKU to probe. The canary can instead use an allowlisted SKU from the database. |
| `SPOTTER_LEAK_SCANNER` | Contributor hook | Path to the operator's external leak scanner. Not used by production processes. |
| `SPOTTER_RULES_SRC` | Contributor setup | Path to the operator's external rules source. Not used by production processes. |
| `SPOTTER_SKIP_DOTENV` | Explicit database maintenance | Exact `1` prevents Make targets from sourcing repository `.env`; export the intended database configuration first. |
| `SHUTDOWN_TIMEOUT_S` | Local `make dev` only | Positive shutdown timeout for the foreground development supervisor. |
| `SPOTTER_TRACKER_CMD` | Local `make dev` only | Tracker command override set by the Makefile. |
| `SPOTTER_ALERT_RELAY_CMD` | Local `make dev` only | Relay command override set by the Makefile. |
| `SPOTTER_EVENTBUS_RELAY_CMD` | Local compatibility only | Legacy relay command fallback. Do not set in production. |
| `SPOTTER_DEV_PID_FILE` | Local supervisor tests | Optional PID output used by test tooling. Do not set in production. |

Variables beginning `SPOTTER_DEV_TEST_` are internal test controls and must never be set in production. There are no supported production environment knobs for retry counts, polling below retailer floors, checkout, proxy selection, CAPTCHA solving, or browser control.

`CONNECT_TIMEOUT_S`, `BOOT_TIMEOUT_S`, `SHUTDOWN_TIMEOUT_S`, `PGHOST`, `PGPORT`, `PGUSER`, `VERIFY_DB_NAME`, `KEEP_VERIFY_DB`, and `GOOSE_BIN` control the disposable `make verify` harness. `TMPDIR` is the standard temporary-directory override. They are validation settings, not production runtime configuration.

### Secret Files

The only production secret file consumed by the relay binary is the Telegram bot token file selected by `TELEGRAM_BOT_TOKEN_FILE`. The local file or prepared runtime copy passed to the binary must:

- Be outside the repository.
- Be a regular file no larger than 4 KiB.
- Contain only the bot token, with optional surrounding whitespace.
- Be readable by the relay user.
- Have mode `0600` or stricter. Any group or other permission bit on this binary-consumed file makes relay startup fail.

Render's platform-owned source mount is a separate entrypoint input, not the file path passed to the relay binary. Render can mount `/etc/secrets/telegram-bot-token` as `root:1000` with mode `0640`; the nonroot `spotter` user has supplementary group `1000` so the entrypoint can read it. The entrypoint copies that source to `/tmp/spotter-telegram-bot-token` with mode `0600`, then passes only the private runtime copy to the relay. Do not point `TELEGRAM_BOT_TOKEN_FILE` directly at the Render source mount or relax the binary's permission check.

The PostgreSQL URL and authorized Target key are environment secrets because the current binaries accept them only through environment variables. Use Render's secret environment values and restrict dashboard access. Operator maintenance may also use a private PostgreSQL connection service file for `pg_dump`; that file is described in the backup section.

## Telegram Setup

Telegram bots cannot initiate a conversation. The operator must message the bot once before Spotter can send to the private chat. Telegram's [bot introduction](https://core.telegram.org/bots) and [BotFather guide](https://core.telegram.org/bots/features#botfather) describe this behavior and token management.

### Create The Bot

1. Open the verified `@BotFather` account in Telegram.
2. Send `/newbot`.
3. Choose a descriptive name and a unique username ending in `bot`.
4. Save the returned token directly into the private file described below.
5. Open the new bot's private chat and send `/start`.

On the operator Mac, create the file without echoing the token:

```sh
install -d -m 700 "$HOME/.config/spotter"
umask 077
printf 'Paste the BotFather token, then press Return: ' >&2
IFS= read -r -s token
printf '\n' >&2
printf '%s\n' "$token" > "$HOME/.config/spotter/telegram-bot-token"
unset token
chmod 600 "$HOME/.config/spotter/telegram-bot-token"
```

Do not test the token with a URL pasted into a browser. Telegram requires the token in the API path, and browser history or screenshots can expose it.

### Find The Private Chat ID

After sending `/start`, run this temporary Node.js helper. It reads the token from the file, rejects redirects, prints only chat type and chat ID, and does not put the token in argv:

```sh
TELEGRAM_BOT_TOKEN_FILE="$HOME/.config/spotter/telegram-bot-token" \
  node --input-type=module <<'NODE'
import fs from "node:fs";

const token = fs.readFileSync(process.env.TELEGRAM_BOT_TOKEN_FILE, "utf8").trim();
const response = await fetch(`https://api.telegram.org/bot${token}/getUpdates`, {
  redirect: "error",
  signal: AbortSignal.timeout(15000),
});
if (!response.ok) throw new Error(`Telegram returned HTTP ${response.status}`);
const body = await response.json();
if (!body.ok || !Array.isArray(body.result)) throw new Error("invalid Telegram response");

const chats = new Map();
for (const update of body.result) {
  const message = update.message ?? update.edited_message ?? update.channel_post ??
    update.edited_channel_post ?? update.callback_query?.message;
  const chat = message?.chat ?? update.my_chat_member?.chat ?? update.chat_member?.chat;
  if (chat?.id) chats.set(String(chat.id), chat.type ?? "unknown");
}
for (const [id, type] of chats) console.log(`${type}\t${id}`);
NODE
```

Use the `private` chat ID as `TELEGRAM_CHAT_ID`. If nothing prints, send another message to the bot and run the helper again. The Bot API [`getUpdates` method](https://core.telegram.org/bots/api#getupdates) returns the update objects used here.

### Configure Local Telegram Delivery

Set these values in `.env`:

```dotenv
SPOTTER_ALERT_DRIVER=telegram
TELEGRAM_BOT_TOKEN_FILE=/Users/your-user/.config/spotter/telegram-bot-token
TELEGRAM_CHAT_ID=123456789
```

Do not use `~` in the file path because applications do not perform shell expansion.

### Configure Render Telegram Delivery

The Blueprint configures the Telegram driver and runtime token path and prompts for the numeric chat ID. It also prompts for a non-secret `SPOTTER_RUNTIME_ARMED` value on each worker; enter exact `0` during initial creation. The token file content cannot live in the Blueprint and must be uploaded manually. Follow the staged secret, migration, arming, and permission procedure in [Render deployment](./deployment/render.md#first-launch). Render documents runtime files under `/etc/secrets/<filename>` in [Environment Variables and Secrets](https://render.com/docs/configure-environment-variables).

### Rotate A Telegram Token

1. Stop the local relay. On Render, set the relay's `SPOTTER_RUNTIME_ARMED` value to exact `0` and confirm that it enters the hold state. The tracker can continue because events remain durable in PostgreSQL.
2. In `@BotFather`, send `/token`, select the bot, and generate a replacement. Telegram documents that this revokes the old token.
3. Replace the local private file or the Render secret file without logging the value.
4. Confirm local mode `0600` when applicable.
5. Start the local relay. On Render, set its arming value to exact `1` and deploy that change.
6. Run `spotter-cli status` and confirm a fresh relay heartbeat with no consumer failure.
7. Perform a controlled live notification only when the operator is present and expects it.

## Local Mac Setup

### Install Prerequisites

```sh
brew install go node postgresql@17
export PATH="$(brew --prefix postgresql@17)/bin:$PATH"
brew services start postgresql@17
createdb spotter_dev
```

Install and start Docker Desktop, or start another compatible Docker daemon, before running `make verify`.

Confirm versions:

```sh
go version
node --version
"$(brew --prefix postgresql@17)/bin/postgres" --version
docker version
```

Spotter requires Go 1.26.4, Node.js 22 or newer, PostgreSQL 17, and Docker CLI access to a running compatible daemon.

### Clone, Configure, Verify, And Build

```sh
git clone <private-repository-url> spotter
cd spotter
cp .env.example .env
chmod 600 .env
make setup
make migrate
make verify
mkdir -p bin
go build -trimpath -o bin/tracker ./cmd/tracker
go build -trimpath -o bin/alert-relay ./cmd/alert-relay
go build -trimpath -o bin/spotter-cli ./cmd/spotter-cli
```

`make verify` is the single retailer-offline gate. It validates Go and TypeScript, generated event contracts, migrations, disposable PostgreSQL behavior, event delivery, and tracker lifecycle. It also parses `render.yaml` against the repository's compact pinned snapshot of Render's official JSON schema, enforces deployment policy, and builds and exercises the actual `linux/amd64` image. It requires the running Docker daemon but does not contact Render. Run live canaries separately.

### Run Locally

Use `make dev` for attended development. Use the hardened [macOS launchd deployment](./deployment/launchd.md) for restart-managed operation after GUI login. The launchd installer creates a disabled, unarmed versioned release and requires an explicit configuration review and start. It does not run before login, while logged out, or during sleep.

## Build And Database Commands

### Local Database

The Makefile loads `.env` automatically:

```sh
make migrate-status
make migrate
```

Do not use `make migrate-down` as routine recovery. Several operational migrations intentionally preserve state on their down path, and early down migrations are destructive.

### Hosted Database From The Operator Mac

Keep the Render external direct URL in ignored `.env.production`, restrict external access to the operator's current public IP, and load it into the shell:

```sh
set -a
. ./.env.production
set +a
GOOSE="$(go env GOPATH)/bin/goose"
GOOSE_DRIVER=postgres GOOSE_DBSTRING="$DATABASE_URL" \
  "$GOOSE" -dir migrations status
GOOSE_DRIVER=postgres GOOSE_DBSTRING="$DATABASE_URL" \
  "$GOOSE" -dir migrations up
```

The direct Goose invocation avoids accidentally loading a separate local `.env`. Stop both production workers and take a backup before applying production migrations. Remove the temporary external database allowlist entry after operator work.

## SKU, Status, Canary, And Handoff Commands

Load the intended environment before every direct binary or `go run` invocation.

Add Pokemon Center first:

```sh
./bin/spotter-cli sku add \
  --retailer pokemoncenter_us \
  --sku 10-10377-109 \
  --label "Pokemon Center product" \
  --max-price 59.99
```

List and control SKUs:

```sh
./bin/spotter-cli sku list
./bin/spotter-cli sku list --retailer pokemoncenter_us --json
./bin/spotter-cli sku disable --retailer pokemoncenter_us --sku 10-10377-109
./bin/spotter-cli sku enable --retailer pokemoncenter_us --sku 10-10377-109
```

Inspect health:

```sh
./bin/spotter-cli status
./bin/spotter-cli status --json
```

`status` prints a report and exits nonzero when degraded. It checks SKU freshness, stable failure codes, retry state, alert consumer lag, heartbeat age, and dead letters. Wait for the first healthy poll before treating a new deployment as ready.

Run the explicit Pokemon Center live canary:

```sh
POKEMONCENTER_US_SKU=10-10377-109 \
  go run ./scripts/canaries/tracker-pokemoncenter-us
```

Run the Target canary only after an authorized key and Target allowlist are configured:

```sh
go run ./scripts/canaries/tracker-target
```

A challenge, typed `403`, or unknown response is a valid fail-closed canary result. It is not an out-of-stock result and is not permission to bypass the challenge.

Print a guarded handoff:

```sh
./bin/spotter-cli handoff \
  --retailer pokemoncenter_us \
  --sku 10-10377-109
```

Open the guarded URL on a local Mac:

```sh
./bin/spotter-cli handoff \
  --retailer pokemoncenter_us \
  --sku 10-10377-109 \
  --open
```

After the page opens, manually handle the retailer UI. Do not run `--open` in a headless host shell.

## Render Deployment

Spotter ships a digest-pinned Dockerfile and `render.yaml` for two Docker background workers and PostgreSQL 17. The Blueprint uses one replica per worker, direct private database connections, guard disks, disabled auto deploy, and a non-secret fail-closed runtime arming gate. It intentionally omits automatic migrations and secret file content.

Follow [Render deployment](./deployment/render.md) for candidate verification, immutable region and storage review, staged first launch, manual Telegram secret setup, explicit Goose migration, relay-first startup, optional cron, upgrades, rollback, and the hosted launch checklist. The guide does not claim that live resources exist.

## Headless Handoff

The Render workers have no desktop browser. `handoff --open` inside a Render shell cannot open the product on the operator's Mac or phone.

Use either of these paths:

1. Open the official URL from a Telegram **READY** alert, then complete the retailer interaction manually.
2. Run the local `spotter-cli` against the Render external direct database URL, inspect the result, and add `--open` on the Mac.

The second path requires a temporary external database allowlist entry for the operator IP. Remove that entry after the command. A public handoff API and operator dashboard do not exist and are not required for the first deployment.

## Logs And Diagnosis

The tracker emits JSON logs to stdout. The relay emits JSON operational logs to stderr and alert payloads through the selected notifier. Important fields include stable `failure_code`, consumer name, event ID, SKU identity, and trace ID. Secrets and raw retailer bodies must never appear in logs.

On Render, use each worker's Logs page and correlate tracker state with relay events by trace ID. The Hobby workspace currently retains logs for seven days according to [Render pricing](https://render.com/pricing). Export only redacted evidence when longer incident history is required.

Useful diagnosis order:

1. Run `spotter-cli status --json`.
2. Confirm both workers show one running instance.
3. Confirm both use the same direct database URL and region.
4. Inspect the latest stable failure code and next poll time.
5. Check consumer heartbeat, event lag, retry state, and dead letters.
6. Correlate trace IDs in worker logs.
7. Run an explicit live canary only when needed and while attended.

The intended observation retention window is 30 days, but pruning is not automated. Watch database storage and do not claim automatic expiry.

## Backup And Restore

All paid Render databases receive point-in-time recovery. On a Hobby workspace, the current recovery window is three days. Render also retains logical exports for a limited period. Review [Render PostgreSQL backups](https://render.com/docs/postgresql-backups) before relying on provider recovery.

Take an additional logical backup before each schema change and on a regular schedule. Create `$HOME/.config/spotter/pg_service.conf` from the discrete external connection fields on Render's database Info page:

```ini
[spotter-production]
host=<external-direct-host>
port=5432
dbname=<database-name>
user=<database-user>
password=<database-password>
sslmode=require
```

Keep that file private, then use its service name instead of placing a credential-bearing URL in argv:

```sh
chmod 600 "$HOME/.config/spotter/pg_service.conf"
install -d -m 700 "$HOME/Backups/spotter"
backup="$HOME/Backups/spotter/spotter-$(date +%F-%H%M%S).dump"
PGSERVICEFILE="$HOME/.config/spotter/pg_service.conf" \
PGSERVICE=spotter-production \
  "$(brew --prefix postgresql@17)/bin/pg_dump" \
  --format=custom \
  --file="$backup"
"$(brew --prefix postgresql@17)/bin/pg_restore" --list "$backup" >/dev/null
printf 'validated backup: %s\n' "$backup"
```

PostgreSQL documents the [`PGSERVICE` and `PGSERVICEFILE` mechanism](https://www.postgresql.org/docs/17/libpq-pgservice.html). Protect both the service file and dump as secrets. The dump contains operator labels, SKU history, chat-adjacent event data, and database metadata.

Test restores into a disposable local PostgreSQL 17 database:

```sh
dropdb --if-exists spotter_restore_test
createdb spotter_restore_test
"$(brew --prefix postgresql@17)/bin/pg_restore" \
  --exit-on-error \
  --no-owner \
  --no-privileges \
  --dbname=spotter_restore_test \
  "$backup"
DATABASE_URL=postgres:///spotter_restore_test?host=/tmp ./bin/spotter-cli status --json
```

`pg_dump` is not a substitute for provider point-in-time recovery. PostgreSQL warns that restoring a dump executes SQL chosen by the dump source, so restore only trusted Spotter backups. See the PostgreSQL 17 [`pg_dump`](https://www.postgresql.org/docs/17/app-pgdump.html) and [`pg_restore`](https://www.postgresql.org/docs/17/app-pgrestore.html) documentation.

For a real recovery, restore into a new database first, validate migrations and status, then repoint both application workers while they are held at exact `SPOTTER_RUNTIME_ARMED=0`. Do not overwrite the only live database during an untested restore.

## Hosted Upgrade, Rollback, And Launch

The exact Render procedures and checklist live in [Render deployment](./deployment/render.md#routine-deploy). Shared safety remains unchanged: verify the exact commit, validate a backup, hold both application workers at exact `SPOTTER_RUNTIME_ARMED=0` before one explicit Goose run, set relay to exact `1` and validate it before tracker, and treat application rollback separately from schema recovery.

Never configure a Render pre-deploy migration command. Do not run `make migrate-down` casually. Some down migrations preserve operational state by design, while early down migrations can remove tables.

## Known Production Gaps

The following items are not hidden by this guide:

- The repository ships Docker and Render configuration, but no checked-in file proves that a Blueprint was applied or a live resource works.
- Render secret file content, the Telegram chat ID, and both non-secret arming values remain operator-managed dashboard state.
- The worker disks are a platform-specific workaround for singleton-safe deployments. A runtime that waits for ownership during rolling replacement could remove this cost after careful design and testing.
- The launchd path is a user service in `gui/<uid>`, not a pre-login system daemon. Logout and sleep interrupt monitoring, and reboot recovery begins only after GUI login.
- launchd verification does not simulate real logout, login, full-disk-encryption pre-login, reboot, sleep, or wake transitions. Exercise those host drills before relying on a Mac deployment.
- No built-in scheduled health notifier exists. The optional Render cron is manual and is not represented in `render.yaml`.
- Observation pruning for the intended 30-day retention window is not implemented.
- Automated logical backups and automated restore drills are not implemented.
- There is no public API or operator dashboard for remote handoff.
- Target cannot be treated as available until the operator receives a legitimately provisioned and authorized key.

These gaps do not change the core acquisition boundary. Spotter is a monitor, durable notifier, and guarded official-link handoff. It never handles checkout or challenges.
