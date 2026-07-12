# Sharing This Repository

Spotter is private. This checklist applies before sharing it with a collaborator, interviewer, or the public.

## 1. Confirm Author Identity

```sh
git log --format='%an <%ae>' | sort -u
git config user.name
git config user.email
```

Every commit must use the operator's approved public-safe identity. Do not publish commits authored by a tool, host, or agent persona.

## 2. Scan The Current Tree And History

Run the configured repository scanner and a general secret scanner:

```sh
git ls-files | xargs bash "$SPOTTER_LEAK_SCANNER" --files
git log --format='%B' | bash "$SPOTTER_LEAK_SCANNER" --stdin
gitleaks dir . --redact --no-banner
gitleaks git . --redact --no-banner
```

Zero findings are required. Fix a leak at its source and remove it from every affected historical commit before publishing.

## 3. Keep Local Rules Local

`code-standards.md` and `.leak-terms.json` are machine-local rule links and must remain untracked:

```sh
git ls-files | grep -E '^(code-standards\.md|\.leak-terms\.json)$'
```

Expected output is empty.

Before a public release, provide a public-safe contributor standard that does not depend on the operator's private rules workspace.

## 4. Exclude Runtime Configuration

Never share:

- `.env` or environment exports.
- Telegram bot-token files or chat IDs.
- Database connection strings.
- Target request keys.
- Retailer cookies, incident identifiers, or raw challenge responses.
- Local actor labels, hostnames, absolute paths, or service configuration.

`.env.example` may contain variable names and non-secret placeholders only.

## 5. Audit Fixtures And Evidence

Every captured retailer fixture needs a manual redaction pass. Look for headers, cookies, authorization material, incident IDs, chat IDs, personal data, and unique local identifiers.

```sh
git ls-files | xargs grep -lEi \
  'set-cookie|authorization|x-.*-token|telegram|chat_id|incident.?id|@gmail\.com|@outlook\.com' \
  2>/dev/null
```

Review every result. Generated demo data must be visibly synthetic and must not claim real browser evasion, checkout, CAPTCHA solving, or order submission.

## 6. Exclude Operational Data

No rows from `sku_allowlist`, `observations`, `monitor_state`, `event_log`, `consumer_offsets`, `event_dead_letter`, or `audit_log` belong in Git.

Verify that database dumps, traces, HAR files, logs, and alert payload captures are absent:

```sh
git ls-files | grep -iE '\.(sql|sql\.gz|dump|jsonl|har|trace|log|zip)$|snapshot'
```

Expected output is empty, apart from reviewed migration files under `migrations/`.

## 7. Re-Review Retailer Posture

Before sharing:

1. Re-read each retailer's terms and `robots.txt`.
2. Confirm the documented interface, request floor, and official product URL still match code.
3. Confirm challenge handling remains backoff plus manual retailer UI.
4. Confirm no doc implies retailer approval.

The legal posture and retailer records must be newer than the last material adapter change.

## 8. Verify Product Claims

Run:

```sh
make verify
```

The single gate includes the pinned Render schema and policy checks, the real Docker image check, portable launchd policy checks, and Darwin-only launchd lifecycle canaries. It requires a running Docker daemon. This is repository verification and does not prove that the current Render platform accepts the Blueprint or that either deployment path runs on a live host.

Then compare README and roadmap claims with the repository. Public material may claim only:

- Allowlisted Pokemon Center and Target monitoring.
- Persisted health, observations, and durable events.
- Audited SKU lifecycle.
- Price-guarded stdout or Telegram alerts.
- Operator-invoked official-link handoff to a normal visible browser.
- Digest-pinned nonroot Docker packaging and a checked-in intended Render topology.
- Hardened macOS user LaunchAgents limited to the operator's active GUI login.

Public material must not claim that the Render Blueprint was applied or that live hosted resources exist without separate redacted evidence. It also must not claim automated login, cart, form fill, checkout, payment, CAPTCHA solving, queue bypass, stealth, proxy evasion, or order submission.

## 9. Review Third-Party Services

Re-check the sharing terms and privacy implications for:

- Each monitored retailer.
- Telegram Bot API use and screenshots.
- Render hosting and PostgreSQL configuration.
- Any other hosting, database, or notification service added later.

Remove third-party names or screenshots when the artifact does not need them.

## 10. Independent Review

Have an independent reviewer challenge every claim and inspect the final diff for secrets, personal data, stale architecture, and misleading capability statements.

Run the leak scanners again after that review and before the publication commit.

## Private Repository Hygiene

Install the tracked hooks after clone:

```sh
bash scripts/install-hooks.sh
```

The pre-commit and commit-message hooks call the external scanner configured by `SPOTTER_LEAK_SCANNER`. Never bypass them.
