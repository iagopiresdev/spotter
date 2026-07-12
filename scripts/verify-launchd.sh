#!/usr/bin/env bash
# Verify portable launchd invariants and run macOS lifecycle checks when available.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd -P)"
LAUNCHD_SCRIPTS=("$REPO_ROOT/scripts/launchd"/*.sh)
PLISTS=("$REPO_ROOT/ops/launchd"/*.plist)

require_true_key() {
  local plist="$1"
  local key="$2"

  awk -v key="$key" '
    $0 ~ "<key>" key "</key>" {
      getline
      if ($0 ~ /<true\/>/) found = 1
    }
    END { exit(found == 1 ? 0 : 1) }
  ' "$plist" || {
    printf '[verify-launchd] %s must set %s=true\n' "$plist" "$key" >&2
    exit 1
  }
}

for script in "${LAUNCHD_SCRIPTS[@]}"; do
  bash -n "$script"
done
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck "${LAUNCHD_SCRIPTS[@]}" "$REPO_ROOT/scripts/verify-launchd.sh"
else
  printf '[verify-launchd] shellcheck not found; syntax checks still passed\n'
fi

for plist in "${PLISTS[@]}"; do
  require_true_key "$plist" Disabled
  require_true_key "$plist" RunAtLoad
  require_true_key "$plist" KeepAlive
  grep -q '<key>ProgramArguments</key>' "$plist" || {
    printf '[verify-launchd] %s is missing ProgramArguments\n' "$plist" >&2
    exit 1
  }
  grep -q '<string>SPOTTER_RUNNER_PATH</string>' "$plist" || {
    printf '[verify-launchd] %s is missing the runner placeholder\n' "$plist" >&2
    exit 1
  }
  if grep -Eq 'EnvironmentVariables|DATABASE_URL|TELEGRAM|TARGET_REDSKY_KEY' "$plist"; then
    printf '[verify-launchd] %s contains forbidden runtime configuration\n' "$plist" >&2
    exit 1
  fi
done

if [[ "$(uname -s)" != "Darwin" ]]; then
  printf '[verify-launchd] skipped macOS plist lint, fake lifecycle, and real launchctl canary on non-Darwin host\n'
  exit 0
fi

command -v plutil >/dev/null 2>&1 || {
  printf '[verify-launchd] plutil is required on macOS\n' >&2
  exit 1
}
plutil -lint "${PLISTS[@]}"
"$REPO_ROOT/scripts/launchd/spotter-launchd.test.sh"
"$REPO_ROOT/scripts/launchd/launchctl-canary.sh"
printf '[verify-launchd] macOS static, fake lifecycle, and real launchctl checks passed\n'
