#!/usr/bin/env bash
# Vendor the operator's canonical rules into this checkout as untracked symlinks
# (or files, if you prefer).
#
# We do NOT commit code-standards.md or .leak-terms.json because:
#   1. code-standards.md is authored elsewhere and versioned separately.
#   2. .leak-terms.json contains internal names that must not enter git history.
#
# After clone, each contributor runs:
#   bash scripts/install-rules.sh
#
# Environment:
#   SPOTTER_RULES_SRC  directory containing code-standards.md + .leak-terms.json
#                      (defaults to ~/.local-rules/spotter/)

set -euo pipefail

SRC="${SPOTTER_RULES_SRC:-$HOME/.local-rules/spotter}"

if [[ ! -d "$SRC" ]]; then
  cat >&2 <<EOF
error: rules source not found: $SRC
Populate it (or set SPOTTER_RULES_SRC=/path/to/rules) before running.
The directory should contain:
  code-standards.md
  .leak-terms.json
EOF
  exit 1
fi

REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT"

for f in code-standards.md .leak-terms.json; do
  if [[ ! -f "$SRC/$f" ]]; then
    echo "warn: $SRC/$f missing, skipping" >&2
    continue
  fi
  rm -f "$f"
  ln -s "$SRC/$f" "$f"
  echo "linked: $f -> $SRC/$f"
done

echo "done."
