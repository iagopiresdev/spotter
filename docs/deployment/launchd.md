# macOS launchd Deployment

This guide runs Spotter as two macOS user LaunchAgents: `dev.iagopires.spotter.alert-relay` and `dev.iagopires.spotter.tracker`. The manager builds versioned binaries, confines runtime paths to the operator's home directory, persists enable and disable state, and validates application health through PostgreSQL.

Spotter still stops at an official retailer link. Queue participation, CAPTCHA completion, login, cart changes, checkout, payment, and order submission remain manual actions in the retailer's normal visible interface.

## Runtime Scope

The agents run in the current operator's `gui/<uid>` launchd domain. This has strict limits:

- They can start only after that user completes GUI login.
- They do not run at the full-disk-encryption or macOS pre-login screen.
- They do not run while the operator is logged out.
- System sleep pauses monitoring until the Mac wakes.
- A reboot can recover the service only after the operator logs in.

Use a dedicated Mac that remains powered, awake, online, logged in, and able to reach PostgreSQL when continuous local monitoring matters. The launchd service adds no software subscription cost, but the Mac, power, internet connection, and PostgreSQL availability remain operator responsibilities. For a continuously available hosted alternative, use [Render deployment](./render.md). Accounts, hosted costs, Telegram setup, and backup procedures are in [Production setup](../production-setup.md).

## Prerequisites

Complete these steps before installation:

1. Log in to the intended macOS operator account.
2. Install Go 1.26.4, Node.js 22 or newer, PostgreSQL 17 client tools, Docker, and `make`.
3. Configure a direct PostgreSQL 17 connection that will remain reachable from the Mac.
4. Configure Telegram only if the relay should send Telegram alerts.
5. Apply migrations and run the full repository gate.

```sh
make setup
make migrate
make verify
```

`make verify` does not contact a retailer, Telegram, or Render. Live canaries remain separate operator-approved actions.

## Managed Paths

The manager uses these defaults:

| Path | Purpose |
| --- | --- |
| `~/Library/Application Support/Spotter` | Private runtime root, runner, configuration, and secrets |
| `~/Library/Application Support/Spotter/release-state.plist` | Private atomic current and previous release state |
| `~/Library/Application Support/Spotter/config/runtime.env` | Literal runtime configuration with mode `0600` |
| `~/Library/Application Support/Spotter/releases` | Versioned binary releases, limited to current and previous |
| `~/.spotter-launchd-operation.lock` | Private OS-backed lifecycle lock retained between commands |
| `~/Library/LaunchAgents` | Rendered user LaunchAgent property lists |
| `~/Library/Logs/Spotter` | Private stdout and stderr logs with mode `0600` |

The manager accepts `--runtime-root`, `--launch-agents-dir`, and `--log-dir` before the command for disposable tests. Production paths must remain canonical descendants of the current user's home directory. Managed directories use ownership markers so install, rotation, rollback, and uninstall do not adopt or delete unrelated paths.

## Install Unarmed

From the reviewed repository checkout, run:

```sh
scripts/launchd/spotter-launchd.sh install
```

Install performs a release change, not a service start. It:

- Takes the exclusive OS-backed launchd operation lock, which is released automatically if the manager exits.
- Refuses to continue if either agent is registered, then persistently disables both labels.
- Builds `tracker`, `alert-relay`, and `spotter-cli` into a versioned release.
- Creates or preserves private configuration and log files.
- Renders both user LaunchAgent property lists.
- Sets `SPOTTER_RUNTIME_ARMED=0`.
- Leaves both agents unregistered.

It never bootstraps an application process. Missing or invalid arming values also fail closed.

## Configure

Edit the installed file, not the repository example:

```sh
chmod 600 "$HOME/Library/Application Support/Spotter/config/runtime.env"
"${EDITOR:-vi}" "$HOME/Library/Application Support/Spotter/config/runtime.env"
```

The file parser accepts literal `KEY=value` records. It does not evaluate quotes, substitutions, shell commands, or inline comments. Keep the file at or below 16 KiB, owned by the current user, with no group or other access. At minimum, configure:

```dotenv
DATABASE_URL=postgres:///spotter_dev?host=/tmp
SPOTTER_ACTOR=primary-operator
SPOTTER_ALERT_DRIVER=stdout
SPOTTER_RUNTIME_ARMED=0
```

`SPOTTER_ACTOR` is preserved for installed CLI mutations and remains the redacted actor label written to `audit_log`.

