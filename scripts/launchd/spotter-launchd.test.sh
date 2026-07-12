#!/usr/bin/env bash
# Exercise launchd installation and lifecycle behavior without loading real agents.

set -euo pipefail

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

assert_file() {
  [[ -f "$1" ]] || fail "expected file $1"
}

assert_missing() {
  [[ ! -e "$1" && ! -L "$1" ]] || fail "expected missing path $1"
}

assert_contains() {
  [[ "$1" == *"$2"* ]] || fail "expected output to contain $2"
}

assert_mode() {
  local actual

  actual="$(stat -f '%Lp' "$1")"
  [[ "$actual" == "$2" ]] || fail "expected mode $2 for $1, got $actual"
}

assert_config_value() {
  local count

  count="$(grep -Ec "^$1=$2$" "$CONFIG")"
  [[ "$count" == 1 ]] || fail "expected one $1=$2 record"
}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MANAGER="$SCRIPT_DIR/spotter-launchd.sh"
TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/spotter-launchd-test.XXXXXX")"
TMP_ROOT="$(cd "$TMP_ROOT" && pwd -P)"
trap 'rm -rf "$TMP_ROOT"' EXIT

HOME_DIR="$TMP_ROOT/home with spaces"
FAKE_BIN="$TMP_ROOT/fake-bin"
STATE_DIR="$TMP_ROOT/launchctl-state"
DISABLED_DIR="$TMP_ROOT/launchctl-disabled"
LAUNCHCTL_LOG="$TMP_ROOT/launchctl.log"
mkdir -p "$HOME_DIR" "$FAKE_BIN" "$STATE_DIR" "$DISABLED_DIR"
HOME_DIR="$(cd "$HOME_DIR" && pwd -P)"
RUNTIME_ROOT="$HOME_DIR/runtime root"
AGENTS_DIR="$HOME_DIR/launch agents"
LOG_DIR="$HOME_DIR/private logs"

cat >"$FAKE_BIN/go" <<'FAKE_GO'
#!/usr/bin/env bash
set -euo pipefail
output=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == "-o" ]]; then
    output="$2"
    shift 2
  else
    shift
  fi
done
[[ -n "$output" ]]
if [[ -n "${FAKE_GO_BLOCK_DIR:-}" ]] && mkdir "$FAKE_GO_BLOCK_DIR/claimed" 2>/dev/null; then
  : >"$FAKE_GO_BLOCK_DIR/ready"
  while [[ ! -f "$FAKE_GO_BLOCK_DIR/release" ]]; do
    /bin/sleep 0.02
  done
fi
cat >"$output" <<'FAKE_BINARY'
#!/usr/bin/env bash
set -euo pipefail
name="${0##*/}"
if [[ "$name" == "spotter-cli" ]]; then
  printf '%s\n' "$*" >"$HOME/spotter-cli.log"
  printf '%s\n' "${SPOTTER_ACTOR:-}" >"$HOME/spotter-actor.log"
  [[ -z "${FAKE_INHERITED_MARKER:-}" ]] || : >"$HOME/inherited-environment"
  required=""
  selected_instance=""
  rejected_instance=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --require-process) required="$2"; shift 2 ;;
      --process-instance) selected_instance="$2"; shift 2 ;;
      --reject-process-instance) rejected_instance="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
  if [[ -n "$selected_instance" ]]; then
    if [[ -f "$HOME/process-instance-$selected_instance" ]]; then
      cat "$HOME/process-instance-$selected_instance"
    else
      printf 'none\n'
    fi
    exit
  fi
  if [[ -n "$required" ]]; then
    [[ -f "$HOME/process-health-$required" ]] || exit 1
    [[ -f "$HOME/process-instance-$required" ]] || exit 1
    current_instance="$(<"$HOME/process-instance-$required")"
    [[ -z "$rejected_instance" || "$current_instance" != "$rejected_instance" ]] || exit 1
  fi
  exit
fi
printf '%s\n' "$0" >"$HOME/invoked-$name"
printf '%s\n' "${SPOTTER_ACTOR:-}" >"$HOME/invoked-$name-actor"
FAKE_BINARY
chmod 700 "$output"
FAKE_GO
chmod 700 "$FAKE_BIN/go"

