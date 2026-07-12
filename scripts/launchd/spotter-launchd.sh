#!/usr/bin/env bash
# Install and manage Spotter as macOS user agents.

set -euo pipefail
umask 077

TRACKER_LABEL="dev.iagopires.spotter.tracker"
ALERT_LABEL="dev.iagopires.spotter.alert-relay"
MAX_LOG_ROTATIONS=5
START_HEALTH_ATTEMPTS=6
START_HEALTH_INTERVAL_SECONDS=1
STOP_WAIT_ATTEMPTS=450
STOP_WAIT_INTERVAL_SECONDS=0.1
BUILD_DIR=""
LOCK_HELD=0
LOCK_FILE=""

usage() {
  cat <<'USAGE'
Usage:
  spotter-launchd.sh [path options] install
  spotter-launchd.sh [path options] start [tracker|alert-relay|all]
  spotter-launchd.sh [path options] stop [tracker|alert-relay|all]
  spotter-launchd.sh [path options] restart [tracker|alert-relay|all]
  spotter-launchd.sh [path options] status [tracker|alert-relay|all]
  spotter-launchd.sh [path options] rotate-logs [tracker|alert-relay|all]
  spotter-launchd.sh [path options] cli <spotter-cli arguments>
  spotter-launchd.sh [path options] rollback
  spotter-launchd.sh [path options] uninstall

Path options:
  --runtime-root PATH       Installed binaries, runner, and private config
  --launch-agents-dir PATH  User LaunchAgents directory
  --log-dir PATH            Private service log directory

Install disables both agents and sets SPOTTER_RUNTIME_ARMED=0 without loading
them. Start requires SPOTTER_RUNTIME_ARMED=1, enables the selected agents, and
waits for persisted process health. Stop disables agents before bootout.
Uninstall preserves configuration and logs. Upgrades and rollback require
stopped agents. Log rotation retains five private archives per stream.
USAGE
}

die() {
  printf '[spotter-launchd] %s\n' "$1" >&2
  exit 1
}

cleanup() {
  [[ -z "$BUILD_DIR" ]] || rm -rf "$BUILD_DIR"
  if (( LOCK_HELD == 1 )); then
    exec 9>&-
  fi
}
trap cleanup EXIT

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
HOME_ROOT="$(cd "${HOME:?HOME is required}" && pwd -P)"
RUNTIME_ROOT="$HOME_ROOT/Library/Application Support/Spotter"
LAUNCH_AGENTS_DIR="$HOME_ROOT/Library/LaunchAgents"
LOG_DIR="$HOME_ROOT/Library/Logs/Spotter"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --runtime-root)
      [[ $# -ge 2 ]] || die "--runtime-root requires a path"
      RUNTIME_ROOT="$2"
      shift 2
      ;;
    --launch-agents-dir)
      [[ $# -ge 2 ]] || die "--launch-agents-dir requires a path"
      LAUNCH_AGENTS_DIR="$2"
      shift 2
      ;;
    --log-dir)
      [[ $# -ge 2 ]] || die "--log-dir requires a path"
      LOG_DIR="$2"
      shift 2
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *) break ;;
  esac
done

COMMAND="${1:-}"
if [[ $# -gt 0 ]]; then
  shift
fi
SERVICE="${1:-all}"

# shellcheck source=scripts/launchd/filesystem-safety.sh
source "$SCRIPT_DIR/filesystem-safety.sh"

validate_path "runtime root" "$RUNTIME_ROOT"
validate_path "LaunchAgents directory" "$LAUNCH_AGENTS_DIR"
validate_path "log directory" "$LOG_DIR"
reject_path_overlap "runtime root" "$RUNTIME_ROOT" "LaunchAgents directory" "$LAUNCH_AGENTS_DIR"
reject_path_overlap "runtime root" "$RUNTIME_ROOT" "log directory" "$LOG_DIR"
reject_path_overlap "LaunchAgents directory" "$LAUNCH_AGENTS_DIR" "log directory" "$LOG_DIR"

RUNNER_PATH="$RUNTIME_ROOT/libexec/run-service"
CONFIG_PATH="$RUNTIME_ROOT/config/runtime.env"
STATE_PATH="$RUNTIME_ROOT/release-state.plist"
LOCK_FILE="$HOME_ROOT/.spotter-launchd-operation.lock"
DOMAIN="gui/$(id -u)"

label_for() {
  case "$1" in
    tracker) printf '%s\n' "$TRACKER_LABEL" ;;
    alert-relay) printf '%s\n' "$ALERT_LABEL" ;;
    *) return 1 ;;
  esac
}

plist_for() {
  printf '%s/%s.plist\n' "$LAUNCH_AGENTS_DIR" "$(label_for "$1")"
}

template_for() {
  printf '%s/ops/launchd/%s.plist\n' "$REPO_ROOT" "$(label_for "$1")"
}

stdout_log_for() {
  printf '%s/%s.stdout.log\n' "$LOG_DIR" "$1"
}

stderr_log_for() {
  printf '%s/%s.stderr.log\n' "$LOG_DIR" "$1"
}

target_for() {
  printf '%s/%s\n' "$DOMAIN" "$(label_for "$1")"
}

assert_service() {
  case "$1" in
    tracker | alert-relay | all) ;;
    *) die "service must be tracker, alert-relay, or all" ;;
  esac
}