For a private libpq service file, set `PGSERVICE` and an absolute `PGSERVICEFILE`. The service file must be a current-user-owned regular file no larger than 64 KiB, with no group or other permission bits. A credential-bearing database URL or service file never belongs in the repository, logs, argv, or screenshots.

### Telegram

For Telegram, create a dedicated private token file:

```sh
token_file="$HOME/Library/Application Support/Spotter/secrets/telegram-bot-token"
printf 'Telegram bot token: '
IFS= read -r -s token
printf '\n'
umask 077
printf '%s\n' "$token" >"$token_file"
unset token
chmod 600 "$token_file"
```

Put only the bot token in that file. Then configure:

```dotenv
SPOTTER_ALERT_DRIVER=telegram
TELEGRAM_BOT_TOKEN_FILE=/Users/your-user/Library/Application Support/Spotter/secrets/telegram-bot-token
TELEGRAM_CHAT_ID=your-private-chat-id
```

The token file must be nonempty and no larger than 4 KiB. Both the token and PostgreSQL service files must be regular files, owned by the current user, and private. Symbolic links and group-readable or world-readable files fail closed. Do not send a live Telegram canary without explicit operator approval.

## First Start

Take a backup and confirm migrations before arming retained state. Then change the installed configuration to exact:

```dotenv
SPOTTER_RUNTIME_ARMED=1
```

Start both services:

```sh
scripts/launchd/spotter-launchd.sh start all
```

`start all` checks the configuration, persistently enables the alert relay, bootstraps it, and waits for that process to register a current heartbeat in PostgreSQL. For a newly bootstrapped service, startup validation rejects the prior database process instance, so an old healthy row cannot satisfy startup. Only then does it enable and bootstrap the tracker and wait for tracker process health. A launchd registration alone is not application health.

If either process does not become healthy, inspect status and logs, then stop both services before correcting configuration:

```sh
scripts/launchd/spotter-launchd.sh status all
scripts/launchd/spotter-launchd.sh cli status --json
scripts/launchd/spotter-launchd.sh stop all
```

## Routine Operations

| Command | Effect |
| --- | --- |
| `scripts/launchd/spotter-launchd.sh start all` | Enable and start relay first, then tracker, with persisted process-health waits |
| `scripts/launchd/spotter-launchd.sh stop all` | Disable and fully stop tracker first, then relay, for future GUI logins |
| `scripts/launchd/spotter-launchd.sh restart all` | Fully stop tracker then relay, then health-gated start relay before tracker |
| `scripts/launchd/spotter-launchd.sh status all` | Report launchd registration and selected persisted process health |
| `scripts/launchd/spotter-launchd.sh cli status --json` | Report detailed monitor, process, consumer, and dead-letter health |
| `scripts/launchd/spotter-launchd.sh cli sku list --json` | Run the installed CLI under the private runtime configuration |
| `scripts/launchd/spotter-launchd.sh rotate-logs all` | Coordinate process stops and starts when nonempty private logs need rotation |

The service selector may be `tracker`, `alert-relay`, or `all`. Use `all` for normal lifecycle work so dependencies and persistent state remain coordinated. A deliberate `stop` survives future logins because the manager disables the selected launchd labels, not only the current processes.

The short manager status combines launchd registration with persisted health for the selected process. It is suitable for immediate service diagnosis. The installed `cli status --json` command is the detailed application-health contract and can return nonzero after printing degraded state.

## Logs

Service output is private under `~/Library/Logs/Spotter`:

```sh
tail -F "$HOME/Library/Logs/Spotter/alert-relay.stdout.log"
tail -F "$HOME/Library/Logs/Spotter/alert-relay.stderr.log"
tail -F "$HOME/Library/Logs/Spotter/tracker.stdout.log"
tail -F "$HOME/Library/Logs/Spotter/tracker.stderr.log"
```

Rotation is manual. `rotate-logs` keeps five mode `0600` archives for each stdout and stderr stream and recreates the active private files. A selected registered service is fully stopped before a nonempty stream moves, then health-gated back up. `rotate-logs all` coordinates tracker-first shutdown and relay-first startup. Empty streams do not cause a restart. Logs must not contain tokens, connection strings, retailer response bodies, cookies, or personal data.

## Upgrade

An install from a newer reviewed checkout is the upgrade command. Use this order:

1. Run `make verify` on the exact checkout.
2. Take and validate a database backup.
3. Stop and disable both services.
4. Set exact `SPOTTER_RUNTIME_ARMED=0` in the installed configuration.
5. Apply reviewed migrations once, if any.
6. Run `install` to build and activate a new unarmed release.
7. Review the preserved private configuration and set exact `SPOTTER_RUNTIME_ARMED=1`.
8. Run `start all` and inspect both manager and application status.