cat >"$FAKE_BIN/sleep" <<'FAKE_SLEEP'
#!/usr/bin/env bash
exit 0
FAKE_SLEEP
chmod 700 "$FAKE_BIN/sleep"

cat >"$FAKE_BIN/launchctl" <<'FAKE_LAUNCHCTL'
#!/usr/bin/env bash
set -euo pipefail
command="$1"
shift
printf '%s %s\n' "$command" "$*" >>"$FAKE_LAUNCHCTL_LOG"
case "$command" in
  print)
    label="${1##*/}"
    [[ "${FAKE_LAUNCHCTL_PRINT_ERROR:-}" != "all" ]] || exit 70
    [[ -f "$FAKE_LAUNCHCTL_STATE/$label" ]] || exit 113
    printf 'hostile output that callers must not parse\n'
    ;;
  disable)
    label="${1##*/}"
    [[ "${FAKE_LAUNCHCTL_DISABLE_ERROR_LABEL:-}" != "$label" ]] || exit 79
    : >"$FAKE_LAUNCHCTL_DISABLED/$label"
    ;;
  enable)
    label="${1##*/}"
    rm -f "$FAKE_LAUNCHCTL_DISABLED/$label"
    ;;
  bootstrap)
    plist="$2"
    label="$(/usr/libexec/PlistBuddy -c 'Print :Label' "$plist")"
    [[ ! -f "$FAKE_LAUNCHCTL_DISABLED/$label" ]] || exit 77
    [[ "${FAKE_LAUNCHCTL_FAIL_LABEL:-}" != "$label" ]] || exit 78
    : >"$FAKE_LAUNCHCTL_STATE/$label"
    if [[ "${FAKE_LAUNCHCTL_UNHEALTHY_LABEL:-}" != "$label" ]]; then
      counter=0
      [[ ! -f "$FAKE_LAUNCHCTL_STATE/.instance-counter" ]] || counter="$(<"$FAKE_LAUNCHCTL_STATE/.instance-counter")"
      counter=$((counter + 1))
      printf '%s\n' "$counter" >"$FAKE_LAUNCHCTL_STATE/.instance-counter"
      printf -v instance_id '11111111-1111-4111-8111-%012x' "$counter"
      case "$label" in
        *.tracker)
          : >"$HOME/process-health-tracker"
          printf '%s\n' "$instance_id" >"$HOME/process-instance-tracker"
          ;;
        *.alert-relay)
          : >"$HOME/process-health-alert_relay"
          printf '%s\n' "$instance_id" >"$HOME/process-instance-alert_relay"
          ;;
      esac
    fi
    ;;
  bootout)
    [[ "${1:-}" != "--wait" ]] || shift
    label="${1##*/}"
    [[ "${FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL:-}" != "$label" ]] || exit 80
    rm -f "$FAKE_LAUNCHCTL_STATE/$label"
    case "$label" in
      *.tracker) rm -f "$HOME/process-health-tracker" ;;
      *.alert-relay) rm -f "$HOME/process-health-alert_relay" ;;
    esac
    ;;
  *) exit 64 ;;
esac
FAKE_LAUNCHCTL
chmod 700 "$FAKE_BIN/launchctl"

run_manager_paths() {
  local runtime_root="$1"
  local agents_dir="$2"
  local log_dir="$3"
  shift 3

  HOME="$HOME_DIR" \
    PATH="$FAKE_BIN:$PATH" \
    FAKE_GO_BLOCK_DIR="${FAKE_GO_BLOCK_DIR:-}" \
    FAKE_LAUNCHCTL_STATE="$STATE_DIR" \
    FAKE_LAUNCHCTL_DISABLED="$DISABLED_DIR" \
    FAKE_LAUNCHCTL_LOG="$LAUNCHCTL_LOG" \
    FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL="${FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL:-}" \
    FAKE_LAUNCHCTL_DISABLE_ERROR_LABEL="${FAKE_LAUNCHCTL_DISABLE_ERROR_LABEL:-}" \
    FAKE_LAUNCHCTL_FAIL_LABEL="${FAKE_LAUNCHCTL_FAIL_LABEL:-}" \
    FAKE_LAUNCHCTL_PRINT_ERROR="${FAKE_LAUNCHCTL_PRINT_ERROR:-}" \
    FAKE_LAUNCHCTL_UNHEALTHY_LABEL="${FAKE_LAUNCHCTL_UNHEALTHY_LABEL:-}" \
    FAKE_INHERITED_MARKER="${FAKE_INHERITED_MARKER:-}" \
    "$MANAGER" \
    --runtime-root "$runtime_root" \
    --launch-agents-dir "$agents_dir" \
    --log-dir "$log_dir" \
    "$@"
}