is_registered() {
  local service="$1"
  local status=0

  launchctl print "$(target_for "$service")" >/dev/null 2>&1 || status=$?
  (( status == 0 )) && return 0
  (( status == 113 )) && return 1
  die "cannot determine registration state for $service"
}

bootout_and_wait() {
  local service="$1"
  local command_pid
  local attempt
  local result=0

  launchctl bootout --wait "$(target_for "$service")" &
  command_pid=$!
  for ((attempt = 1; attempt <= STOP_WAIT_ATTEMPTS; attempt++)); do
    if ! kill -0 "$command_pid" 2>/dev/null; then
      wait "$command_pid" || result=$?
      return "$result"
    fi
    sleep "$STOP_WAIT_INTERVAL_SECONDS"
  done
  kill -TERM "$command_pid" 2>/dev/null || true
  wait "$command_pid" 2>/dev/null || true
  printf '[spotter-launchd] timed out waiting for %s to stop\n' "$service" >&2
  return 124
}

cleanup_failed_start() {
  local service="$1"
  local result=0

  launchctl disable "$(target_for "$service")" >/dev/null 2>&1 || result=1
  if is_registered "$service"; then
    bootout_and_wait "$service" >/dev/null 2>&1 || result=1
  fi
  return "$result"
}

fail_start() {
  local service="$1"
  local reason="$2"

  if cleanup_failed_start "$service"; then
    printf '[spotter-launchd] %s; %s is disabled and stopped\n' "$reason" "$service" >&2
    return 1
  fi
  printf '[spotter-launchd] %s; %s cleanup is incomplete\n' "$reason" "$service" >&2
  return 2
}

assert_release_change_stopped() {
  if is_registered tracker || is_registered alert-relay; then
    die "stop tracker and alert-relay before changing releases"
  fi
  launchctl disable "$(target_for tracker)" || die "failed to disable tracker before release change"
  launchctl disable "$(target_for alert-relay)" || die "failed to disable alert relay before release change"
}

# shellcheck source=scripts/launchd/release-management.sh
source "$SCRIPT_DIR/release-management.sh"

acquire_operation_lock() {
  [[ ! -L "$LOCK_FILE" ]] || die "operation lock must not be a symbolic link"
  if [[ -e "$LOCK_FILE" ]]; then
    require_private_file "$LOCK_FILE" "operation lock"
  fi
  exec 9>>"$LOCK_FILE"
  chmod 600 "$LOCK_FILE"
  require_private_file "$LOCK_FILE" "operation lock"
  if ! /usr/bin/lockf -s -t 0 9; then
    exec 9>&-
    die "another Spotter launchd operation is active"
  fi
  LOCK_HELD=1
}

install_atomic() {
  local source="$1"
  local destination="$2"
  local mode="$3"
  local temporary="${destination}.new.$$"

  cp "$source" "$temporary"
  chmod "$mode" "$temporary"
  mv -f "$temporary" "$destination"
}

force_runtime_disarmed() {
  local temporary="${CONFIG_PATH}.new.$$"

  awk '
    BEGIN { found = 0 }
    /^SPOTTER_RUNTIME_ARMED=/ {
      if (found == 0) {
        print "SPOTTER_RUNTIME_ARMED=0"
        found = 1
      }
      next
    }
    { print }
    END {
      if (found == 0) {
        print "SPOTTER_RUNTIME_ARMED=0"
      }
    }
  ' "$CONFIG_PATH" >"$temporary"
  chmod 600 "$temporary"
  mv -f "$temporary" "$CONFIG_PATH"
}

