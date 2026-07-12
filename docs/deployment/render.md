# Spotter Render Deployment

This is the canonical procedure for the checked-in Spotter Docker image and Render Blueprint. It describes an intended deployment. It does not claim that the Blueprint has been applied or that any live Render resource exists.

Spotter remains a monitor, notifier, and guarded official-link handoff. It does not sign in, solve CAPTCHAs, bypass queues, add to cart, fill forms, enter payment data, or submit orders. Every retailer UI step remains manual.

Accounts, current subscription costs, Telegram bot creation, shared configuration, and backup procedures remain in the [production setup guide](../production-setup.md).

## Checked-In Topology

[`render.yaml`](../../render.yaml) declares:

- One `spotter-tracker` Docker background worker.
- One `spotter-alert-relay` Docker background worker.
- One Render PostgreSQL 17 database named `spotter-postgres`.
- One Starter instance for each worker with `numInstances: 1`.
- One 1 GB guard disk on each worker at `/var/spotter-guard`.
- One 1 GB database disk with storage autoscaling disabled.
- Virginia for both workers and the database.
- Auto deploy disabled and preview environments disabled.
- A non-secret `SPOTTER_RUNTIME_ARMED` gate on both workers with `sync: false`.
- A direct private `DATABASE_URL` from `connectionString` with no managed connection pool.
- A 30 second maximum graceful shutdown delay for each worker.