run_manager() {
  run_manager_paths "$RUNTIME_ROOT" "$AGENTS_DIR" "$LOG_DIR" "$@"
}

current_release() {
  plutil -extract Current raw -expect string -o - "$RUNTIME_ROOT/release-state.plist"
}

previous_release() {
  plutil -extract Previous raw -expect string -o - "$RUNTIME_ROOT/release-state.plist"
}

run_runner() {
  HOME="$HOME_DIR" "$RUNNER" "$@"
}

if unsafe_output="$(HOME="$HOME_DIR" "$MANAGER" --runtime-root "$HOME_DIR" --launch-agents-dir "$AGENTS_DIR" --log-dir "$LOG_DIR" uninstall 2>&1)"; then
  fail "manager accepted HOME as the runtime root"
fi
assert_contains "$unsafe_output" "canonical descendant of HOME"
if overlap_output="$(run_manager_paths "$HOME_DIR/shared" "$HOME_DIR/shared/agents" "$LOG_DIR" install 2>&1)"; then
  fail "manager accepted nested managed roots"
fi
assert_contains "$overlap_output" "must not overlap"
if overlap_output="$(run_manager_paths "$HOME_DIR/overlap parent/runtime" "$AGENTS_DIR" "$HOME_DIR/overlap parent" install 2>&1)"; then
  fail "manager accepted an ancestor log root"
fi
assert_contains "$overlap_output" "must not overlap"

ADOPTED_ROOT="$HOME_DIR/existing runtime"
mkdir -p "$ADOPTED_ROOT"
: >"$ADOPTED_ROOT/operator-file"
if adopt_output="$(run_manager_paths "$ADOPTED_ROOT" "$HOME_DIR/adoption agents" "$HOME_DIR/adoption logs" install 2>&1)"; then
  fail "install adopted a nonempty runtime directory"
fi
assert_contains "$adopt_output" "has no Spotter ownership marker"
assert_file "$ADOPTED_ROOT/operator-file"

run_manager install >/dev/null
RUNNER="$RUNTIME_ROOT/libexec/run-service"
CONFIG="$RUNTIME_ROOT/config/runtime.env"
RELEASE_STATE="$RUNTIME_ROOT/release-state.plist"
TRACKER_LABEL="dev.iagopires.spotter.tracker"
ALERT_LABEL="dev.iagopires.spotter.alert-relay"
TRACKER_PLIST="$AGENTS_DIR/$TRACKER_LABEL.plist"
ALERT_PLIST="$AGENTS_DIR/$ALERT_LABEL.plist"
FIRST_RELEASE="$(current_release)"
[[ "$FIRST_RELEASE" =~ ^[0-9]{8}T[0-9]{6}Z\.[0-9]+$ ]] || fail "invalid current release identifier"
assert_file "$RUNTIME_ROOT/releases/$FIRST_RELEASE/bin/tracker"
assert_file "$RUNNER"
assert_file "$CONFIG"
assert_file "$RELEASE_STATE"
assert_missing "$RUNTIME_ROOT/current"
assert_missing "$RUNTIME_ROOT/previous"
assert_mode "$RELEASE_STATE" 600
assert_mode "$CONFIG" 600
assert_mode "$TRACKER_PLIST" 600
assert_config_value SPOTTER_RUNTIME_ARMED 0
assert_config_value SPOTTER_ACTOR local-operator
[[ "$(plutil -extract Disabled raw -o - "$TRACKER_PLIST")" == true ]] || fail "tracker plist is not disabled"
[[ "$(plutil -extract Disabled raw -o - "$ALERT_PLIST")" == true ]] || fail "alert plist is not disabled"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
if state_output="$(FAKE_LAUNCHCTL_PRINT_ERROR=all run_manager install 2>&1)"; then
  fail "install treated an indeterminate launchctl result as unregistered"
