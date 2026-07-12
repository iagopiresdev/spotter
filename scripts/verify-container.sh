#!/bin/sh

set -eu

run_id="$$"
image="spotter:deployment-verify-$run_id"
container="spotter-deployment-verify-$run_id"
secret_volume="spotter-secret-verify-$run_id"
runtime_volume="spotter-runtime-verify-$run_id"

fail() {
  printf '[verify-container] FAIL: %s\n' "$1" >&2
  exit 1
}

wait_for_exit() {
  timeout_seconds="$1"
  elapsed_seconds=0
  while [ "$(docker inspect --format '{{.State.Running}}' "$container")" = true ]; do
    if [ "$elapsed_seconds" -ge "$timeout_seconds" ]; then
      fail "container did not exit within ${timeout_seconds}s"
    fi
    sleep 1
    elapsed_seconds=$((elapsed_seconds + 1))
  done
}

remove_test_container() {
  docker rm "$container" >/dev/null
}

assert_held() {
  arm_value="$1"
  docker run --platform linux/amd64 --detach --name "$container" \
    -e "SPOTTER_RUNTIME_ARMED=$arm_value" \
    "$image" /usr/local/bin/spotter-service-entrypoint \
    sh -c 'printf "%s\n" service-command-ran; exit 23' >/dev/null
  sleep 1
  if [ "$(docker inspect --format '{{.State.Running}}' "$container")" != true ]; then
    held_output="$(docker logs "$container" 2>&1)"
    fail "arm value $arm_value executed the service command: $held_output"
  fi

  held_output="$(docker logs "$container" 2>&1)"
  case "$held_output" in
    *runtime_held*) ;;
    *) fail "arm value $arm_value did not report the hold state" ;;
  esac
  case "$held_output" in
    *service-command-ran*|*database_url_missing*|*telegram_token*)
      fail "arm value $arm_value reached a held runtime dependency"
      ;;
  esac

  docker stop --time 5 "$container" >/dev/null
  held_status="$(docker inspect --format '{{.State.ExitCode}}' "$container")"
  [ "$held_status" -eq 0 ] || fail "held container exit $held_status after TERM, want 0"
  remove_test_container
}

cleanup() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  docker volume rm -f "$secret_volume" "$runtime_volume" >/dev/null 2>&1 || true
  docker image rm -f "$image" >/dev/null 2>&1 || true
}

trap cleanup EXIT HUP INT TERM

command -v docker >/dev/null 2>&1 || fail 'docker not found on PATH'

docker build --platform linux/amd64 --pull --tag "$image" .

config="$(docker image inspect "$image" \
  --format '{{.Os}}|{{.Architecture}}|{{.Config.User}}|{{json .Config.Entrypoint}}|{{json .Config.Cmd}}|{{.Config.StopSignal}}')"
expected_config='linux|amd64|spotter|null|["/usr/local/bin/spotter-service-entrypoint","/usr/local/bin/tracker"]|SIGTERM'
[ "$config" = "$expected_config" ] || fail "image config $config, want $expected_config"

identity="$(docker run --platform linux/amd64 --rm --name "$container" "$image" sh -c \
  'printf "%s|%s\n" "$(id -u)" "$(id -G)"')"
uid="${identity%%|*}"
groups="${identity#*|}"
[ "$uid" = 65532 ] || fail "runtime uid $uid, want 65532"
case " $groups " in
  *' 1000 '*) ;;
  *) fail "runtime groups $groups do not include 1000" ;;
esac

docker run --platform linux/amd64 --rm --name "$container" "$image" \
  sh -c 'test -s /etc/ssl/certs/ca-certificates.crt'

docker run --platform linux/amd64 --rm --name "$container" "$image" \
  /usr/local/bin/spotter-cli --help >/dev/null

goose_version="$(docker run --platform linux/amd64 --rm --name "$container" \
  "$image" /usr/local/bin/goose -version 2>&1)"
case "$goose_version" in
  *'goose version: v3.27.2'*) ;;
  *) fail 'image Goose version is not v3.27.2' ;;
