#!/usr/bin/env bash
# Path confinement and managed-directory helpers sourced by spotter-launchd.sh.

validate_path() {
  local name="$1"
  local path="$2"
  local ancestor="$path"
  local actual

  [[ "$path" == /* ]] || die "$name must be an absolute path"
  [[ "$path" != *$'\n'* && "$path" != *$'\r'* ]] || die "$name contains an unsupported character"
  [[ "$path" != "$HOME_ROOT" && "$path" != */ ]] || die "$name must be a canonical descendant of HOME"
  [[ "$path" == "$HOME_ROOT/"* ]] || die "$name must be a descendant of HOME"
  case "$path" in
    *//* | */./* | */../* | */. | */..) die "$name must not contain empty, dot, or parent segments" ;;
  esac
  while [[ ! -e "$ancestor" && ! -L "$ancestor" ]]; do
    ancestor="${ancestor%/*}"
  done
  [[ -d "$ancestor" && ! -L "$ancestor" ]] || die "$name has an unsafe existing ancestor"
  actual="$(cd "$ancestor" && pwd -P)" || die "$name existing ancestor is inaccessible"
  [[ "$actual" == "$ancestor" ]] || die "$name existing ancestor is not canonical"
}

reject_path_overlap() {
  local first_name="$1"
  local first_path="$2"
  local second_name="$3"
  local second_path="$4"

  if [[ "$first_path" == "$second_path" || "$first_path" == "$second_path/"* || "$second_path" == "$first_path/"* ]]; then
    die "$first_name and $second_name must not overlap"
  fi
}

ensure_owned_directory() {
  local path="$1"
  local description="$2"
  local owner
  local actual

  [[ -d "$path" && ! -L "$path" ]] || die "$description must be a real directory"
  actual="$(cd "$path" && pwd -P)" || die "$description is inaccessible"
  [[ "$actual" == "$path" ]] || die "$description must use a canonical path"
  owner="$(stat -f '%u' "$path" 2>/dev/null)" || die "$description metadata is unavailable"
  [[ "$owner" == "$(id -u)" ]] || die "$description must be owned by the current user"
}

require_managed_directory() {
  local path="$1"
  local marker_name="$2"
  local description="$3"
  local marker="$path/$marker_name"
  local owner
  local mode

  ensure_owned_directory "$path" "$description"
  [[ -f "$marker" && ! -L "$marker" ]] || die "$description is missing its Spotter ownership marker"
  owner="$(stat -f '%u' "$marker" 2>/dev/null)" || die "$description marker metadata is unavailable"
  mode="$(stat -f '%Lp' "$marker" 2>/dev/null)" || die "$description marker metadata is unavailable"
  [[ "$owner" == "$(id -u)" && "$mode" == "600" ]] || die "$description ownership marker is unsafe"
  [[ "$(<"$marker")" == "spotter-launchd-v1" ]] || die "$description ownership marker is invalid"
}

prepare_managed_directory() {
  local path="$1"
  local marker_name="$2"
  local description="$3"
  local marker="$path/$marker_name"
  local temporary

  if [[ -e "$path" || -L "$path" ]]; then
    ensure_owned_directory "$path" "$description"
    if [[ -e "$marker" || -L "$marker" ]]; then
      require_managed_directory "$path" "$marker_name" "$description"
      return 0
    fi
    [[ -z "$(find "$path" -mindepth 1 -maxdepth 1 -print -quit)" ]] || die "$description is not empty and has no Spotter ownership marker"
  else
    mkdir -p "$path"
    ensure_owned_directory "$path" "$description"
  fi

  temporary="${marker}.new.$$"
  printf 'spotter-launchd-v1\n' >"$temporary"
  chmod 600 "$temporary"
  mv -f "$temporary" "$marker"
}
