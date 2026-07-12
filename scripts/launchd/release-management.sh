#!/usr/bin/env bash
# Atomic release-state, recovery, pruning, and rollback helpers.

CURRENT_RELEASE=""
PREVIOUS_RELEASE=""

private_path_mode() {
  local path="$1"
  local mode

  mode="$(stat -f '%Lp' "$path" 2>/dev/null)" || return 1
  [[ "$mode" =~ ^[0-7]{3,4}$ ]] || return 1
  (( (8#$mode & 8#077) == 0 ))
}

require_private_directory() {
  local path="$1"
  local description="$2"

  ensure_owned_directory "$path" "$description"
  private_path_mode "$path" || die "$description must not grant group or other access"
}

require_private_file() {
  local path="$1"
  local description="$2"
  local owner

  [[ -f "$path" && ! -L "$path" ]] || die "$description must be a regular file"
  owner="$(stat -f '%u' "$path" 2>/dev/null)" || die "$description metadata is unavailable"
  [[ "$owner" == "$(id -u)" ]] || die "$description must be owned by the current user"
  private_path_mode "$path" || die "$description must not grant group or other access"
}

validate_release_id() {
  [[ "$1" =~ ^[0-9]{8}T[0-9]{6}Z\.[0-9]+$ ]] || die "release state contains an invalid release identifier"
}

validate_release_directory() {
  local release="$1"
  local release_path="$RUNTIME_ROOT/releases/$release"
  local binary

  validate_release_id "$release"
  require_private_directory "$release_path" "release directory"
  require_private_directory "$release_path/bin" "release binary directory"
  for binary in tracker alert-relay spotter-cli; do
    require_private_file "$release_path/bin/$binary" "$binary binary"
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

  CURRENT_RELEASE=""
  PREVIOUS_RELEASE=""
  require_private_file "$STATE_PATH" "release state"
  plutil -lint "$STATE_PATH" >/dev/null 2>&1 || die "release state is not a valid property list"
  keys="$(plutil -convert xml1 -o - "$STATE_PATH" 2>/dev/null | sed -n 's/^[[:space:]]*<key>\([^<]*\)<\/key>[[:space:]]*$/\1/p')" || die "release state keys are unreadable"
  while IFS= read -r key; do
    case "$key" in
      Version) version_count=$((version_count + 1)) ;;
      Current) current_count=$((current_count + 1)) ;;
      Previous) previous_count=$((previous_count + 1)) ;;
      *) die "release state contains an unsupported key" ;;
    esac
  done <<<"$keys"
  [[ "$version_count" == 1 && "$current_count" == 1 && "$previous_count" -le 1 ]] || die "release state has an invalid schema"

  version="$(plutil -extract Version raw -expect integer -o - "$STATE_PATH" 2>/dev/null)" || die "release state version is invalid"
  [[ "$version" == 1 ]] || die "release state version is unsupported"
  CURRENT_RELEASE="$(plutil -extract Current raw -expect string -o - "$STATE_PATH" 2>/dev/null)" || die "current release is invalid"
  validate_release_id "$CURRENT_RELEASE"
  if (( previous_count == 1 )); then
    PREVIOUS_RELEASE="$(plutil -extract Previous raw -expect string -o - "$STATE_PATH" 2>/dev/null)" || die "previous release is invalid"
    validate_release_id "$PREVIOUS_RELEASE"
    [[ "$CURRENT_RELEASE" != "$PREVIOUS_RELEASE" ]] || die "current and previous releases must differ"
  fi
  validate_release_directory "$CURRENT_RELEASE"
  [[ -z "$PREVIOUS_RELEASE" ]] || validate_release_directory "$PREVIOUS_RELEASE"
}

publish_release_state() {
  local current="$1"
  local previous="${2:-}"
  local temporary="$RUNTIME_ROOT/.release-state.new.$$"

  validate_release_directory "$current"
  if [[ -n "$previous" ]]; then
    [[ "$current" != "$previous" ]] || die "current and previous releases must differ"
    validate_release_directory "$previous"
  fi
  rm -f "$temporary"
  plutil -create xml1 "$temporary"
  plutil -insert Version -integer 1 "$temporary"
  plutil -insert Current -string "$current" "$temporary"
  [[ -z "$previous" ]] || plutil -insert Previous -string "$previous" "$temporary"
  chmod 600 "$temporary"
  require_private_file "$temporary" "candidate release state"
  mv -f "$temporary" "$STATE_PATH"
  load_release_state
  [[ "$CURRENT_RELEASE" == "$current" && "$PREVIOUS_RELEASE" == "$previous" ]] || die "committed release state did not validate"
}

prune_release_directories() {
  local release_path
  local release_name

  if [[ -e "$STATE_PATH" || -L "$STATE_PATH" ]]; then
    load_release_state
  else
    CURRENT_RELEASE=""
    PREVIOUS_RELEASE=""
  fi
  for release_path in "$RUNTIME_ROOT/releases"/*; do
    [[ -e "$release_path" || -L "$release_path" ]] || break
    release_name="${release_path##*/}"
    validate_release_id "$release_name"
    [[ -d "$release_path" && ! -L "$release_path" ]] || die "release path must be a real directory"
    if [[ "$release_name" != "$CURRENT_RELEASE" && "$release_name" != "$PREVIOUS_RELEASE" ]]; then
      require_private_directory "$release_path" "orphaned release directory"
      rm -rf "$release_path"
    fi
  done
}

rollback_release() {
  local old_current
  local old_previous

  command -v launchctl >/dev/null 2>&1 || die "launchctl is required to manage user agents"
  require_managed_directory "$RUNTIME_ROOT" ".spotter-runtime" "runtime root"
  assert_release_change_stopped
  load_release_state
  old_current="$CURRENT_RELEASE"
  old_previous="$PREVIOUS_RELEASE"
  [[ -n "$old_previous" ]] || die "previous release is unavailable"

  publish_release_state "$old_previous" "$old_current"
  if ! "$RUNNER_PATH" --check tracker ||
    ! "$RUNNER_PATH" --check alert-relay ||
    ! "$RUNNER_PATH" --check spotter-cli; then
    publish_release_state "$old_current" "$old_previous"
    printf '[spotter-launchd] previous release validation failed; current release was restored\n' >&2
    return 1
  fi
  printf '[spotter-launchd] rolled back to %s; agents remain disabled and stopped\n' "$old_previous"
}