fi
assert_contains "$state_output" "cannot determine registration state"
[[ "$(current_release)" == "$FIRST_RELEASE" ]] || fail "indeterminate registration changed the release"
if grep -Eq 'DATABASE_URL|TELEGRAM|TARGET_REDSKY_KEY|EnvironmentVariables' "$TRACKER_PLIST" "$ALERT_PLIST"; then
  fail "launch agent contains runtime configuration"
fi

printf 'DATABASE_URL=postgres:///preserved?host=/tmp\nSPOTTER_ALERT_DRIVER=stdout\nSPOTTER_RUNTIME_ARMED=1\nSPOTTER_ACTOR=preserved-actor\n' >"$CONFIG"
chmod 600 "$CONFIG"
run_manager install >/dev/null
SECOND_RELEASE="$(current_release)"
[[ "$SECOND_RELEASE" != "$FIRST_RELEASE" ]] || fail "install did not create a new release"
[[ "$(previous_release)" == "$FIRST_RELEASE" ]] || fail "previous release is incorrect"
assert_config_value SPOTTER_RUNTIME_ARMED 0
assert_config_value SPOTTER_ACTOR preserved-actor
mv "$RUNTIME_ROOT/.spotter-runtime" "$RUNTIME_ROOT/.spotter-runtime.saved"
if rollback_output="$(run_manager rollback 2>&1)"; then
  fail "rollback accepted a runtime root without its ownership marker"
fi
assert_contains "$rollback_output" "missing its Spotter ownership marker"
mv "$RUNTIME_ROOT/.spotter-runtime.saved" "$RUNTIME_ROOT/.spotter-runtime"
run_manager rollback >/dev/null
[[ "$(current_release)" == "$FIRST_RELEASE" ]] || fail "rollback did not activate previous release"
[[ "$(previous_release)" == "$SECOND_RELEASE" ]] || fail "rollback did not retain replaced release"
run_manager rollback >/dev/null
[[ "$(current_release)" == "$SECOND_RELEASE" ]] || fail "second rollback did not restore latest release"

ORPHAN="$RUNTIME_ROOT/releases/20990101T000000Z.999999"
mkdir -p "$ORPHAN/bin"
chmod 700 "$ORPHAN" "$ORPHAN/bin"
run_manager install >/dev/null
THIRD_RELEASE="$(current_release)"
assert_missing "$ORPHAN"
[[ "$(previous_release)" == "$SECOND_RELEASE" ]] || fail "install did not retain previous release"
assert_missing "$RUNTIME_ROOT/releases/$FIRST_RELEASE"

printf 'DATABASE_URL=postgres:///preserved?host=/tmp\nUNKNOWN_SETTING=value\nSPOTTER_RUNTIME_ARMED=0\n' >"$CONFIG"
chmod 600 "$CONFIG"
if rollback_output="$(run_manager rollback 2>&1)"; then
  fail "rollback accepted invalid runtime configuration"
fi
assert_contains "$rollback_output" "current release was restored"
[[ "$(current_release)" == "$THIRD_RELEASE" ]] || fail "failed rollback changed current release"

printf 'DATABASE_URL=postgres:///held?host=/tmp\nSPOTTER_ALERT_DRIVER=telegram\nSPOTTER_RUNTIME_ARMED=0\nSPOTTER_ACTOR=fixture-actor\nTELEGRAM_BOT_TOKEN_FILE=%s/missing-token\nTELEGRAM_CHAT_ID=fixture\n' "$RUNTIME_ROOT/secrets" >"$CONFIG"
chmod 600 "$CONFIG"
HOME="$HOME_DIR" "$RUNNER" alert-relay >"$TMP_ROOT/held.out" 2>"$TMP_ROOT/held.err" &
held_pid=$!
for _ in {1..100}; do
  [[ -s "$TMP_ROOT/held.out" ]] && break
  /bin/sleep 0.02