The worker disks hold no application state. Spotter persists state in PostgreSQL. Their purpose is to disable overlapping replacement instances because Spotter enforces singleton ownership. Render documents that an attached [persistent disk disables zero-downtime deploys](https://render.com/docs/disks), so the current worker stops before its replacement starts.

Do not increase either worker above one instance. Do not remove the guard disks without replacing their serialization property with another reviewed and tested deployment policy.

## Image Contract

[`Dockerfile`](../../Dockerfile) builds the tracker, alert relay, operator CLI, Goose v3.27.2, and migrations from a digest-pinned Go 1.26.4 builder. The digest-pinned Alpine runtime includes CA roots. Its `spotter` user resolves to UID and primary GID `65532:65532` and is a supplementary member of GID `1000`. The default command and both Render worker commands pass the service binary through the common runtime arming entrypoint. The armed relay path then uses `/usr/local/bin/spotter-alert-entrypoint`.

`SPOTTER_RUNTIME_ARMED` is a deployment control, not a secret. Exact `0` keeps the service in a signal-aware hold without starting the tracker or relay binary or accessing PostgreSQL or the Telegram secret. Only exact `1` starts the configured binary. A missing or invalid value remains held and therefore fails closed. The hold exits cleanly when Render sends `SIGTERM`.

Render makes runtime secret files available under `/etc/secrets`. Docker services can receive those files as `root:1000` with mode `0640`, so the nonroot relay needs supplementary group `1000` to read the injected token. The relay entrypoint copies `/etc/secrets/telegram-bot-token` to `/tmp/spotter-telegram-bot-token` with mode `0600`, then starts the relay. Local container verification exercises this permission shape. It does not prove that a live Render service mounted the file successfully.

The image contains no credentials. [`.dockerignore`](../../.dockerignore) uses an allowlist so tests, local environment files, secrets, repository metadata, and unrelated files do not enter the build context.

## Review Before Creation

Review these values before applying the Blueprint:

1. Confirm the reviewed production branch is `main` or change both service branch fields together.
2. Confirm Virginia is the intended region. Change all three region fields together before creation if another supported region is required.
3. Confirm the initial database and worker disk sizes.
4. Confirm the Render plans and current cost in the [production setup guide](../production-setup.md#accounts-subscriptions-and-cost).
5. Confirm the repository remains private and the Render Git provider connection has only the required access.

Render does not support changing an existing service or database region. Moving regions requires new resources and a reviewed data migration. Render permits increasing a persistent disk or database disk but not decreasing it. The initial region and storage choices therefore have lasting cost and recovery consequences. See Render's [region guidance](https://render.com/docs/regions), [persistent disk limits](https://render.com/docs/disks), and [PostgreSQL storage guidance](https://render.com/docs/postgresql-creating-connecting).

## Verify The Candidate

With repository dependencies installed, PostgreSQL 17 available, and a compatible Docker daemon running, run the single retailer-offline gate on the exact candidate commit:

```sh
make verify
```

`make verify` includes `verify-deployment`, which uses the repository Node.js toolchain to parse `render.yaml` and validate it against [`deploy/render/render.schema.json`](../../deploy/render/render.schema.json), a compact repository-pinned snapshot captured from Render's [current official JSON schema](https://render.com/schema/render.yaml.json). It also checks the Dockerfile, Blueprint policy, and entrypoints. The pinned schema makes this check deterministic but can lag the platform and does not prove current acceptance.

The same gate includes `verify-container`, which builds the actual `linux/amd64` image, inspects the platform, nonroot user, empty entrypoint, tracker command, and stop signal, runs CLI and Goose checks, validates the packaged migrations, and exercises both Render entrypoints. It verifies held and invalid arming values without starting a service, clean `SIGTERM` handling, and the armed tracker and relay paths. Its secret test mounts a local mode `0640` file as `root:1000`, supplies supplementary group `1000`, and verifies the mode `0600` runtime copy. It also verifies fail-closed startup when the token is absent.

The repository gate does not contact a retailer, Telegram, or Render, apply a Blueprint, or create resources.

An authenticated Render CLI can perform an optional current-platform validation without applying the Blueprint:

```sh
make verify-render-live
```

That target invokes `render blueprints validate render.yaml` and checks the Blueprint against Render's current platform validation. It does not provision or update resources. It supplements the pinned repository check and is not a substitute for the complete gate or an operator review of cost, region, secrets, and migration order.

## Why Launch Is Staged

The Blueprint intentionally has no `preDeployCommand`. Spotter migrations require the tracker and alert relay application binaries to be stopped, while a Render pre-deploy command runs on separate compute before a new build replaces the current service. Running Goose independently for each worker could also race the same schema change.

The Blueprint declares `SPOTTER_RUNTIME_ARMED` with `sync: false` on both workers and `TELEGRAM_CHAT_ID` with `sync: false` on the relay, so Render prompts for all three values during initial Blueprint creation. Enter exact `0` for both arming values. The Blueprint cannot carry the Telegram secret file content, so the operator uploads that file after the held relay service exists.

With exact `0`, both initial deployments can become Live in the hold state without a database connection or secret read. This removes the race to suspend newly created workers. Keep the allowlist empty and complete the following staged procedure before arming either application binary.

## First Launch

1. Apply the reviewed Blueprint from the private repository. Enter exact `0` for both `SPOTTER_RUNTIME_ARMED` prompts and enter the numeric private Telegram chat ID for `TELEGRAM_CHAT_ID`.
2. Confirm both deployments become Live in the hold state. Neither application binary should register a process, connect to PostgreSQL, or read the Telegram secret. Do not enable a SKU.
3. On the relay Environment page, add a secret file named `telegram-bot-token` containing only the bot token. Save it while both workers remain at exact `0`.
4. Confirm both workers still have `SPOTTER_RUNTIME_ARMED=0`. Confirm the relay also has `SPOTTER_ALERT_DRIVER=telegram`, `TELEGRAM_BOT_TOKEN_FILE=/tmp/spotter-telegram-bot-token`, and the intended numeric `TELEGRAM_CHAT_ID`.
5. Temporarily allow the operator's current public IP on the database and copy the external direct connection URL into ignored mode `0600` local configuration.
6. With both application binaries held at exact `0`, apply Goose migrations once using [Hosted Database From The Operator Mac](../production-setup.md#hosted-database-from-the-operator-mac). Do not use a port `6432` pool URL.
7. Set the relay's `SPOTTER_RUNTIME_ARMED` to exact `1` and deploy that change. Confirm its logs show consumer readiness and process registration without exposing the token, chat ID, or database URL.
8. Only after the relay is healthy, set the tracker's `SPOTTER_RUNTIME_ARMED` to exact `1` and deploy that change. Confirm its logs show process registration and the empty-allowlist idle path.
9. Run the local installed `spotter-cli status --json` against the external direct database URL. Confirm top-level `idle`, fresh tracker and `alert_relay` process heartbeats, and a fresh `spotter.alert-relay.v1` consumer heartbeat.
10. Run the attended Pokemon Center canary. A typed challenge remains a valid fail-closed result and is not permission to bypass it.
11. Add the first Pokemon Center SKU with an explicit maximum price only after both processes are healthy.
12. Confirm status becomes `starting` and then `healthy`, or investigate a stable degraded state.
13. Remove the temporary database IP allowlist entry and remove the external URL from the active shell.

On an existing Blueprint, Render ignores newly added `sync: false` values during sync. Before deploying the gated image, manually set `SPOTTER_RUNTIME_ARMED=0` on both workers. Add or change the chat ID manually on the relay. Do not rely on Blueprint sync to overwrite any arming value.

## Target Configuration

Pokemon Center requires no account credential and remains the primary integration. The Blueprint does not configure Target. Add `TARGET_REDSKY_KEY`, `TARGET_STORE_ID`, and any reviewed `TARGET_USER_AGENT` only to the tracker service and only when the operator has authorized Target access.

Missing Target configuration must degrade only enabled Target SKUs. It must never stop Pokemon Center monitoring or increase Pokemon Center request rate.

## Optional Health Cron

The optional hourly health cron is not declared in `render.yaml`. This keeps the checked-in Blueprint limited to the two required long-running processes and the database.

If the operator creates a cron service manually, use the same reviewed commit and Dockerfile, the same direct private `DATABASE_URL`, and this command:

```sh
/usr/local/bin/spotter-cli status --json
```

Schedule it for `0 * * * *`. Do not attach a disk. A nonzero degraded exit can drive a Render cron failure notification. Keep provider account notifications enabled because the alert relay cannot report its own death.

Without this cron, run status manually at least daily and after every deploy, migration, configuration change, retailer incident, or provider maintenance window.

## Routine Deploy

Auto deploy is disabled. Deploy the same reviewed commit to both workers:

1. Run `make verify` on the exact commit.
2. Record the current commit and both Render deploy IDs.
3. Confirm both existing workers have `SPOTTER_RUNTIME_ARMED` set to exact `1`.
4. Review whether the candidate includes a migration.
5. If the candidate includes a migration, follow [Schema Upgrade](#schema-upgrade) and stop this routine procedure.
6. If there is no migration, deploy the relay first and confirm it is healthy, then deploy the tracker.
7. Confirm both services report the same commit and one running instance.
8. Run `spotter-cli status --json` and inspect process instance IDs, heartbeats, consumer lag, and stable failure codes.

The guard disks serialize replacement within each service. They do not order the two services. The operator still controls relay-before-tracker sequencing.

## Schema Upgrade

For any migration against retained state:

1. Verify the exact candidate commit.
2. Take and validate a logical backup using the [shared backup procedure](../production-setup.md#backup-and-restore).
3. Set the tracker arming value to exact `0` and confirm its application binary stops and enters the hold state.
4. Set the relay arming value to exact `0` and confirm its application binary stops and enters the hold state.
5. Confirm neither application process remains connected to PostgreSQL.
6. Check Goose migration status through the external direct database URL.
7. Apply forward migrations once from the operator Mac.
8. Deploy the candidate commit to both workers while both arming values remain exact `0`.
9. Set the relay arming value to exact `1` and validate relay readiness.
10. Set the tracker arming value to exact `1` and validate tracker readiness.
11. Inspect status before enabling or resuming SKUs.

Never add a Render pre-deploy migration command for this topology. Never run Goose concurrently from both worker services.

## Rollback

A [Render application rollback](https://render.com/docs/rollbacks) changes a worker build, not the PostgreSQL schema.

1. Set the tracker and then relay arming values to exact `0`, and confirm both application binaries stop.
2. Decide whether the current schema is compatible with the prior binary.
3. If compatible, roll both held workers back to the same recorded commit, then set the relay to exact `1` and validate it before setting the tracker to exact `1`.
4. If incompatible, prefer a reviewed forward-fix migration or restore the pre-upgrade backup into a new database.
5. Repoint both held workers together, then arm relay before tracker and validate status before enabling SKUs.

Do not use `make migrate-down` as routine recovery. Operational down migrations can intentionally retain history, while early down migrations can remove tables.

## Headless Handoff

Render workers have no operator browser. Do not run `handoff --open` in a worker shell.

Open a READY link from the private Telegram alert, or run the local CLI against a temporarily allowed external direct database URL and explicitly add `--open` on the Mac. After the official page opens, every queue, CAPTCHA, login, cart, quantity, checkout, and payment step remains manual.

## Launch Checklist

- [ ] The exact commit passes `make verify` with a running Docker daemon.
- [ ] No local or CI check is described as a live Render deployment.
- [ ] PostgreSQL major version is 17.
- [ ] Region was reviewed before creation and matches both workers and the database.
- [ ] Database and worker disk sizes were reviewed as nonshrinkable choices.
- [ ] Each worker has one Starter instance, a 1 GB guard disk, and auto deploy disabled.
- [ ] Both workers declare the non-secret `SPOTTER_RUNTIME_ARMED` value with `sync: false`.
- [ ] Both workers use the private direct `connectionString`, not `connectionPoolString`.
- [ ] The database has `connectionPool: none` and no standing public IP allowlist.
- [ ] No pre-deploy migration command exists.
- [ ] Both initial arming prompts received exact `0`, and both deployments reached the hold state.
- [ ] Missing or invalid arming values cannot start an application binary.
- [ ] Goose ran once while both application binaries were held at exact `0`.
- [ ] The numeric private Telegram chat ID was entered manually.
- [ ] The `telegram-bot-token` secret file was uploaded manually and never entered in the Blueprint.
- [ ] Local container verification covered the supplementary group `1000` permission path.
- [ ] The live relay successfully read the Render-mounted secret without exposing it in logs.
- [ ] Relay was set to exact `1` and validated before tracker was set to exact `1`.
- [ ] Tracker, relay process, and alert consumer heartbeats are current.
- [ ] Target remains unconfigured unless authorized access exists.
- [ ] The first SKU has an explicit maximum price.
- [ ] The operator understands that every retailer UI challenge and purchase step remains manual.

## Remaining Gaps

- Checked-in configuration and local verification do not prove that a Render Blueprint was applied or that a live service works.
- Secret file content, the chat ID, and both non-secret arming values require operator-managed dashboard state.
- The optional hourly health cron is manual and is not represented in `render.yaml`.
- Automated logical backups, restore drills, and observation pruning are not implemented.
- No public API or operator dashboard exists for remote handoff.
