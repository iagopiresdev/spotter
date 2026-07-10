# Spotter Agent Runbook

Spotter is designed so an agent or operator can build and verify each implemented layer from a clean checkout without using a live retailer account. This document describes the current repository, not planned commands presented as finished behavior.

## Safety Controls

Agent operation does not remove purchase controls:

- `SPOTTER_DRY_RUN=1` remains the checkout default when checkout exists.
- A live order will require an audited, expiring arm operation.
- CVV data is never persisted. Automated execution will resolve an ephemeral secret reference at attempt time and discard it.
- Allowlist changes, concurrency changes, the global checkout switch, and captcha cost controls remain explicit audited operations.

These controls protect spend, account health, and repeatability. They do not change Spotter's purpose as a single-operator Pokemon retail scalping bot.

## Implemented Commands

| Command | Current guarantee |
|---|---|
| `make setup` | Installs Node dependencies, tidies Go modules, installs required Go tools when missing, and synchronizes local rules when configured. |
| `make verify` | Runs the complete static, event-codegen drift, unit, disposable-Postgres, migration, relay, and tracker process gate. |
| `make verify-live` | Runs the disposable-Postgres package tests, a synthetic relay delivery, tracker boot/shutdown, and development-supervisor process cleanup checks. |
| `make migrate` | Applies migrations to `DATABASE_URL`, or to the local `spotter_dev` default when it is unset. |
| `make codegen-events` | Regenerates Go event structures from the TypeScript schema. |
| `make dev` | Builds and supervises temporary tracker and diagnostic-subscriber binaries against `DATABASE_URL`, stopping both on a signal or peer exit. |

The diagnostic subscriber records its own durable offset and logs event metadata only. It never logs payloads and is not a checkout dispatcher.

`retailers.rate_limit_hint` uses Go duration syntax for implemented monitors. The seeded values are `30s` for Pokemon Center US and `8s` for Target US. The tracker rejects configured intervals below five seconds and backs repeated failures off to 15 minutes.

Set `sku_allowlist.enabled = false` to stop an existing poller without deleting its observation or event history. Newly added or re-enabled rows are loaded on tracker restart.

All publishers must acquire their domain row locks before inserting into `event_log`, publish as the last database operation, and commit promptly. Migration `00003` serializes event inserts before ID allocation so committed IDs remain safe for high-water offsets; reversing the lock order can deadlock concurrent publishers.

Stop every eventbus consumer before applying migration `00003`. The migration resets pre-serialization offsets for one replay, rejects detected live consumers, and installs a database fence that prevents an in-flight v2 consumer from restoring a stale high-water ID. Restart consumers only after the migration commits.

Migration `00003` validates the existing event history and builds ordering indexes while holding exclusive event-bus table locks. Treat it as a maintenance-window migration: inspect the event-log row count and duplicate event IDs first, take a backup, stop publishers and consumers, apply the migration, then restart them. The current internal deployment is small enough for the single transactional migration; split validation and concurrent index builds before using it on a large retained history.

## External Seams

Every external integration must have a fake or replay driver before it is accepted. This applies to retailer fetchers, proxy providers, captcha solvers, signal sources, Telegram, and advisory classification. Real drivers require explicit operator invocation.

Recorded retailer or solver interactions belong under `tests/fixtures/<layer>/` after redaction. Offline verification never contacts Pokemon Center, Target, a solver, or a proxy provider.

## Determinism

1. Every CLI command intended for automation exposes stable JSON output and meaningful exit codes.
2. Tests inject time and randomness when assertions depend on them.
3. The classifier is pure and versioned through `ClassifierVersion`.
4. Every validation claim maps to a test or Make target.
5. Criteria that need money, external accounts, or a long observation window remain explicitly open until run live with operator approval.

## Classifier Changes

To change the failure taxonomy:

1. Add or update the `failure_buckets` and `retry_policies` migration data when the bucket model changes.
2. Update the deterministic rule and bump `ClassifierVersion`.
3. Add co-authored specification coverage to `tests/fixtures/triage/eval.json` and pin its metadata to the classifier version.
4. Preserve the frozen regression set except for documented schema or label corrections. Do not call a set unseen after its cases have influenced the rules.
5. Have a separate author create the next unseen set before developing the next classifier version.
6. Run `go test ./internal/triage -count=1` and update `docs/failure-taxonomy.md` with honest methodology and limitations.

## Live Criteria

Real Target orders, 24-hour ban-rate windows, proxy geography, and paid captcha solves require live infrastructure and explicit operator approval. Offline fakes can verify orchestration, but they do not close those criteria.

The current repository has Pokemon Center US and Target US monitors, but no checkout worker, signal source, profile store, captcha driver, Python vision layer, or runtime redaction layer. Their future runbook sections should be added only when the corresponding code and verification commands exist.