done
assert_contains "$(<"$TMP_ROOT/held.out")" "held because runtime is not armed"
kill -0 "$held_pid" 2>/dev/null || fail "unarmed relay did not remain held"
held_child_pid="$(/usr/bin/pgrep -P "$held_pid" -x sleep)" || fail "unarmed relay did not start its hold child"
assert_missing "$HOME_DIR/invoked-alert-relay"
kill -TERM "$held_pid"
if ! wait "$held_pid"; then
  fail "unarmed relay did not exit cleanly on TERM"
fi
if kill -0 "$held_child_pid" 2>/dev/null; then
  kill -TERM "$held_child_pid" 2>/dev/null || true
  fail "unarmed relay left its hold child running after TERM"
fi
FAKE_INHERITED_MARKER=present run_manager cli status --json
[[ "$(<"$HOME_DIR/spotter-actor.log")" == fixture-actor ]] || fail "SPOTTER_ACTOR was not preserved"
assert_missing "$HOME_DIR/inherited-environment"

printf 'DATABASE_URL=postgres:///armed?host=/tmp\nSPOTTER_ALERT_DRIVER=stdout\nSPOTTER_RUNTIME_ARMED=1\nSPOTTER_ACTOR=fixture-actor\n' >"$CONFIG"
chmod 600 "$CONFIG"
# shellcheck disable=SC2317,SC2329 # Exported to the child runner for boundary testing.
dirname() {
  : >"$HOME/inherited-dirname-ran"
  /usr/bin/dirname "$@"
}
export -f dirname
run_runner --check tracker
unset -f dirname
assert_missing "$HOME_DIR/inherited-dirname-ran"
run_runner tracker
expected_tracker="$RUNTIME_ROOT/releases/$(current_release)/bin/tracker"
[[ "$(<"$HOME_DIR/invoked-tracker")" == "$expected_tracker" ]] || fail "runner did not execute the resolved release path"
[[ "$(<"$HOME_DIR/invoked-tracker-actor")" == fixture-actor ]] || fail "tracker did not receive SPOTTER_ACTOR"

chmod 644 "$RELEASE_STATE"
if tamper_output="$(run_runner --check tracker 2>&1)"; then fail "runner accepted permissive release state"; fi
assert_contains "$tamper_output" "release state must not grant"
chmod 600 "$RELEASE_STATE"
plutil -insert Injected -string unsafe "$RELEASE_STATE"
if tamper_output="$(run_runner --check tracker 2>&1)"; then fail "runner accepted an unknown release-state key"; fi
assert_contains "$tamper_output" "unsupported key"
plutil -remove Injected "$RELEASE_STATE"
mv "$RELEASE_STATE" "$RELEASE_STATE.real"
ln -s "${RELEASE_STATE##*/}.real" "$RELEASE_STATE"
if run_runner --check tracker >/dev/null 2>&1; then fail "runner accepted a symlinked release state"; fi
rm "$RELEASE_STATE"
mv "$RELEASE_STATE.real" "$RELEASE_STATE"
ACTIVE_RELEASE="$RUNTIME_ROOT/releases/$(current_release)"
mv "$ACTIVE_RELEASE" "$ACTIVE_RELEASE.real"
ln -s "${ACTIVE_RELEASE##*/}.real" "$ACTIVE_RELEASE"
if run_runner --check tracker >/dev/null 2>&1; then fail "runner accepted a symlinked release directory"; fi
rm "$ACTIVE_RELEASE"
mv "$ACTIVE_RELEASE.real" "$ACTIVE_RELEASE"
mv "$ACTIVE_RELEASE/bin" "$ACTIVE_RELEASE/bin.real"
ln -s bin.real "$ACTIVE_RELEASE/bin"
if run_runner --check tracker >/dev/null 2>&1; then fail "runner accepted a symlinked bin directory"; fi
rm "$ACTIVE_RELEASE/bin"
mv "$ACTIVE_RELEASE/bin.real" "$ACTIVE_RELEASE/bin"
chmod 755 "$ACTIVE_RELEASE"
if run_runner --check tracker >/dev/null 2>&1; then fail "runner accepted a permissive release directory"; fi
chmod 700 "$ACTIVE_RELEASE"
chmod 755 "$ACTIVE_RELEASE/bin/tracker"
if run_runner --check tracker >/dev/null 2>&1; then fail "runner accepted a permissive binary"; fi
chmod 700 "$ACTIVE_RELEASE/bin/tracker"
run_runner --check tracker

