#!/usr/bin/env bash
# Idempotent installer for spotter's git hooks.
# Every contributor runs this once after clone.
# Hooks call an external leak scanner (path in $SPOTTER_LEAK_SCANNER); we do
# not vendor a copy because the scanner is authored elsewhere.
set -euo pipefail

SCANNER="${SPOTTER_LEAK_SCANNER:-}"
if [[ -z "$SCANNER" || ! -x "$SCANNER" ]]; then
  cat >&2 <<EOF
error: set SPOTTER_LEAK_SCANNER to a leak-scanner script that supports:
  --staged                scan staged diff
  --commit-msg <file>     scan commit message file
  --stdin                 scan stdin
EOF
  exit 1
fi

HOOK_DIR="$(git rev-parse --git-dir 2>/dev/null)/hooks"
if [[ -z "$HOOK_DIR" || ! -d "$HOOK_DIR" ]]; then
  echo "error: not inside a git repo" >&2
  exit 1
fi

install_hook() {
  local name="$1"
  local body="$2"
  local target="$HOOK_DIR/$name"
  printf '%s\n' "$body" > "$target"
  chmod +x "$target"
  echo "installed: $name"
}

PRE_COMMIT=$(cat <<EOF
#!/usr/bin/env bash
# Blocks internal-name leaks in staged content.
set -euo pipefail
bash "$SCANNER" --staged
EOF
)

COMMIT_MSG=$(cat <<EOF
#!/usr/bin/env bash
# Blocks internal-name leaks in commit messages.
set -euo pipefail
bash "$SCANNER" --commit-msg "\$1"
EOF
)

install_hook pre-commit "$PRE_COMMIT"
install_hook commit-msg "$COMMIT_MSG"

echo "done. hooks call the scanner at: $SCANNER"
