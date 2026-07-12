#!/usr/bin/env bash
# Load and remove one disposable user agent with a unique label.

set -euo pipefail

[[ "$(uname -s)" == "Darwin" ]] || {
  printf '[spotter-launchd-canary] macOS is required\n' >&2
  exit 1
}
command -v launchctl >/dev/null 2>&1 || {
  printf '[spotter-launchd-canary] launchctl is required\n' >&2
  exit 1
}
command -v plutil >/dev/null 2>&1 || {
  printf '[spotter-launchd-canary] plutil is required\n' >&2
  exit 1
}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
CANARY_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/spotter-launchctl-canary.XXXXXX")"
LABEL="dev.iagopires.spotter.canary.$(id -u).$$.$RANDOM"
DOMAIN="gui/$(id -u)"
TARGET="$DOMAIN/$LABEL"
PLIST="$CANARY_ROOT/$LABEL.plist"
RUNNER="$CANARY_ROOT/run-canary"
PID_FILE="$CANARY_ROOT/pid"
LOADED=0

cleanup() {
  if (( LOADED == 1 )) || launchctl print "$TARGET" >/dev/null 2>&1; then
    launchctl bootout "$TARGET" >/dev/null 2>&1 || true
  fi
  rm -rf "$CANARY_ROOT"
}
trap cleanup EXIT

running_pid() {
  local pid

  [[ -f "$PID_FILE" && ! -L "$PID_FILE" ]] || return 1
  pid="$(<"$PID_FILE")"
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  printf '%s\n' "$pid"
}

wait_for_running_pid() {
  local excluded_pid="${1:-}"
  local pid

  for _ in {1..100}; do
    if pid="$(running_pid)" && [[ "$pid" != "$excluded_pid" ]]; then
      printf '%s\n' "$pid"
      return 0
    fi
    sleep 0.1
  done
  return 1
}

cp "$REPO_ROOT/ops/launchd/dev.iagopires.spotter.tracker.plist" "$PLIST"
cat >"$RUNNER" <<'CANARY_RUNNER'
#!/usr/bin/env bash
set -euo pipefail
pid_file="$1"
temporary="${pid_file}.new.$$"
printf '%s\n' "$$" >"$temporary"
chmod 600 "$temporary"
mv -f "$temporary" "$pid_file"
exec /bin/sleep 30
CANARY_RUNNER
chmod 700 "$RUNNER"
plutil -replace Label -string "$LABEL" "$PLIST"
plutil -remove Disabled "$PLIST"
plutil -remove ProgramArguments "$PLIST"
plutil -insert ProgramArguments -array "$PLIST"
plutil -insert ProgramArguments.0 -string "$RUNNER" "$PLIST"
plutil -insert ProgramArguments.1 -string "$PID_FILE" "$PLIST"
plutil -replace WorkingDirectory -string "$CANARY_ROOT" "$PLIST"
plutil -replace StandardOutPath -string "$CANARY_ROOT/stdout.log" "$PLIST"
plutil -replace StandardErrorPath -string "$CANARY_ROOT/stderr.log" "$PLIST"
plutil -replace ThrottleInterval -integer 1 "$PLIST"
plutil -lint "$PLIST" >/dev/null
[[ "$(plutil -extract KeepAlive raw -o - "$PLIST")" == "true" ]] || {
  printf '[spotter-launchd-canary] template does not require restart after exit\n' >&2
  exit 1
}

launchctl bootstrap "$DOMAIN" "$PLIST"
LOADED=1
if ! FIRST_PID="$(wait_for_running_pid)"; then
  printf '[spotter-launchd-canary] disposable agent did not reach running state\n' >&2
  launchctl print "$TARGET" >&2 || true
  if [[ -s "$CANARY_ROOT/stderr.log" ]]; then
    printf '[spotter-launchd-canary] stderr follows\n' >&2
    sed -n '1,20p' "$CANARY_ROOT/stderr.log" >&2
  fi
  exit 1
fi

FIRST_PID="$(running_pid)" || {
  printf '[spotter-launchd-canary] disposable agent stopped before crash injection\n' >&2
  exit 1
}
if ! kill -KILL "$FIRST_PID"; then
  printf '[spotter-launchd-canary] could not terminate the disposable agent\n' >&2
  exit 1
fi
if ! SECOND_PID="$(wait_for_running_pid "$FIRST_PID")"; then
  printf '[spotter-launchd-canary] disposable agent did not restart after SIGKILL\n' >&2
  launchctl print "$TARGET" >&2 || true
  exit 1
fi
[[ "$SECOND_PID" != "$FIRST_PID" ]] || {
  printf '[spotter-launchd-canary] disposable agent reused the terminated pid\n' >&2
  exit 1
}

launchctl bootout --wait "$TARGET"
LOADED=0
if kill -0 "$SECOND_PID" 2>/dev/null; then
  printf '[spotter-launchd-canary] disposable process remained alive after waited bootout\n' >&2
  kill -KILL "$SECOND_PID" 2>/dev/null || true
  exit 1
fi
if launchctl print "$TARGET" >/dev/null 2>&1; then
  printf '[spotter-launchd-canary] disposable agent remained loaded after bootout\n' >&2
  exit 1
fi
printf '[spotter-launchd-canary] bootstrap, crash restart, and final bootout passed\n'