printf 'DATABASE_URL=postgres:///held?host=/tmp\nSPOTTER_ALERT_DRIVER=stdout\nSPOTTER_RUNTIME_ARMED=0\nSPOTTER_ACTOR=fixture-actor\n' >"$CONFIG"
chmod 600 "$CONFIG"
if run_manager start tracker >/dev/null 2>&1; then fail "start accepted an unarmed runtime"; fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"

printf 'DATABASE_URL=postgres:///armed?host=/tmp\nSPOTTER_ALERT_DRIVER=stdout\nSPOTTER_RUNTIME_ARMED=1\nSPOTTER_ACTOR=fixture-actor\n' >"$CONFIG"
chmod 600 "$CONFIG"
printf '00000000-0000-4000-8000-000000000001\n' >"$HOME_DIR/process-instance-tracker"
: >"$HOME_DIR/process-health-tracker"
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" run_manager start tracker >/dev/null 2>&1; then
  fail "start accepted a bootstrapped process without persisted health"
fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" \
  FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL="$TRACKER_LABEL" \
  run_manager start tracker >/dev/null 2>&1; then
  fail "start ignored failed bootout cleanup"
fi
assert_file "$STATE_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
run_manager stop tracker >/dev/null
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" \
  FAKE_LAUNCHCTL_DISABLE_ERROR_LABEL="$TRACKER_LABEL" \
  run_manager start tracker >/dev/null 2>&1; then
  fail "start ignored failed disable cleanup"
fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_missing "$DISABLED_DIR/$TRACKER_LABEL"
run_manager stop tracker >/dev/null
if FAKE_LAUNCHCTL_FAIL_LABEL="$ALERT_LABEL" run_manager start alert-relay >/dev/null 2>&1; then
  fail "start ignored a bootstrap failure"
fi
assert_missing "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" \
  FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL="$TRACKER_LABEL" \
  run_manager start all >/dev/null 2>&1; then
  fail "start all ignored incomplete tracker cleanup"
fi
assert_file "$STATE_DIR/$TRACKER_LABEL"
assert_file "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
run_manager stop all >/dev/null
: >"$STATE_DIR/$TRACKER_LABEL"
printf '00000000-0000-4000-8000-000000000002\n' >"$HOME_DIR/process-instance-tracker"
rm -f "$HOME_DIR/process-health-tracker"
if run_manager start all >/dev/null 2>&1; then
  fail "start all accepted an already registered unhealthy tracker"
fi
assert_file "$STATE_DIR/$TRACKER_LABEL"
assert_file "$STATE_DIR/$ALERT_LABEL"
run_manager stop all >/dev/null
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" run_manager start all >/dev/null 2>&1; then
  fail "start all accepted an unhealthy tracker"
fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_missing "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"

run_manager start all >/dev/null
assert_file "$STATE_DIR/$TRACKER_LABEL"
assert_file "$STATE_DIR/$ALERT_LABEL"
if FAKE_LAUNCHCTL_BOOTOUT_ERROR_LABEL="$TRACKER_LABEL" run_manager stop all >/dev/null 2>&1; then
  fail "stop all ignored incomplete tracker shutdown"
fi
assert_file "$STATE_DIR/$TRACKER_LABEL"
assert_file "$STATE_DIR/$ALERT_LABEL"
run_manager stop all >/dev/null
run_manager start all >/dev/null
status_output="$(run_manager status all)"
assert_contains "$status_output" "alert-relay: registered application=healthy"
assert_contains "$status_output" "tracker: registered application=healthy"
assert_contains "$(<"$HOME_DIR/spotter-cli.log")" "--require-process"
if install_output="$(run_manager install 2>&1)"; then fail "install replaced a registered release"; fi
assert_contains "$install_output" "stop tracker and alert-relay"
if rollback_output="$(run_manager rollback 2>&1)"; then fail "rollback replaced a registered release"; fi
assert_contains "$rollback_output" "stop tracker and alert-relay"

