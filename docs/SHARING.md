# Sharing this repo

This repo is private today. This doc is the checklist for the day it becomes
shareable — with a collaborator, an interviewer, or the public.

## Before you share

Every item below has to be green. In order.

### 1. Author identity

Every commit is authored under a **public-safe** name + email. Verify:

```sh
git log --format='%an <%ae>' | sort -u
```

Only names/emails you're comfortable posting on a resume should appear. As of
the first hygiene pass, history has already been rewritten with
`git filter-repo --mailmap` to the GitHub-noreply identity. If any new commit
lands with a different identity, rewrite before push.

Repo-local git config already pins the identity for future commits
(`git config user.email` in this checkout returns the noreply address). Global
git config is not relied on.

### 2. Leak scan (deep)

Run the operator's canonical leak scanner against **every tracked file** and
every **commit message**:

```sh
git ls-files | xargs bash "$SPOTTER_LEAK_SCANNER" --files
git log --format='%B' | bash "$SPOTTER_LEAK_SCANNER" --stdin
```

Zero findings required. Any hit blocks sharing until fixed at the source (edit
the file, then `git commit --amend` or `git filter-repo` as appropriate — never
just delete the leak from HEAD).

### 3. Vendored rules

`code-standards.md` and `.leak-terms.json` MUST NOT be tracked. Both are
gitignored and pulled in per-checkout via `scripts/install-rules.sh`. Verify:

```sh
git ls-files | grep -E '^(code-standards\.md|\.leak-terms\.json)$'
```

Empty output required. If either shows up, `git rm --cached` it and re-commit.

### 4. Rules source of truth

Anywhere the docs used to say "sync from the operator's canonical rules
workspace", public-share readers must have a way to reproduce the setup without
access to that workspace. Ship a small `code-standards.public.md` next to
`install-rules.sh` that lets a new contributor bootstrap. Do this before public
share, not before private share.

### 5. Secrets scan

Even though this repo is careful, run a general-purpose scanner:

```sh
# choose one; whichever is on hand
gitleaks detect --source . --no-git --redact
trufflehog filesystem --directory=. --results=verified
```

Zero findings.

### 6. History audit for accidental fixture data

Any HTML/JSON fixtures we captured from Target, Playwright traces, HAR files,
DOM snapshots, or screenshots stored in the repo need a manual pass. These
often carry:
- Target's server-side session cookies in headers
- our profile's shipping address in HTML
- our email in the account nav bar
- payment last-4 in the review-order step

Grep for the obvious ones:

```sh
git ls-files | xargs grep -lE 'set-cookie|authorization|x-.*-token|@gmail\.com|@outlook\.com|last4|masked_pan' 2>/dev/null
```

Anything that turns up gets redacted at the fixture and rebuilt.

### 7. Legal posture is current

`docs/legal-posture.md` is dated. If the last revision is older than the last
retailer flip we adapted to, revise it before sharing. A stale posture doc
reads worse than none.

### 8. Case-study docs are public-safe

`docs/anti-bot.md` case studies stay private by default. If we ever want to
publish a subset:

1. Manually rewrite (do not just delete). Remove any technique that would
   embarrass the operator, retailer counsel, or a future employer to read.
2. Second-opinion review — an LLM (Codex or equivalent) + a human colleague if
   available.
3. Rerun the leak scanner over the rewritten draft.
4. Commit the rewrite to a separate `spotter-public-notes` repo, never to this
   one.

### 9. Order data + captured evidence

No `orders`, `attempts`, `observations`, `captcha_attempts`, `profiles`,
`proxies`, `event_log`, or `audit_log` rows are ever committed. These live in
Postgres, not the repo. Verify no `.sql` dumps, `.jsonl` traces, or `.har`
files are tracked:

```sh
git ls-files | grep -iE '\.(sql|jsonl|har|zip)$|dump|snapshot|trace'
```

Empty output required.

### 10. Third-party terms

Before publishing a bot-focused portfolio project, re-read:
- The target retailer's ToS (as of the day you share).
- Playwright + Stagehand licenses.
- Any proxy / captcha provider's terms about disclosing their name in
  portfolio material.

Adjust wording if any of them constrain how you describe the work.

## Private-repo hygiene (already enforced)

Even while private, the following hooks catch mistakes early. Run
`bash scripts/install-hooks.sh` after clone to install them.

- `pre-commit` blocks staged content that trips the leak scanner.
- `commit-msg` blocks commit messages that trip the leak scanner.

Both hooks call an external leak scanner at runtime (path in
`$SPOTTER_LEAK_SCANNER`); they are not vendored, so contributors have to run
`install-hooks.sh` locally with that env set.
