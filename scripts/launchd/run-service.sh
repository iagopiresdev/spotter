#!/usr/bin/env bash
# Validate private installed state, load runtime configuration, and execute one service.

set -euo pipefail

MAX_CONFIG_BYTES=16384
MAX_PG_SERVICE_FILE_BYTES=65536
MAX_TOKEN_BYTES=4096
PLUTIL=/usr/bin/plutil
STAT=/usr/bin/stat
ID=/usr/bin/id
MODE="run"
HOLD_CHILD_PID=""

die() {
  printf '[spotter-launchd] %s\n' "$1" >&2
  exit 1
}

stop_hold() {
  trap - HUP INT TERM
  if [[ -n "$HOLD_CHILD_PID" ]]; then
    kill -TERM "$HOLD_CHILD_PID" 2>/dev/null || true
    wait "$HOLD_CHILD_PID" 2>/dev/null || true
  fi
  exit 0
}

case "${1:-}" in
  --check | --require-armed)
    MODE="${1#--}"
    shift
    ;;
esac

SERVICE="${1:-}"
[[ $# -ge 1 ]] || die "expected a service name"
shift
case "$SERVICE" in
  tracker | alert-relay | spotter-cli) ;;
  *) die "unsupported service name" ;;
esac
if [[ "$SERVICE" != "spotter-cli" && $# -ne 0 ]]; then
  die "$SERVICE does not accept arguments"
fi

SCRIPT_DIR="$(cd "$(/usr/bin/dirname "${BASH_SOURCE[0]}")" && pwd -P)"
RUNTIME_ROOT="$(cd "$SCRIPT_DIR/.." && pwd -P)"
CONFIG_PATH="$RUNTIME_ROOT/config/runtime.env"
STATE_PATH="$RUNTIME_ROOT/release-state.plist"
CURRENT_RELEASE=""
PREVIOUS_RELEASE=""
BINARY_PATH=""

private_mode() {
  local path="$1"
  local mode

  mode="$($STAT -f '%Lp' "$path" 2>/dev/null)" || return 1
  [[ "$mode" =~ ^[0-7]{3,4}$ ]] || return 1
  (( (8#$mode & 8#077) == 0 ))
}

validate_private_regular_file() {
  local path="$1"
  local description="$2"
  local owner

  [[ -f "$path" && ! -L "$path" ]] || die "$description is missing or is not a regular file"
  owner="$($STAT -f '%u' "$path" 2>/dev/null)" || die "$description metadata is unavailable"
  [[ "$owner" == "$($ID -u)" ]] || die "$description must be owned by the current user"
  private_mode "$path" || die "$description must not grant group or other access"
}

validate_private_directory() {
  local path="$1"
  local description="$2"
  local owner
  local actual

  [[ -d "$path" && ! -L "$path" ]] || die "$description must be a real directory"
  actual="$(cd "$path" && pwd -P)" || die "$description is inaccessible"
  [[ "$actual" == "$path" ]] || die "$description must use a canonical path"
  owner="$($STAT -f '%u' "$path" 2>/dev/null)" || die "$description metadata is unavailable"
  [[ "$owner" == "$($ID -u)" ]] || die "$description must be owned by the current user"
  private_mode "$path" || die "$description must not grant group or other access"
}

validate_release_name() {
  [[ "$1" =~ ^[0-9]{8}T[0-9]{6}Z\.[0-9]+$ ]] || die "release state contains an invalid release identifier"
}

validate_release_directory() {
  local release="$1"
  local release_path="$RUNTIME_ROOT/releases/$release"
  local binary

  validate_private_directory "$release_path" "release directory"
  validate_private_directory "$release_path/bin" "release binary directory"
  for binary in tracker alert-relay spotter-cli; do
    validate_private_regular_file "$release_path/bin/$binary" "$binary binary"
    [[ -x "$release_path/bin/$binary" ]] || die "$binary binary is not executable"
  done
}

load_release_state() {
  local keys
  local key
  local version_count=0
  local current_count=0
  local previous_count=0
  local version

  validate_private_directory "$RUNTIME_ROOT" "runtime root"
  validate_private_directory "$RUNTIME_ROOT/releases" "release root"
  validate_private_regular_file "$STATE_PATH" "release state"
  "$PLUTIL" -lint "$STATE_PATH" >/dev/null 2>&1 || die "release state is not a valid property list"
  keys="$("$PLUTIL" -convert xml1 -o - "$STATE_PATH" 2>/dev/null | /usr/bin/sed -n 's/^[[:space:]]*<key>\([^<]*\)<\/key>[[:space:]]*$/\1/p')" || die "release state keys are unreadable"
  while IFS= read -r key; do
    case "$key" in
      Version) version_count=$((version_count + 1)) ;;
      Current) current_count=$((current_count + 1)) ;;
      Previous) previous_count=$((previous_count + 1)) ;;
      *) die "release state contains an unsupported key" ;;
    esac
  done <<<"$keys"
  [[ "$version_count" == 1 && "$current_count" == 1 && "$previous_count" -le 1 ]] || die "release state has an invalid schema"

  version="$("$PLUTIL" -extract Version raw -expect integer -o - "$STATE_PATH" 2>/dev/null)" || die "release state version is invalid"
  [[ "$version" == 1 ]] || die "release state version is unsupported"
  CURRENT_RELEASE="$("$PLUTIL" -extract Current raw -expect string -o - "$STATE_PATH" 2>/dev/null)" || die "current release is invalid"
  validate_release_name "$CURRENT_RELEASE"
  if (( previous_count == 1 )); then
    PREVIOUS_RELEASE="$("$PLUTIL" -extract Previous raw -expect string -o - "$STATE_PATH" 2>/dev/null)" || die "previous release is invalid"
    validate_release_name "$PREVIOUS_RELEASE"
    [[ "$PREVIOUS_RELEASE" != "$CURRENT_RELEASE" ]] || die "current and previous releases must differ"
  fi
  validate_release_directory "$CURRENT_RELEASE"
  [[ -z "$PREVIOUS_RELEASE" ]] || validate_release_directory "$PREVIOUS_RELEASE"
  BINARY_PATH="$RUNTIME_ROOT/releases/$CURRENT_RELEASE/bin/$SERVICE"
}

allowed_key() {
  case "$1" in
    DATABASE_URL | PGSERVICE | PGSERVICEFILE | POKEMONCENTER_US_USER_AGENT | SPOTTER_ACTOR | \
      SPOTTER_ALERT_DRIVER | SPOTTER_RUNTIME_ARMED | TARGET_REDSKY_KEY | TARGET_STORE_ID | \
      TARGET_USER_AGENT | TELEGRAM_BOT_TOKEN_FILE | TELEGRAM_CHAT_ID)
      return 0
      ;;
    *) return 1 ;;
  esac
}