prepare_log() {
  local path="$1"

  [[ ! -L "$path" ]] || die "refusing symbolic link at log path"
  if [[ -e "$path" && ! -f "$path" ]]; then
    die "refusing non-regular file at log path"
  fi
  touch "$path"
  chmod 600 "$path"
}

render_plist() {
  local service="$1"
  local rendered

  rendered="$BUILD_DIR/$(label_for "$service").plist"

  cp "$(template_for "$service")" "$rendered"
  plutil -remove ProgramArguments "$rendered"
  plutil -insert ProgramArguments -array "$rendered"
  plutil -insert ProgramArguments.0 -string "$RUNNER_PATH" "$rendered"
  plutil -insert ProgramArguments.1 -string "$service" "$rendered"
  plutil -replace WorkingDirectory -string "$RUNTIME_ROOT" "$rendered"
  plutil -replace StandardOutPath -string "$(stdout_log_for "$service")" "$rendered"
  plutil -replace StandardErrorPath -string "$(stderr_log_for "$service")" "$rendered"
  plutil -lint "$rendered" >/dev/null
  install_atomic "$rendered" "$(plist_for "$service")" 600
}

install_services() {
  local config_template="$REPO_ROOT/ops/launchd/runtime.env.example"
  local old_current=""
  local release_id
  local release_path

  [[ "$(uname -s)" == "Darwin" ]] || die "launchd installation requires macOS"
  command -v go >/dev/null 2>&1 || die "go is required to build Spotter"
  command -v plutil >/dev/null 2>&1 || die "plutil is required to render launch agents"
  command -v launchctl >/dev/null 2>&1 || die "launchctl is required to manage user agents"
  assert_release_change_stopped

  mkdir -p "$LAUNCH_AGENTS_DIR"
  prepare_managed_directory "$RUNTIME_ROOT" ".spotter-runtime" "runtime root"
  prepare_managed_directory "$LOG_DIR" ".spotter-logs" "log directory"
  mkdir -p "$RUNTIME_ROOT/releases" "$RUNTIME_ROOT/libexec" "$RUNTIME_ROOT/config" "$RUNTIME_ROOT/secrets"
  ensure_owned_directory "$RUNTIME_ROOT" "runtime root"
  ensure_owned_directory "$RUNTIME_ROOT/releases" "release directory"
  ensure_owned_directory "$RUNTIME_ROOT/libexec" "runner directory"
  ensure_owned_directory "$RUNTIME_ROOT/config" "configuration directory"
  ensure_owned_directory "$RUNTIME_ROOT/secrets" "secrets directory"
  ensure_owned_directory "$LAUNCH_AGENTS_DIR" "LaunchAgents directory"
  ensure_owned_directory "$LOG_DIR" "log directory"
  chmod 700 "$RUNTIME_ROOT" "$RUNTIME_ROOT/releases" "$RUNTIME_ROOT/libexec" "$RUNTIME_ROOT/config" "$RUNTIME_ROOT/secrets" "$LOG_DIR"
  if [[ -e "$STATE_PATH" || -L "$STATE_PATH" ]]; then
    load_release_state
    old_current="$CURRENT_RELEASE"
  fi
  prune_release_directories

  if [[ -e "$CONFIG_PATH" || -L "$CONFIG_PATH" ]]; then
    [[ -f "$CONFIG_PATH" && ! -L "$CONFIG_PATH" ]] || die "runtime configuration must be a regular file"
    [[ "$(stat -f '%u' "$CONFIG_PATH" 2>/dev/null)" == "$(id -u)" ]] || die "runtime configuration must be owned by the current user"
  fi

  BUILD_DIR="$(mktemp -d "$RUNTIME_ROOT/.install.XXXXXX")"
  mkdir -p "$BUILD_DIR/release/bin"
  (
    cd "$REPO_ROOT"
    go build -trimpath -o "$BUILD_DIR/release/bin/tracker" ./cmd/tracker
    go build -trimpath -o "$BUILD_DIR/release/bin/alert-relay" ./cmd/alert-relay
    go build -trimpath -o "$BUILD_DIR/release/bin/spotter-cli" ./cmd/spotter-cli
  )

  chmod 700 "$BUILD_DIR/release" "$BUILD_DIR/release/bin"
  chmod 700 "$BUILD_DIR/release/bin/tracker" "$BUILD_DIR/release/bin/alert-relay" "$BUILD_DIR/release/bin/spotter-cli"
  install_atomic "$REPO_ROOT/scripts/launchd/run-service.sh" "$RUNNER_PATH" 700
  if [[ ! -e "$CONFIG_PATH" ]]; then
    install_atomic "$config_template" "$CONFIG_PATH" 600
    printf '[spotter-launchd] created %s; review it before start\n' "$CONFIG_PATH"
  else
    chmod 600 "$CONFIG_PATH"
    printf '[spotter-launchd] preserved existing runtime configuration and reset runtime arming\n'
  fi
  force_runtime_disarmed

  prepare_log "$(stdout_log_for tracker)"
  prepare_log "$(stderr_log_for tracker)"
  prepare_log "$(stdout_log_for alert-relay)"
  prepare_log "$(stderr_log_for alert-relay)"
  render_plist tracker
  render_plist alert-relay
  launchctl disable "$(target_for tracker)"
  launchctl disable "$(target_for alert-relay)"

  release_id="$(date -u +%Y%m%dT%H%M%SZ).$$"
  release_path="$RUNTIME_ROOT/releases/$release_id"
  [[ ! -e "$release_path" ]] || die "generated release already exists"
  mv "$BUILD_DIR/release" "$release_path"
  publish_release_state "$release_id" "$old_current"
  prune_release_directories
  printf '[spotter-launchd] installed release %s with agents disabled and runtime held\n' "$release_id"
}