esac
docker run --platform linux/amd64 --rm --name "$container" "$image" /usr/local/bin/goose \
  -env=none -dir /app/migrations validate >/dev/null

assert_held 0
assert_held true

docker run --platform linux/amd64 --detach --name "$container" \
  -e SPOTTER_RUNTIME_ARMED=1 "$image" >/dev/null
wait_for_exit 10
tracker_status="$(docker inspect --format '{{.State.ExitCode}}' "$container")"
tracker_output="$(docker logs "$container" 2>&1)"
[ "$tracker_status" -eq 1 ] || fail "armed tracker exit $tracker_status, want 1"
case "$tracker_output" in
  *database_url_missing*) ;;
  *) fail 'armed image command did not reach the tracker' ;;
esac
remove_test_container

docker volume create "$secret_volume" >/dev/null
docker volume create "$runtime_volume" >/dev/null
docker run --platform linux/amd64 --rm --name "$container" --user 0 \
  -v "$secret_volume:/seed" \
  -v "$runtime_volume:/runtime" \
  "$image" sh -c '
    printf "%s\n" verification-placeholder > /seed/telegram-bot-token
    chown 0:1000 /seed/telegram-bot-token
    chmod 0640 /seed/telegram-bot-token
    chmod 1777 /runtime
  '

docker run --platform linux/amd64 --detach --name "$container" \
  -v "$secret_volume:/etc/secrets:ro" \
  -v "$runtime_volume:/tmp" \
  -e SPOTTER_ALERT_DRIVER=telegram \
  -e SPOTTER_RUNTIME_ARMED=1 \
  -e TELEGRAM_BOT_TOKEN_FILE=/tmp/spotter-telegram-bot-token \
  "$image" /usr/local/bin/spotter-service-entrypoint \
  /usr/local/bin/spotter-alert-entrypoint >/dev/null
wait_for_exit 10
mounted_secret_status="$(docker inspect --format '{{.State.ExitCode}}' "$container")"
mounted_secret_output="$(docker logs "$container" 2>&1)"
[ "$mounted_secret_status" -eq 1 ] \
  || fail "mounted Telegram secret exit $mounted_secret_status, want 1"
case "$mounted_secret_output" in
  *alert_database_url_missing*) ;;
  *) fail 'group-readable Telegram secret did not reach the alert relay' ;;
esac
case "$mounted_secret_output" in
  *verification-placeholder*) fail 'Telegram secret content reached process output' ;;
esac
remove_test_container
docker run --platform linux/amd64 --rm --name "$container" --user 0 \
  -v "$secret_volume:/source:ro" \
  -v "$runtime_volume:/runtime:ro" \
  "$image" sh -c '
    test "$(stat -c %a /runtime/spotter-telegram-bot-token)" = 600
    cmp /source/telegram-bot-token /runtime/spotter-telegram-bot-token
  '

docker run --platform linux/amd64 --detach --name "$container" \
  -e SPOTTER_ALERT_DRIVER=telegram \
  -e SPOTTER_RUNTIME_ARMED=1 \
  -e TELEGRAM_BOT_TOKEN_FILE=/tmp/spotter-telegram-bot-token \
  "$image" /usr/local/bin/spotter-service-entrypoint \
  /usr/local/bin/spotter-alert-entrypoint >/dev/null
wait_for_exit 10
missing_secret_status="$(docker inspect --format '{{.State.ExitCode}}' "$container")"
missing_secret_output="$(docker logs "$container" 2>&1)"

[ "$missing_secret_status" -eq 1 ] \
  || fail "missing Telegram secret exit $missing_secret_status, want 1"
case "$missing_secret_output" in
  *telegram_token_secret_unavailable*) ;;
  *) fail 'missing Telegram secret did not return its stable failure code' ;;
esac
case "$missing_secret_output" in
  *'/etc/secrets/'*|*'/tmp/spotter-telegram-bot-token'*)
    fail 'missing Telegram secret output exposed a configured path'
    ;;
esac
remove_test_container

printf '%s\n' '[verify-container] deployment image checks passed'