load_runtime_config() {
  local line=""
  local line_number=0
  local key
  local value
  local seen_keys=":"
  local size

  validate_private_regular_file "$CONFIG_PATH" "runtime configuration"
  size="$($STAT -f '%z' "$CONFIG_PATH" 2>/dev/null)" || die "runtime configuration size is unavailable"
  [[ "$size" =~ ^[0-9]+$ ]] || die "runtime configuration size is invalid"
  (( size <= MAX_CONFIG_BYTES )) || die "runtime configuration exceeds the size limit"

  unset DATABASE_URL PGSERVICE PGSERVICEFILE POKEMONCENTER_US_USER_AGENT SPOTTER_ACTOR
  unset SPOTTER_ALERT_DRIVER SPOTTER_RUNTIME_ARMED TARGET_REDSKY_KEY TARGET_STORE_ID TARGET_USER_AGENT
  unset TELEGRAM_BOT_TOKEN_FILE TELEGRAM_CHAT_ID

  while IFS= read -r line || [[ -n "$line" ]]; do
    line_number=$((line_number + 1))
    line="${line%$'\r'}"
    [[ "$line" =~ ^[[:space:]]*$ ]] && continue
    [[ "$line" =~ ^[[:space:]]*# ]] && continue
    if [[ ! "$line" =~ ^([A-Z][A-Z0-9_]*)=(.*)$ ]]; then
      die "runtime configuration line $line_number is invalid"
    fi
    key="${BASH_REMATCH[1]}"
    value="${BASH_REMATCH[2]}"
    allowed_key "$key" || die "runtime configuration line $line_number uses an unsupported key"
    [[ "$seen_keys" != *":$key:"* ]] || die "runtime configuration line $line_number duplicates a key"
    seen_keys+="$key:"
    export "$key=$value"
  done <"$CONFIG_PATH"
}

validate_postgres_config() {
  local service_file="${PGSERVICEFILE:-}"
  local size

  [[ -n "${DATABASE_URL:-}" ]] || die "runtime configuration requires DATABASE_URL"
  [[ -n "$service_file" ]] || return 0
  [[ "$service_file" == /* ]] || die "Postgres service file must use an absolute path"
  validate_private_regular_file "$service_file" "Postgres service file"
  size="$($STAT -f '%z' "$service_file" 2>/dev/null)" || die "Postgres service file size is unavailable"
  [[ "$size" =~ ^[0-9]+$ ]] || die "Postgres service file size is invalid"
  (( size > 0 && size <= MAX_PG_SERVICE_FILE_BYTES )) || die "Postgres service file size is invalid"
}

validate_alert_config() {
  local driver="${SPOTTER_ALERT_DRIVER:-stdout}"
  local token_path
  local size

  case "$driver" in
    stdout) return 0 ;;
    telegram) ;;
    *) die "runtime configuration has an unsupported alert driver" ;;
  esac
  token_path="${TELEGRAM_BOT_TOKEN_FILE:-}"
  [[ "$token_path" == /* ]] || die "Telegram token file must use an absolute path"
  validate_private_regular_file "$token_path" "Telegram token file"
  size="$($STAT -f '%z' "$token_path" 2>/dev/null)" || die "Telegram token file size is unavailable"
  [[ "$size" =~ ^[0-9]+$ ]] || die "Telegram token file size is invalid"
  (( size > 0 && size <= MAX_TOKEN_BYTES )) || die "Telegram token file size is invalid"
  [[ -n "${TELEGRAM_CHAT_ID:-}" ]] || die "runtime configuration requires TELEGRAM_CHAT_ID for Telegram"
}

scrub_environment() {
  local name

  while IFS= read -r name; do
    case "$name" in
      DATABASE_URL | HOME | LANG | LC_ALL | LC_CTYPE | PATH | PGSERVICE | PGSERVICEFILE | \
        POKEMONCENTER_US_USER_AGENT | SPOTTER_ACTOR | SPOTTER_ALERT_DRIVER | SPOTTER_RUNTIME_ARMED | \
        TARGET_REDSKY_KEY | TARGET_STORE_ID | TARGET_USER_AGENT | TELEGRAM_BOT_TOKEN_FILE | \
        TELEGRAM_CHAT_ID | TMPDIR)
        ;;
      *) unset "$name" ;;
    esac
  done < <(compgen -e)
  PATH="/usr/bin:/bin:/usr/sbin:/sbin"
  export PATH
  while IFS= read -r name; do
    unset -f "$name"
  done < <(compgen -A function)
}

umask 077
load_release_state
load_runtime_config
if [[ "$SERVICE" != "spotter-cli" && "${SPOTTER_RUNTIME_ARMED:-}" != 1 ]]; then
  if [[ "$MODE" == "require-armed" ]]; then
    die "runtime configuration requires SPOTTER_RUNTIME_ARMED=1 before start"
  fi
  if [[ "$MODE" == "run" ]]; then
    trap stop_hold HUP INT TERM
    printf '[spotter-launchd] %s held because runtime is not armed\n' "$SERVICE"
    while :; do
      /bin/sleep 86400 &
      HOLD_CHILD_PID=$!
      wait "$HOLD_CHILD_PID" || true
      HOLD_CHILD_PID=""
    done
  fi
fi
validate_postgres_config
[[ "$SERVICE" != "alert-relay" ]] || validate_alert_config
if [[ "$MODE" == "check" || "$MODE" == "require-armed" ]]; then
  exit 0
fi

cd "$RUNTIME_ROOT"
scrub_environment
exec "$BINARY_PATH" "$@"