process_name_for() {
  case "$1" in
    tracker) printf 'tracker\n' ;;
    alert-relay) printf 'alert_relay\n' ;;
    *) return 1 ;;
  esac
}

wait_for_process_health() {
  local service="$1"
  local rejected_instance="${2:-}"
  local process_name
  local attempt
  local status_args=()

  process_name="$(process_name_for "$service")"
  status_args=(spotter-cli status --require-process "$process_name" --json)
  if [[ -n "$rejected_instance" ]]; then
    status_args+=(--reject-process-instance "$rejected_instance")
  fi
  for ((attempt = 1; attempt <= START_HEALTH_ATTEMPTS; attempt++)); do
    if "$RUNNER_PATH" "${status_args[@]}" >/dev/null 2>&1; then
      return 0
    fi
    (( attempt == START_HEALTH_ATTEMPTS )) || sleep "$START_HEALTH_INTERVAL_SECONDS"
  done
  return 1
}

snapshot_process_instance() {
  local service="$1"
  local process_name
  local instance

  process_name="$(process_name_for "$service")"
  instance="$("$RUNNER_PATH" spotter-cli status --process-instance "$process_name")" || return 1
  if [[ "$instance" == "none" ]]; then
    return 0
  fi
  [[ "$instance" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || die "process instance snapshot is invalid"
  printf '%s\n' "$instance"
}

start_service() {
  local service="$1"
  local plist
  local target
  local prior_instance
  local failure_status=0

  plist="$(plist_for "$service")"
  target="$(target_for "$service")"
  [[ -x "$RUNNER_PATH" ]] || die "installed runner is unavailable; run install"
  [[ -f "$plist" && ! -L "$plist" ]] || die "$service launch agent is unavailable; run install"
  if ! "$RUNNER_PATH" --require-armed "$service"; then
    printf '[spotter-launchd] %s is not armed or its configuration is invalid\n' "$service" >&2
    return 1
  fi
  if is_registered "$service"; then
    if wait_for_process_health "$service"; then
      printf '[spotter-launchd] %s is already registered and application healthy\n' "$service"
      return 0
    fi
    printf '[spotter-launchd] %s is registered but application unhealthy\n' "$service" >&2
    return 2
  fi
  if ! prior_instance="$(snapshot_process_instance "$service")"; then
    printf '[spotter-launchd] failed to snapshot %s process identity\n' "$service" >&2
    return 1
  fi
  if ! launchctl enable "$target"; then
    fail_start "$service" "failed to enable $service" || failure_status=$?
    return "$failure_status"
  fi
  if ! launchctl bootstrap "$DOMAIN" "$plist"; then
    fail_start "$service" "failed to bootstrap $service" || failure_status=$?
    return "$failure_status"
  fi
  if ! wait_for_process_health "$service" "$prior_instance"; then
    fail_start "$service" "$service failed its persisted process-health check" || failure_status=$?
    return "$failure_status"
  fi
  printf '[spotter-launchd] started %s and verified application health\n' "$service"
}

stop_service() {
  local service="$1"
  local target
  local registered=0

  target="$(target_for "$service")"
  if is_registered "$service"; then
    registered=1
  fi
  if ! launchctl disable "$target"; then
    printf '[spotter-launchd] failed to disable %s\n' "$service" >&2
    return 1
  fi
  if (( registered == 0 )); then
    printf '[spotter-launchd] %s is disabled and unregistered\n' "$service"
    return 0
  fi
  if ! bootout_and_wait "$service"; then
    printf '[spotter-launchd] failed to stop %s\n' "$service" >&2
    return 1
  fi
  if is_registered "$service"; then
    printf '[spotter-launchd] %s remained registered after stop\n' "$service" >&2
    return 1
  fi
  printf '[spotter-launchd] disabled and stopped %s\n' "$service"
}

restart_service() {
  local service="$1"

  stop_service "$service"
  start_service "$service"
}

status_service() {
  local service="$1"
  local process_name

  if ! is_registered "$service"; then
    printf '%s: unregistered application=unhealthy\n' "$service"
    return 1
  fi
  process_name="$(process_name_for "$service")"
  if "$RUNNER_PATH" spotter-cli status --require-process "$process_name" --json >/dev/null 2>&1; then
    printf '%s: registered application=healthy\n' "$service"
    return 0
  fi
  printf '%s: registered application=unhealthy\n' "$service"
  return 1
}

prune_rotations() {
  local path="$1"
  local archives=()
  local remove_count
  local index

  shopt -s nullglob
  archives=("$path".[0-9]*)
  shopt -u nullglob
  remove_count=$(( ${#archives[@]} - MAX_LOG_ROTATIONS ))
  for ((index = 0; index < remove_count; index++)); do
    rm -f "${archives[$index]}"
  done
}

logs_have_content() {
  local service="$1"
  local path
  local found=0

  require_managed_directory "$LOG_DIR" ".spotter-logs" "log directory"
  for path in "$(stdout_log_for "$service")" "$(stderr_log_for "$service")"; do
    [[ ! -L "$path" ]] || die "refusing symbolic link at log path"
    [[ ! -e "$path" || -f "$path" ]] || die "refusing non-regular file at log path"
    [[ ! -s "$path" ]] || found=1
  done
  (( found == 1 ))
}

rotate_log_files() {
  local service="$1"
  local timestamp
  local path

  require_managed_directory "$LOG_DIR" ".spotter-logs" "log directory"
  timestamp="$(date -u +%Y%m%dT%H%M%SZ).$$"
  for path in "$(stdout_log_for "$service")" "$(stderr_log_for "$service")"; do
    [[ ! -L "$path" ]] || die "refusing symbolic link at log path"
    [[ ! -e "$path" || -f "$path" ]] || die "refusing non-regular file at log path"
    if [[ -s "$path" ]]; then
      mv "$path" "$path.$timestamp"
      chmod 600 "$path.$timestamp"
    fi
    : >"$path"
    chmod 600 "$path"
    prune_rotations "$path"
  done
  printf '[spotter-launchd] rotated %s logs\n' "$service"
}

rotate_service_logs() {
  local service="$1"
  local was_registered=0

  if logs_have_content "$service" && is_registered "$service"; then
    was_registered=1
    stop_service "$service"
  fi
  rotate_log_files "$service"
  (( was_registered == 0 )) || start_service "$service"
}

rotate_all_logs() {
  local relay_has_content=0
  local relay_was_registered=0
  local tracker_has_content=0
  local tracker_was_registered=0
  local start_result=0

  logs_have_content alert-relay && relay_has_content=1
  logs_have_content tracker && tracker_has_content=1
  if (( relay_has_content == 0 && tracker_has_content == 0 )); then
    rotate_log_files alert-relay
    rotate_log_files tracker
    return 0
  fi
  if is_registered tracker; then
    tracker_was_registered=1
    stop_service tracker
  fi
  if is_registered alert-relay; then
    relay_was_registered=1
    stop_service alert-relay
  fi
  rotate_log_files alert-relay
  rotate_log_files tracker
  if (( relay_was_registered == 1 )); then
    start_service alert-relay || return $?
  fi
  if (( tracker_was_registered == 1 )); then
    start_service tracker || start_result=$?
    if (( start_result != 0 )); then
      if (( relay_was_registered == 1 && start_result != 2 )); then
        stop_service alert-relay || true
      fi
      return "$start_result"
    fi
  fi
}

restart_all_services() {
  stop_service tracker
  stop_service alert-relay
  run_selected start_service all
}

run_selected() {
  local callback="$1"
  local service="$2"
  local result=0
  local relay_was_registered=0

  if [[ "$service" == "all" ]]; then
    if [[ "$callback" == "stop_service" ]]; then
      "$callback" tracker || return $?
      "$callback" alert-relay || return $?
    elif [[ "$callback" == "status_service" ]]; then
      "$callback" alert-relay || result=$?
      "$callback" tracker || result=$?
    elif [[ "$callback" == "start_service" ]]; then
      if is_registered alert-relay; then
        relay_was_registered=1
      fi
      "$callback" alert-relay || return $?
      "$callback" tracker || result=$?
      if (( result != 0 )); then
        if (( relay_was_registered == 0 && result != 2 )); then
          stop_service alert-relay || true
        fi
        return "$result"
      fi
    elif [[ "$callback" == "restart_service" ]]; then
      restart_all_services
    elif [[ "$callback" == "rotate_service_logs" ]]; then
      rotate_all_logs
    else
      "$callback" alert-relay
      "$callback" tracker
    fi
  else
    "$callback" "$service"
  fi
  return "$result"
}

uninstall_services() {
  if [[ -e "$RUNTIME_ROOT" || -L "$RUNTIME_ROOT" ]]; then
    require_managed_directory "$RUNTIME_ROOT" ".spotter-runtime" "runtime root"
  fi
  stop_service tracker
  stop_service alert-relay
  if [[ -e "$STATE_PATH" || -L "$STATE_PATH" ]]; then
    load_release_state
  fi
  rm -f "$(plist_for tracker)" "$(plist_for alert-relay)"
  if [[ -e "$RUNTIME_ROOT" || -L "$RUNTIME_ROOT" ]]; then
    rm -f "$STATE_PATH" "$RUNNER_PATH"
    if [[ -d "$RUNTIME_ROOT/releases" && ! -L "$RUNTIME_ROOT/releases" ]]; then
      require_private_directory "$RUNTIME_ROOT/releases" "release directory"
      rm -rf "$RUNTIME_ROOT/releases"
    fi
    rmdir "$RUNTIME_ROOT/libexec" 2>/dev/null || true
  fi
  printf '[spotter-launchd] uninstalled services; configuration and logs were preserved\n'
}

case "$COMMAND" in
  install | start | stop | restart | rotate-logs | rollback | uninstall)
    acquire_operation_lock
    ;;
esac

case "$COMMAND" in
  install)
    [[ $# -eq 0 ]] || die "install does not accept arguments"
    install_services
    ;;
  start | stop | restart | status | rotate-logs)
    [[ $# -le 1 ]] || die "$COMMAND accepts at most one service"
    assert_service "$SERVICE"
    case "$COMMAND" in
      start) run_selected start_service "$SERVICE" ;;
      stop) run_selected stop_service "$SERVICE" ;;
      restart) run_selected restart_service "$SERVICE" ;;
      status) run_selected status_service "$SERVICE" ;;
      rotate-logs) run_selected rotate_service_logs "$SERVICE" ;;
    esac
    ;;
  cli)
    [[ $# -gt 0 ]] || die "cli requires spotter-cli arguments"
    [[ -x "$RUNNER_PATH" ]] || die "installed runner is unavailable; run install"
    exec "$RUNNER_PATH" spotter-cli "$@"
    ;;
  rollback)
    [[ $# -eq 0 ]] || die "rollback does not accept arguments"
    rollback_release
    ;;
  uninstall)
    [[ $# -eq 0 ]] || die "uninstall does not accept arguments"
    uninstall_services
    ;;
  -h | --help | help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
