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

The local Mac path is supported for development, canaries, and attended operation. It is not the recommended unattended path because the repository does not ship launchd service definitions.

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

Local `.env` and `.env.production` files are ignored by Git. Give either file mode `0600`, and keep the Telegram token in its separate token file rather than either environment file. Render environment values belong in the dashboard, not in the repository. Never paste a connection URL, Target key, Telegram token, or deploy hook into an issue, log, screenshot, README, or command argument.

### Runtime Variables

| Variable | Process | Required | Meaning |
| --- | --- | --- | --- |
| `DATABASE_URL` | Tracker, relay, CLI, cron | Yes | Direct PostgreSQL 17 connection string for the shared writable primary. |
| `POKEMONCENTER_US_USER_AGENT` | Tracker | No | Overrides the built-in Pokemon Center request user agent. Leave unset unless a reviewed posture change requires it. |
| `TARGET_REDSKY_KEY` | Tracker | Only for enabled Target SKUs | Authorized Target Redsky request key. Treat as a secret. |
| `TARGET_STORE_ID` | Tracker | No | Target store context. Defaults to `2069`. Set the intended local store before enabling Target. |
| `TARGET_USER_AGENT` | Tracker | No | Overrides the built-in Target request user agent. |
| `SPOTTER_ALERT_DRIVER` | Relay | No | `stdout` by default. Set `telegram` for unattended operator alerts. |
| `TELEGRAM_BOT_TOKEN_FILE` | Relay | For Telegram | Absolute path to a regular token file with no group or other permission bits. |
| `TELEGRAM_CHAT_ID` | Relay | For Telegram | Nonzero numeric destination chat ID. Treat it as private operator metadata. |
| `SPOTTER_ACTOR` | CLI | For SKU mutations | Redacted operator label written to `audit_log`. Example: `primary-operator`. |

### Canary And Contributor Variables

| Variable | Scope | Meaning |
| --- | --- | --- |
| `POKEMONCENTER_US_SKU` | Pokemon Center canary | One explicit public SKU to probe. The canary can instead use an allowlisted SKU from the database. |
| `SPOTTER_LEAK_SCANNER` | Contributor hook | Path to the operator's external leak scanner. Not used by production processes. |
| `SPOTTER_RULES_SRC` | Contributor setup | Path to the operator's external rules source. Not used by production processes. |
| `SHUTDOWN_TIMEOUT_S` | Local `make dev` only | Positive shutdown timeout for the foreground development supervisor. |
| `SPOTTER_TRACKER_CMD` | Local `make dev` only | Tracker command override set by the Makefile. |
| `SPOTTER_ALERT_RELAY_CMD` | Local `make dev` only | Relay command override set by the Makefile. |
| `SPOTTER_EVENTBUS_RELAY_CMD` | Local compatibility only | Legacy relay command fallback. Do not set in production. |
| `SPOTTER_DEV_PID_FILE` | Local supervisor tests | Optional PID output used by test tooling. Do not set in production. |

Variables beginning `SPOTTER_DEV_TEST_` are internal test controls and must never be set in production. There are no supported production environment knobs for retry counts, polling below retailer floors, checkout, proxy selection, CAPTCHA solving, or browser control.

`CONNECT_TIMEOUT_S`, `BOOT_TIMEOUT_S`, `SHUTDOWN_TIMEOUT_S`, `PGHOST`, `PGPORT`, `PGUSER`, `VERIFY_DB_NAME`, `KEEP_VERIFY_DB`, and `GOOSE_BIN` control the disposable `make verify` harness. `TMPDIR` is the standard temporary-directory override. They are validation settings, not production runtime configuration.

### Secret Files

The only production runtime secret file consumed by Spotter is the Telegram bot token file. It must:

- Be outside the repository.
- Be a regular file no larger than 4 KiB.
- Contain only the bot token, with optional surrounding whitespace.
- Be readable by the relay user.
- Have mode `0600` or stricter. Any group or other permission bit makes relay startup fail.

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

On the relay service only:

1. Add a Render secret file named `telegram-bot-token` containing only the token. Render exposes secret files under `/etc/secrets/<filename>` as documented in [Environment Variables and Secrets](https://render.com/docs/configure-environment-variables).
2. Set `TELEGRAM_BOT_TOKEN_FILE=/tmp/spotter-telegram-bot-token`.
3. Set `TELEGRAM_CHAT_ID` to the numeric private chat ID.
4. Set `SPOTTER_ALERT_DRIVER=telegram`.
5. Use the relay start command shown later. It copies the injected file to a mode `0600` ephemeral file before starting Spotter.

The copy is required because Spotter intentionally rejects token files with group or other permission bits, while hosted secret-file modes are controlled by the platform.

### Rotate A Telegram Token

1. Stop or suspend the relay. The tracker can continue because events remain durable in PostgreSQL.
2. In `@BotFather`, send `/token`, select the bot, and generate a replacement. Telegram documents that this revokes the old token.
3. Replace the local private file or the Render secret file without logging the value.
4. Confirm local mode `0600` when applicable.
5. Start or deploy the relay.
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

Confirm versions:

```sh
go version
node --version
"$(brew --prefix postgresql@17)/bin/postgres" --version
```

Spotter requires Go 1.26.4, Node.js 22 or newer, and PostgreSQL 17.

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

`make verify` is retailer-offline. It validates Go and TypeScript, generated event contracts, migrations, disposable PostgreSQL behavior, event delivery, and tracker lifecycle. Run live canaries separately.

### Run The Two Processes

For attended local operation, open two Terminal tabs and load `.env` in each. Start the relay first:

```sh
cd /absolute/path/to/spotter
set -a
. ./.env
set +a
exec ./bin/alert-relay
```

Then start the tracker:

```sh
cd /absolute/path/to/spotter
set -a
. ./.env
set +a
exec ./bin/tracker
```

`make dev` is a convenient foreground supervisor for both processes, but it is not a service manager and does not restart after logout or reboot. The repository still needs reviewed launchd definitions before a Mac can be considered an unattended production host.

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

Render [background workers run continuously without an inbound endpoint](https://render.com/docs/background-workers), which matches both Spotter processes.

### Create PostgreSQL

1. Create a Render PostgreSQL database in the region closest to both the operator and retailers.
2. Select PostgreSQL major version `17` explicitly. Render's Blueprint default can change and currently differs, so do not accept an unreviewed default. See the [Blueprint PostgreSQL version field](https://render.com/docs/blueprint-spec).
3. Select Basic-256mb for the minimum cost or Basic-1gb for more headroom.
4. Start with 1 GB storage if the dashboard permits it.
5. Keep the workers in the same Render account and region.
6. Restrict external access. Render's [connection guide](https://render.com/docs/postgresql-creating-connecting) defaults external access broadly, so replace `0.0.0.0/0` with the operator IP only when external maintenance is needed.
7. Save the internal **direct** database URL for both workers.
8. Do not enable or use the port `6432` pool URL.

Apply migrations from the operator Mac before creating or starting the workers.

### Create The Tracker Worker

Configure a paid Native Go background worker:

| Setting | Value |
| --- | --- |
| Name | `spotter-tracker` |
| Repository | Private Spotter repository |
| Branch | `main` or the reviewed production branch |
| Instance type | Starter |
| Instances | `1` |
| Auto deploy | Off |
| Build command | `mkdir -p bin && go build -trimpath -o bin/tracker ./cmd/tracker && go build -trimpath -o bin/spotter-cli ./cmd/spotter-cli` |
| Start command | `exec ./bin/tracker` |
| Persistent disk | 1 GB mounted at `/var/spotter-guard` |

Set tracker environment values:

```dotenv
DATABASE_URL=<render-internal-direct-url-on-port-5432>
POKEMONCENTER_US_USER_AGENT=
TARGET_REDSKY_KEY=
TARGET_STORE_ID=2069
TARGET_USER_AGENT=
```

Leave Target values empty until authorized access exists. Missing Target configuration must not prevent Pokemon Center monitoring.

### Create The Relay Worker

Configure a second paid Native Go background worker:

| Setting | Value |
| --- | --- |
| Name | `spotter-alert-relay` |
| Repository | Private Spotter repository |
| Branch | Same reviewed commit as tracker |
| Instance type | Starter |
| Instances | `1` |
| Auto deploy | Off |
| Build command | `mkdir -p bin && go build -trimpath -o bin/alert-relay ./cmd/alert-relay` |
| Start command | `install -m 600 /etc/secrets/telegram-bot-token /tmp/spotter-telegram-bot-token && exec ./bin/alert-relay` |
| Persistent disk | 1 GB mounted at `/var/spotter-guard` |

Set relay environment values:

```dotenv
DATABASE_URL=<same-render-internal-direct-url-on-port-5432>
SPOTTER_ALERT_DRIVER=telegram
TELEGRAM_BOT_TOKEN_FILE=/tmp/spotter-telegram-bot-token
TELEGRAM_CHAT_ID=<numeric-private-chat-id>
```

Add the `telegram-bot-token` secret file before the first start. Start the relay before the tracker so durable delivery is ready before the first monitor event.

Render's Native runtime tracks its latest supported stable Go version and [does not support pinning a native runtime version](https://render.com/docs/language-support). Confirm every build log reports Go 1.26.4 or a compatible newer version. Strict runtime pinning requires a repository Dockerfile, which is not implemented yet.

### Add Hourly Health Scheduling

Create an optional Render Cron Job in the same region:

| Setting | Value |
| --- | --- |
| Name | `spotter-health` |
| Schedule | `0 * * * *` |
| Build command | `mkdir -p bin && go build -trimpath -o bin/spotter-cli ./cmd/spotter-cli` |
| Command | `./bin/spotter-cli status --json` |
| Environment | Same internal direct `DATABASE_URL` |

The command exits nonzero for degraded status, so Render can issue a cron failure notification. This is an independent operational alarm, not a third long-running replica. Keep Telegram and Render account email notifications enabled because the relay cannot report its own death.

Without the cron, run status manually at least daily and after every deploy, configuration change, retailer incident, or provider maintenance window.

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

For a real recovery, restore into a new database first, validate migrations and status, then repoint both stopped workers to the new direct URL. Do not overwrite the only live database during an untested restore.

## Upgrade And Rollback

Keep Render auto deploy disabled. Tracker and relay must run the same reviewed commit, one replica each.

Upgrade procedure:

1. Record the current commit SHA and Render deploy IDs.
2. Run `make verify` on that exact candidate commit.
3. Take and validate a logical backup.
4. Suspend both workers.
5. Confirm no tracker or relay process remains connected.
6. Run Goose migration status against the production direct URL.
7. Apply forward migrations.
8. Manually deploy the exact candidate commit to both workers.
9. Start the relay, then the tracker.
10. Run status until it is healthy or intentionally idle.
11. Run the Pokemon Center canary while attended.
12. Add or enable SKUs only after the runtime is healthy.

Do not configure a Render pre-deploy migration command. Render runs it while the old worker is still active, but Spotter migrations require consumers and tracker activity to be stopped.

Rollback procedure:

1. Suspend both workers.
2. Decide whether the current schema is backward compatible with the prior binary.
3. If compatible, deploy the previously recorded commit to both workers and start relay before tracker.
4. If incompatible, prefer a reviewed forward-fix migration or restore the pre-upgrade backup into a new database.
5. Repoint both workers together and validate status before enabling SKUs.

[Render application rollback](https://render.com/docs/rollbacks) restores a prior build but does not roll back PostgreSQL. Do not run `make migrate-down` casually. Some down migrations preserve operational state by design, while early down migrations can remove tables.

## Launch Checklist

- [ ] The repository is private and the operator account has 2FA.
- [ ] `make verify` passes on the exact production commit.
- [ ] PostgreSQL major version is 17.
- [ ] The database is paid, backed up, and in the same region as both workers.
- [ ] Both workers use the same internal direct port `5432` URL.
- [ ] No worker uses a port `6432` transaction-pool URL.
- [ ] External database access is restricted or disabled.
- [ ] Tracker has one Starter instance and autoscaling is off.
- [ ] Relay has one Starter instance and autoscaling is off.
- [ ] Each worker has a 1 GB deployment guard disk.
- [ ] Auto deploy is off for both workers.
- [ ] Tracker and relay point to the same reviewed commit.
- [ ] Telegram bot was created through the verified `@BotFather`.
- [ ] The operator sent `/start` to the bot.
- [ ] The numeric private chat ID was verified.
- [ ] The token is in a private secret file, not `.env` or argv.
- [ ] Render copies the token to a mode `0600` file before relay startup.
- [ ] Target is disabled unless an authorized Redsky key exists.
- [ ] Relay starts before tracker.
- [ ] `spotter-cli status --json` reaches `healthy` or intentional `idle`.
- [ ] The Pokemon Center canary was run while attended.
- [ ] The first Pokemon Center SKU has an explicit maximum price.
- [ ] The optional hourly health cron or an equivalent daily check is active.
- [ ] Provider email, billing, deploy-failure, and cron-failure notifications are enabled.
- [ ] A logical backup was created and restored successfully into a disposable database.
- [ ] The operator understands that checkout and every retailer challenge remain manual.
- [ ] No domain, proxy, CAPTCHA solver, browser automation, retailer password, or payment data was configured.

## Known Production Gaps

The following items are not hidden by this guide:

- The repository does not ship `render.yaml`, a Dockerfile, or another reproducible infrastructure manifest. Render setup is currently manual.
- Native Render Go builds cannot pin Go 1.26.4 exactly. A Dockerfile is needed for strict toolchain reproducibility.
- The worker disks are a platform-specific workaround for singleton-safe deployments. A runtime that waits for ownership during rolling replacement could remove this cost after careful design and testing.
- No launchd definitions are provided for unattended Mac operation.
- No built-in scheduled health notifier exists. The optional Render cron fills that role externally.
- Observation pruning for the intended 30-day retention window is not implemented.
- Automated logical backups and automated restore drills are not implemented.
- There is no public API or operator dashboard for remote handoff.
- Target cannot be treated as available until the operator receives a legitimately provisioned and authorized key.

These gaps do not change the core acquisition boundary. Spotter is a monitor, durable notifier, and guarded official-link handoff. It never handles checkout or challenges.