```sh
scripts/launchd/spotter-launchd.sh stop all
"${EDITOR:-vi}" "$HOME/Library/Application Support/Spotter/config/runtime.env"
export PGSERVICE=spotter
export PGSERVICEFILE="$HOME/Library/Application Support/Spotter/config/pg_service.conf"
export DATABASE_URL='service=spotter'
SPOTTER_SKIP_DOTENV=1 make migrate-status
SPOTTER_SKIP_DOTENV=1 make migrate
unset DATABASE_URL PGSERVICE PGSERVICEFILE
scripts/launchd/spotter-launchd.sh install
scripts/launchd/spotter-launchd.sh start all
scripts/launchd/spotter-launchd.sh cli status --json
```

The exported libpq service selection must match `DATABASE_URL`, `PGSERVICE`, and `PGSERVICEFILE` in the installed `runtime.env`. `SPOTTER_SKIP_DOTENV=1` is required here because normal Make targets load repository `.env`; without it, an unrelated development URL could override the maintenance connection. The service reference and file path are non-secret, while credentials remain in the private service file. Confirm the service definition before the maintenance window and never put a credential-bearing URL in shell history or a command argument.

Install and rollback reject a registered agent, then force both labels disabled before changing release state. Their OS-backed exclusive lock prevents concurrent lifecycle or release mutations and releases with the manager process, so PID reuse cannot create a stale owner. The release-state swap is atomic and retains only `current` and `previous`; older release directories are pruned only around a validated committed state.

If an install is interrupted, leave both labels disabled and rerun `install` from the same reviewed checkout. The manager validates the atomic release-state file and prunes any unreferenced complete release before creating another release. Do not edit the state file or delete partial state manually.

## Rollback

Application rollback does not reverse a database migration. Confirm that the previous binary is compatible with the current schema before continuing.

Stop both agents, then set exact `SPOTTER_RUNTIME_ARMED=0` in the installed configuration before running rollback:

```sh
scripts/launchd/spotter-launchd.sh stop all
"${EDITOR:-vi}" "$HOME/Library/Application Support/Spotter/config/runtime.env"
scripts/launchd/spotter-launchd.sh rollback
```

Rollback validates the previous release, atomically exchanges current and previous state, and leaves both agents disabled and stopped. Rollback does not edit the arming value, which is why the explicit `0` step matters. Review the configuration, set exact `SPOTTER_RUNTIME_ARMED=1`, start all, and inspect detailed health.

An interrupted atomic state exchange leaves either the old pair or the swapped pair as the complete release state. Inspect `release-state.plist` and the manager output before deciding whether to rerun. A blind second rollback can intentionally exchange the pair again. If candidate validation fails, the command restores the old state before returning an error.

```sh
plutil -p "$HOME/Library/Application Support/Spotter/release-state.plist"
```

Do not use `make migrate-down` as routine application rollback. Some down migrations preserve operational evidence by design, while early down migrations can remove tables.

## Uninstall

```sh
scripts/launchd/spotter-launchd.sh uninstall
```

Uninstall persistently disables and fully stops both agents, then validates any installed managed release state before removing their property lists, runner, release state, and managed release binaries. It deliberately retains the disabled launchd state. A future install also disables both labels before writing property lists, and only an explicit `start` enables them. With no property lists, the agents remain unregistered. Private configuration, logs, and the empty reusable lock file are preserved. Review and remove preserved data manually only when retention is no longer required.

## Verification Scope

The single repository gate is:

```sh
make verify
```

Every platform runs portable launchd shell and textual property-list policy checks. On macOS, the gate also runs `plutil` lint, the offline lifecycle suite with disposable paths and a fake `launchctl`, and a real uniquely labeled disposable user-agent canary that verifies bootstrap, crash restart, and final bootout. The canary does not load the Spotter application agents or use production configuration.

Linux explicitly skips the Darwin-only `plutil` lint, lifecycle suite, and real `launchctl` canary after portable checks pass. No automated test simulates full-disk-encryption pre-login, logout and login, reboot, sleep, or wake. Exercise those host transitions on the intended Mac before depending on them and verify recovery with `cli status --json` plus persisted process history.

## Operating Boundary

The launchd manager controls only Spotter's local processes and files. It does not change retailer behavior. A monitored challenge records degraded health and backoff. After a guarded handoff, the operator manually handles every queue, CAPTCHA, login, cart, checkout, payment, and order-submission action in the retailer's normal visible interface.