if FAKE_LAUNCHCTL_FAIL_LABEL="$ALERT_LABEL" run_manager restart all >/dev/null 2>&1; then
  fail "restart all ignored an alert relay restart failure"
fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_missing "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
run_manager start all >/dev/null
printf 'alert output\n' >"$LOG_DIR/alert-relay.stdout.log"
if FAKE_LAUNCHCTL_UNHEALTHY_LABEL="$TRACKER_LABEL" run_manager rotate-logs all >/dev/null 2>&1; then
  fail "rotate all ignored an unhealthy tracker restart"
fi
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_missing "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
run_manager start all >/dev/null

rm -f "$HOME_DIR/process-health-tracker"
if status_output="$(run_manager status tracker 2>&1)"; then fail "status accepted missing application health"; fi
assert_contains "$status_output" "registered application=unhealthy"
: >"$HOME_DIR/process-health-tracker"
printf 'tracker output\n' >"$LOG_DIR/tracker.stdout.log"
run_manager rotate-logs tracker >/dev/null
shopt -s nullglob
tracker_archives=("$LOG_DIR/tracker.stdout.log".[0-9]*)
shopt -u nullglob
[[ ${#tracker_archives[@]} -eq 1 ]] || fail "expected one tracker log archive"
assert_mode "${tracker_archives[0]}" 600
run_manager stop all >/dev/null
assert_missing "$STATE_DIR/$TRACKER_LABEL"
assert_missing "$STATE_DIR/$ALERT_LABEL"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
grep -q "^bootout --wait gui/$(id -u)/$TRACKER_LABEL$" "$LAUNCHCTL_LOG" || fail "tracker stop did not request waited bootout"
grep -q "^bootout --wait gui/$(id -u)/$ALERT_LABEL$" "$LAUNCHCTL_LOG" || fail "alert stop did not request waited bootout"

BLOCK_DIR="$TMP_ROOT/block-go"
mkdir "$BLOCK_DIR"
FAKE_GO_BLOCK_DIR="$BLOCK_DIR" run_manager install >"$TMP_ROOT/concurrent-install.out" 2>&1 &
install_pid=$!
for _ in {1..100}; do
  [[ -f "$BLOCK_DIR/ready" ]] && break
  /bin/sleep 0.02
done
assert_file "$BLOCK_DIR/ready"
if lock_output="$(run_manager stop tracker 2>&1)"; then fail "concurrent mutation bypassed the operation lock"; fi
assert_contains "$lock_output" "operation is active"
: >"$BLOCK_DIR/release"
wait "$install_pid" || fail "blocked install failed"
LOCK_FILE="$HOME_DIR/.spotter-launchd-operation.lock"
assert_file "$LOCK_FILE"
assert_mode "$LOCK_FILE" 600
run_manager stop tracker >/dev/null
assert_file "$LOCK_FILE"
mv "$LOCK_FILE" "$LOCK_FILE.real"
ln -s "${LOCK_FILE##*/}.real" "$LOCK_FILE"
if lock_output="$(run_manager stop tracker 2>&1)"; then fail "operation lock accepted a symbolic link"; fi
assert_contains "$lock_output" "must not be a symbolic link"
rm "$LOCK_FILE"
mv "$LOCK_FILE.real" "$LOCK_FILE"

run_manager uninstall >/dev/null
run_manager uninstall >/dev/null
assert_missing "$RELEASE_STATE"
assert_missing "$RUNTIME_ROOT/releases"
assert_missing "$RUNNER"
assert_missing "$TRACKER_PLIST"
assert_missing "$ALERT_PLIST"
assert_file "$DISABLED_DIR/$TRACKER_LABEL"
assert_file "$DISABLED_DIR/$ALERT_LABEL"
assert_file "$CONFIG"
assert_file "${tracker_archives[0]}"

printf 'spotter launchd tests passed\n'
