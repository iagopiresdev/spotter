#!/usr/bin/env bash
# Build and supervise Spotter's local tracker and alert relay.

set -euo pipefail

SHUTDOWN_TIMEOUT_S="${SHUTDOWN_TIMEOUT_S:-5}"
TRACKER_CMD="${SPOTTER_TRACKER_CMD:-./cmd/tracker}"
RELAY_CMD="${SPOTTER_ALERT_RELAY_CMD:-${SPOTTER_EVENTBUS_RELAY_CMD:-./cmd/alert-relay}}"
BUILD_DIR=""
TRACKER_PID=""
RELAY_PID=""

if [[ ! "$SHUTDOWN_TIMEOUT_S" =~ ^[1-9][0-9]*$ ]]; then
  printf '[dev] invalid SHUTDOWN_TIMEOUT_S: %q\n' "$SHUTDOWN_TIMEOUT_S" >&2
  exit 2
fi

log() { printf '[dev] %s\n' "$1"; }

# shellcheck disable=SC2329 # Invoked by the EXIT trap through cleanup.
stop_process() {
  local pid="$1"
  local name="$2"
  local second

  [[ -n "$pid" ]] || return 0
  if ! kill -0 "$pid" 2>/dev/null; then
    wait "$pid" 2>/dev/null || true
    return 0
  fi

  kill -TERM "$pid" 2>/dev/null || true
  for ((second = 0; second < SHUTDOWN_TIMEOUT_S; second++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" 2>/dev/null || true
      return 0
    fi
    sleep 1
  done

  log "$name did not stop within ${SHUTDOWN_TIMEOUT_S}s; sending SIGKILL"
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

# shellcheck disable=SC2329 # Registered as the EXIT trap below.
cleanup() {
  local exit_status=$?
  local child_pid
  trap - EXIT
  trap '' INT TERM
  set +e
  stop_process "$TRACKER_PID" "tracker"
  stop_process "$RELAY_PID" "alert relay"
  # A signal can run this trap after a child is spawned but before $! is saved.
  # Bash registers that child as a job first, so reap any still-running job that
  # was not reached through the named PID variables above.
  while IFS= read -r child_pid; do
    stop_process "$child_pid" "startup child"
  done < <(jobs -pr)
  [[ -z "$BUILD_DIR" ]] || rm -rf "$BUILD_DIR"
  return "$exit_status"
}

wait_at_tracker_spawn_barrier() {
  local child_pid="$1"
  local barrier_file="${SPOTTER_DEV_TEST_TRACKER_SPAWN_BARRIER_FILE:-}"

  [[ -n "$barrier_file" ]] || return 0
  printf 'supervisor=%s\nrelay=%s\ntracker=%s\n' \
    "$$" "$RELAY_PID" "$child_pid" >"$barrier_file"
  while [[ ! -e "${barrier_file}.release" ]]; do
    sleep 0.05
  done
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

command -v go >/dev/null 2>&1 || {
  printf '[dev] go not found on PATH\n' >&2
  exit 1
}
[[ -n "${DATABASE_URL:-}" ]] || {
  printf '[dev] DATABASE_URL is required\n' >&2
  exit 1
}

umask 077
BUILD_DIR="$(mktemp -d "${TMPDIR:-/tmp}/spotter-dev.XXXXXX")"
TRACKER_BIN="$BUILD_DIR/tracker"
RELAY_BIN="$BUILD_DIR/alert-relay"

log "building tracker and alert relay"
go build -o "$TRACKER_BIN" "$TRACKER_CMD"
go build -o "$RELAY_BIN" "$RELAY_CMD"

"$RELAY_BIN" &
RELAY_PID=$!
"$TRACKER_BIN" &
wait_at_tracker_spawn_barrier "$!"
TRACKER_PID=$!

if [[ -n "${SPOTTER_DEV_PID_FILE:-}" ]]; then
  printf 'supervisor=%s\nrelay=%s\ntracker=%s\n' \
    "$$" "$RELAY_PID" "$TRACKER_PID" >"$SPOTTER_DEV_PID_FILE"
fi
log "started alert relay pid=$RELAY_PID and tracker pid=$TRACKER_PID"

while kill -0 "$RELAY_PID" 2>/dev/null && kill -0 "$TRACKER_PID" 2>/dev/null; do
  sleep 0.2
done

if ! kill -0 "$RELAY_PID" 2>/dev/null; then
  if wait "$RELAY_PID"; then
    peer_status=0
  else
    peer_status=$?
  fi
  log "alert relay exited with status $peer_status; stopping tracker"
else
  if wait "$TRACKER_PID"; then
    peer_status=0
  else
    peer_status=$?
  fi
  log "tracker exited with status $peer_status; stopping alert relay"
fi
exit "$peer_status"
