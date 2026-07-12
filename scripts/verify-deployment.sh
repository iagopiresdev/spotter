#!/bin/sh

set -eu

fail() {
  printf '[verify-deployment] FAIL: %s\n' "$1" >&2
  exit 1
}

count_lines() {
  grep -Ec "$1" "$2" || true
}

assert_count() {
  expected="$1"
  pattern="$2"
  file="$3"
  actual="$(count_lines "$pattern" "$file")"
  [ "$actual" = "$expected" ] || fail "$file pattern $pattern count $actual, want $expected"
}

assert_present() {
  pattern="$1"
  file="$2"
  grep -Eq "$pattern" "$file" || fail "$file is missing required pattern $pattern"
}

assert_absent() {
  pattern="$1"
  file="$2"
  if grep -Eqi "$pattern" "$file"; then
    fail "$file contains forbidden pattern $pattern"
  fi
}

go_version="$(awk '$1 == "go" { print $2; exit }' go.mod)"
builder_version="$(sed -n 's/^FROM golang:\([0-9][0-9.]*\)-.*/\1/p' Dockerfile)"
[ -n "$go_version" ] || fail 'go.mod does not declare a Go version'
[ "$builder_version" = "$go_version" ] || fail "Docker Go $builder_version does not match go.mod $go_version"

assert_present '^FROM golang:1\.26\.4-alpine3\.23@sha256:[0-9a-f]{64} AS build$' Dockerfile
assert_present '^FROM alpine:3\.23\.3@sha256:[0-9a-f]{64} AS runtime$' Dockerfile
assert_present '^ARG TARGETOS$' Dockerfile
assert_present '^ARG TARGETARCH$' Dockerfile
assert_present 'go mod download github\.com/pressly/goose/v3@v3\.27\.2' Dockerfile
assert_present 'no_clickhouse no_libsql no_mssql no_mysql no_sqlite3 no_vertica no_ydb' Dockerfile
assert_present '\-X main\.version=v3\.27\.2' Dockerfile
assert_present 'COPY --from=build /etc/ssl/certs/ca-certificates\.crt /etc/ssl/certs/ca-certificates\.crt' Dockerfile
assert_present 'COPY --chmod=0555 deploy/render/service-entrypoint\.sh /usr/local/bin/spotter-service-entrypoint' Dockerfile
assert_present 'chmod -R a=rX /app/migrations' Dockerfile
assert_present 'addgroup -S -g 65532 spotter' Dockerfile
assert_present 'addgroup -S -g 1000 render' Dockerfile
assert_present 'adduser -S -D -H -u 65532 -G spotter spotter' Dockerfile
assert_present 'addgroup spotter render' Dockerfile
assert_present '^USER spotter$' Dockerfile
assert_present '^STOPSIGNAL SIGTERM$' Dockerfile
assert_present '^CMD \["/usr/local/bin/spotter-service-entrypoint", "/usr/local/bin/tracker"\]$' Dockerfile

assert_count 2 '^  - type: worker$' render.yaml
assert_present "^  generation: 'off'$" render.yaml
assert_count 2 '^    runtime: docker$' render.yaml
assert_count 2 '^    branch: main$' render.yaml
assert_count 2 '^    plan: starter$' render.yaml
assert_count 3 '^    region: virginia$' render.yaml
assert_count 2 '^    numInstances: 1$' render.yaml
assert_count 2 "^    autoDeployTrigger: 'off'$" render.yaml
assert_count 2 '^      mountPath: /var/spotter-guard$' render.yaml
assert_count 2 '^          property: connectionString$' render.yaml
assert_count 3 '^      sizeGB: 1$|^    diskSizeGB: 1$' render.yaml
assert_present '^    dockerCommand: /usr/local/bin/spotter-service-entrypoint /usr/local/bin/tracker$' render.yaml
assert_present '^    dockerCommand: /usr/local/bin/spotter-service-entrypoint /usr/local/bin/spotter-alert-entrypoint$' render.yaml
assert_present '^    postgresMajorVersion: '\''17'\''$' render.yaml
assert_present '^    connectionPool: none$' render.yaml
assert_present '^    ipAllowList: \[\]$' render.yaml
assert_present '^      - key: SPOTTER_ALERT_DRIVER$' render.yaml
assert_present '^        value: telegram$' render.yaml
assert_present '^      - key: TELEGRAM_BOT_TOKEN_FILE$' render.yaml
assert_present '^        value: /tmp/spotter-telegram-bot-token$' render.yaml
assert_present '^      - key: TELEGRAM_CHAT_ID$' render.yaml
assert_present '^        sync: false$' render.yaml
assert_count 2 '^      - key: SPOTTER_RUNTIME_ARMED$' render.yaml
assert_count 3 '^        sync: false$' render.yaml
runtime_arm_sync_count="$(awk '
  $0 == "      - key: SPOTTER_RUNTIME_ARMED" {
    if (getline > 0 && $0 == "        sync: false") {
      count++
    }
  }
  END { print count + 0 }
' render.yaml)"
[ "$runtime_arm_sync_count" = 2 ] \
  || fail "render.yaml has $runtime_arm_sync_count correctly held workers, want 2"
assert_absent 'preDeployCommand|connectionPoolString|healthCheckPath|goose|migrat' render.yaml
assert_absent '^    scaling:|storageAutoscalingEnabled:[[:space:]]+true' render.yaml
assert_absent 'key:[[:space:]]+TELEGRAM_BOT_TOKEN$' render.yaml

assert_present '^secret_file=/etc/secrets/telegram-bot-token$' deploy/render/alert-entrypoint.sh
assert_present '^runtime_file=/tmp/spotter-telegram-bot-token$' deploy/render/alert-entrypoint.sh
assert_present '^umask 077$' deploy/render/alert-entrypoint.sh
assert_present "^chmod 600 \"\\\$temporary_file\"$" deploy/render/alert-entrypoint.sh
assert_present '^exec /usr/local/bin/alert-relay$' deploy/render/alert-entrypoint.sh
assert_absent 'TELEGRAM_BOT_TOKEN=' deploy/render/alert-entrypoint.sh

assert_present '^if \[ "\$\{SPOTTER_RUNTIME_ARMED:-\}" != 1 \]; then$' deploy/render/service-entrypoint.sh
assert_present "^  trap 'exit 0' INT TERM$" deploy/render/service-entrypoint.sh
assert_present '^exec "\$@"$' deploy/render/service-entrypoint.sh

[ -x node_modules/.bin/tsx ] || fail 'Node dependencies are missing; run npm ci'
node_modules/.bin/tsx scripts/validate-render.ts render.yaml

sh -n deploy/render/alert-entrypoint.sh
sh -n deploy/render/service-entrypoint.sh
sh -n scripts/verify-container.sh
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck deploy/render/alert-entrypoint.sh deploy/render/service-entrypoint.sh \
    scripts/verify-container.sh scripts/verify-deployment.sh
fi

printf '%s\n' '[verify-deployment] deployment invariants passed'
