#!/usr/bin/env bash
# Disposable Postgres and process-level verification for Spotter.

set -euo pipefail

CONNECT_TIMEOUT_S="${CONNECT_TIMEOUT_S:-3}"
BOOT_TIMEOUT_S="${BOOT_TIMEOUT_S:-10}"
SHUTDOWN_TIMEOUT_S="${SHUTDOWN_TIMEOUT_S:-5}"
RELAY_CONSUMER_NAME="spotter.diagnostic-relay.v1"
PGHOST="${PGHOST:-/tmp}"
PGPORT="${PGPORT:-5432}"
PGUSER="${PGUSER:-$(id -un)}"
PGDATABASE="postgres"
export PGHOST PGPORT PGUSER PGDATABASE

VERIFY_DB_NAME="${VERIFY_DB_NAME:-spotter_verify_$$_${RANDOM}_$(date +%s)}"
if [[ ! "$VERIFY_DB_NAME" =~ ^spotter_verify_[a-zA-Z0-9_]+$ ]]; then
  printf '[verify-live] FAIL: unsafe VERIFY_DB_NAME %q\n' "$VERIFY_DB_NAME" >&2
  exit 1
fi

GOOSE_BIN="${GOOSE_BIN:-}"
if [[ -z "$GOOSE_BIN" ]]; then
  if command -v goose >/dev/null 2>&1; then
    GOOSE_BIN="$(command -v goose)"
  else
    GOOSE_BIN="$(go env GOPATH)/bin/goose"
  fi
fi

log() { printf '[verify-live] %s\n' "$1"; }
fail() { printf '[verify-live] FAIL: %s\n' "$1" >&2; exit 1; }

command -v psql >/dev/null 2>&1 || fail "psql not found on PATH"
command -v dropdb >/dev/null 2>&1 || fail "dropdb not found on PATH"
command -v go >/dev/null 2>&1 || fail "go not found on PATH"
[[ -x "$GOOSE_BIN" ]] || fail "goose not found; run make setup"

TRACKER_PID=""
TRACKER_BIN=""
TRACKER_LOG=""
SECOND_TRACKER_PID=""
SECOND_TRACKER_LOG=""
RELAY_PID=""
RELAY_BIN=""
RELAY_LOG=""
DEV_SUPERVISOR_PID=""
DEV_RELAY_PID=""
DEV_TRACKER_PID=""
DEV_LOG=""
DEV_PID_FILE=""
DEV_SPAWN_BARRIER_FILE=""
DB_CREATED=0

# shellcheck source=scripts/verify-live-helpers.sh
source scripts/verify-live-helpers.sh
# shellcheck source=scripts/verify-live-migrations.sh
source scripts/verify-live-migrations.sh

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

log "checking Postgres reachability"
if ! PGCONNECT_TIMEOUT="$CONNECT_TIMEOUT_S" \
  psql -X -v ON_ERROR_STOP=1 -d postgres -tAc 'SELECT 1' >/dev/null 2>&1; then
  fail "Postgres is not reachable with the configured PGHOST, PGPORT, and PGUSER"
fi

existing_db="$(psql -X -v ON_ERROR_STOP=1 -d postgres -tAc \
  "SELECT 1 FROM pg_database WHERE datname = '$VERIFY_DB_NAME';")"
if [[ "$existing_db" == "1" ]]; then
  fail "disposable database already exists; refusing to reuse $VERIFY_DB_NAME"
fi

log "creating disposable database $VERIFY_DB_NAME"
psql -X -v ON_ERROR_STOP=1 -d postgres -c "CREATE DATABASE \"$VERIFY_DB_NAME\";" >/dev/null
DB_CREATED=1

VERIFY_DATABASE_DSN="host=$PGHOST port=$PGPORT user=$PGUSER dbname=$VERIFY_DB_NAME sslmode=disable connect_timeout=$CONNECT_TIMEOUT_S"
export DATABASE_URL="$VERIFY_DATABASE_DSN"

log "running migrations through the legacy event schema"
GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
  "$GOOSE_BIN" -dir migrations up-to 2 >/dev/null

psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" <<'SQL' >/dev/null
INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
SELECT 'retry-scheduled',
       jsonb_build_object(
           'event_id', gen_random_uuid()::TEXT,
           'type', 'retry-scheduled',
           'ts_ms', floor(extract(epoch FROM clock_timestamp()) * 1000)::BIGINT,
           'trace_id', '__verify_legacy_retry__',
           'idempotency_key', NULL,
           'attempt_id', 1,
           'next_attempt_at_ms', floor(extract(epoch FROM clock_timestamp() + interval '1 minute') * 1000)::BIGINT,
           'escalation_action', 'none',
           'bucket_slug', 'retailer_429'
       ),
       NULL,
       '__verify_legacy_retry__';

INSERT INTO consumer_offsets (consumer_name, last_event_id)
SELECT '__verify_pre_v3_offset__', id
  FROM event_log
 WHERE trace_id = '__verify_legacy_retry__';
SQL

prepare_migration_regression_state
retailer_monitors_seeded="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT
       (SELECT rate_limit_hint = '30s'
               AND region = 'US'
               AND posture_ref = 'docs/retailers/pokemoncenter_us.md'
          FROM retailers WHERE slug = 'pokemoncenter_us')
       AND
	       (SELECT rate_limit_hint = '8s'
	               AND region = 'US'
	               AND posture_ref = 'docs/retailers/target.md'
	          FROM retailers WHERE slug = 'target')
	       AND EXISTS (
	         SELECT 1
	           FROM information_schema.columns
	          WHERE table_schema = 'public'
	            AND table_name = 'sku_allowlist'
	            AND column_name = 'enabled'
	            AND is_nullable = 'NO'
	       );")"
[[ "$retailer_monitors_seeded" == "t" ]] || fail "migration did not seed both retailer monitors"

check_initial_monitor_baseline

legacy_retry_repaired="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT payload_json->>'bucket_slug' = 'retailer_429'
          AND idempotency_key = payload_json->>'idempotency_key'
          AND idempotency_key LIKE 'legacy:retry-scheduled:event:%'
     FROM event_log
    WHERE trace_id = '__verify_legacy_retry__';")"
[[ "$legacy_retry_repaired" == "t" ]] || fail "migration did not repair the legacy retry event"

legacy_offset_reset="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT last_event_id = 0
          AND last_event_id_fence = 0
          AND failing_event_id IS NULL
          AND failure_count = 0
          AND failure_first_seen IS NULL
          AND last_failure_code IS NULL
     FROM consumer_offsets
    WHERE consumer_name = '__verify_pre_v3_offset__';")"
[[ "$legacy_offset_reset" == "t" ]] || fail "migration did not reset the pre-v3 consumer offset"

legacy_event_id="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT id FROM event_log WHERE trace_id = '__verify_legacy_retry__';")"
[[ "$legacy_event_id" =~ ^[1-9][0-9]*$ ]] || fail "legacy retry event has an invalid id"
if psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
  "UPDATE consumer_offsets
      SET last_event_id = $legacy_event_id
    WHERE consumer_name = '__verify_pre_v3_offset__';" >/dev/null 2>&1; then
  fail "database accepted a legacy offset update without advancing its fence"
fi

legacy_offset_still_fenced="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT last_event_id = 0 AND last_event_id_fence = 0
     FROM consumer_offsets
    WHERE consumer_name = '__verify_pre_v3_offset__';")"
[[ "$legacy_offset_still_fenced" == "t" ]] \
  || fail "failed legacy offset update changed the offset or its fence"

check_legacy_writer_migration_compatibility
check_retailer_request_state_rollback
check_runtime_process_history_rollback

log "checking database rejection of a null non-nullable scalar"
if psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" >/dev/null 2>&1 <<'SQL'
INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
VALUES (
    'checkout-attempt-started',
    jsonb_build_object(
        'event_id', gen_random_uuid()::TEXT,
        'type', 'checkout-attempt-started',
        'ts_ms', floor(extract(epoch FROM clock_timestamp()) * 1000)::BIGINT,
        'trace_id', '__verify_null_scalar__',
        'idempotency_key', '__verify_null_scalar__',
        'attempt_id', 1,
        'retailer', 'pokemoncenter_us',
        'external_sku', '__verify_null_scalar__',
        'profile_id', 1,
        'proxy_id', 1,
        'dry_run', NULL
    ),
    '__verify_null_scalar__',
    '__verify_null_scalar__'
);
SQL
then
  fail "database accepted null for checkout-attempt-started.dry_run"
fi

log "checking database rejection of malformed event UUIDs and URLs"
psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" >/dev/null <<'SQL' || \
  fail "database event UUID/URL rejection checks did not complete"
DO $$
DECLARE
    base_payload JSONB := jsonb_build_object(
        'event_id', '550e8400-e29b-41d4-a716-446655440000',
        'type', 'drop-detected',
        'ts_ms', 1,
        'trace_id', '__verify_invalid_contract__',
        'idempotency_key', NULL,
        'retailer', 'target',
        'external_sku', NULL,
        'url', 'https://example.invalid/product',
        'price_usd', NULL,
        'source', 'manual',
        'source_confidence', 1
    );
BEGIN
    IF NOT spotter_jsonb_url_valid(to_jsonb('https://example.invalid:65535/item'::TEXT)) THEN
        RAISE EXCEPTION 'database rejected the valid URL port boundary';
    END IF;

    BEGIN
        INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
        VALUES (
            'drop-detected',
            base_payload || jsonb_build_object(
                'event_id', '{550e8400-e29b-41d4-a716-446655440000}'
            ),
            NULL,
            '__verify_invalid_contract__'
        );
        RAISE EXCEPTION 'database accepted a non-canonical event UUID';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;

    BEGIN
        INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
        VALUES (
            'drop-detected',
            base_payload || jsonb_build_object('url', 'https://'),
            NULL,
            '__verify_invalid_contract__'
        );
        RAISE EXCEPTION 'database accepted a malformed event URL';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;

    BEGIN
        INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
        VALUES (
            'drop-detected',
            base_payload || jsonb_build_object('url', 'https://example.999/item'),
            NULL,
            '__verify_invalid_contract__'
        );
        RAISE EXCEPTION 'database accepted a numeric terminal hostname label';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;

    BEGIN
        INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
        VALUES (
            'drop-detected',
            base_payload || jsonb_build_object('url', 'https://999.999.999.999/item'),
            NULL,
            '__verify_invalid_contract__'
        );
        RAISE EXCEPTION 'database accepted an invalid dotted numeric host';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;
END;
$$;
SQL

psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
  "DELETE FROM consumer_offsets WHERE consumer_name = '__verify_pre_v3_offset__';
   DELETE FROM event_log WHERE trace_id = '__verify_legacy_retry__';
   DELETE FROM observations
    WHERE sku_id IN (
        SELECT id
          FROM sku_allowlist
         WHERE external_sku = '__verify_migration_state__'
    );
   DELETE FROM sku_allowlist
    WHERE external_sku = '__verify_migration_state__';" >/dev/null

log "checking an independent database write, read, and delete"
psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
  "INSERT INTO retailers (slug, region) VALUES ('__verify_live__', 'us');" >/dev/null
roundtrip="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT slug FROM retailers WHERE slug = '__verify_live__';")"
[[ "$roundtrip" == "__verify_live__" ]] || fail "database read returned an unexpected value"
psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
  "DELETE FROM retailers WHERE slug = '__verify_live__';" >/dev/null

log "running all Go tests against disposable Postgres"
go test -p 1 ./... -count=1

remaining_skus="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT count(*) FROM sku_allowlist;")"
[[ "$remaining_skus" == "0" ]] || fail "package tests leaked $remaining_skus allowlisted SKU rows"

RELAY_BIN="$(mktemp "${TMPDIR:-/tmp}/spotter-relay-verify.XXXXXX")"
RELAY_LOG="$(mktemp "${TMPDIR:-/tmp}/spotter-relay-log.XXXXXX")"
log "building and booting cmd/eventbus-relay"
go build -o "$RELAY_BIN" ./cmd/eventbus-relay

"$RELAY_BIN" >"$RELAY_LOG" 2>&1 &
RELAY_PID=$!

relay_booted=0
for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
  if grep -q "eventbus: consumer ready" "$RELAY_LOG"; then
    relay_booted=1
    break
  fi
  kill -0 "$RELAY_PID" 2>/dev/null || break
  sleep 1
done

if [[ "$relay_booted" != "1" ]]; then
  sed -n '1,160p' "$RELAY_LOG" >&2
  fail "cmd/eventbus-relay did not reach its ready state"
fi

relay_event_uuid="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
  "SELECT md5(clock_timestamp()::text || random()::text)::uuid;")"
relay_trace_id="verify-relay-$VERIFY_DB_NAME"
relay_event_id="$(
  psql -X -qAt -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" \
    -v event_uuid="$relay_event_uuid" -v trace_id="$relay_trace_id" <<'SQL'
INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
VALUES (
    'drop-detected',
    jsonb_build_object(
        'event_id', :'event_uuid',
        'type', 'drop-detected',
        'ts_ms', floor(extract(epoch FROM clock_timestamp()) * 1000)::BIGINT,
        'trace_id', :'trace_id',
        'idempotency_key', NULL,
        'retailer', 'pokemoncenter_us',
        'external_sku', '__verify_relay__',
        'url', 'https://example.invalid/spotter-verify',
        'price_usd', NULL,
        'source', 'manual',
        'source_confidence', 1.0
    ),
    NULL,
    :'trace_id'
)
RETURNING id;
SQL
)"
[[ "$relay_event_id" =~ ^[1-9][0-9]*$ ]] || fail "synthetic relay publish returned an invalid event id"
psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
  "SELECT pg_notify('spotter_events', '$relay_event_id');" >/dev/null

log "checking synthetic event delivery through cmd/eventbus-relay"
relay_delivered=0
for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
  relay_offset="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT last_event_id FROM consumer_offsets WHERE consumer_name = '$RELAY_CONSUMER_NAME';")"
  if [[ "$relay_offset" == "$relay_event_id" ]] \
    && grep -F "\"trace_id\":\"$relay_trace_id\"" "$RELAY_LOG" \
      | grep -F "\"event_id\":$relay_event_id" >/dev/null; then
    relay_delivered=1
    break
  fi
  kill -0 "$RELAY_PID" 2>/dev/null || break
  sleep 1
done
if [[ "$relay_delivered" != "1" ]]; then
  sed -n '1,160p' "$RELAY_LOG" >&2
  fail "cmd/eventbus-relay did not log and durably acknowledge the synthetic event"
fi

if ! stop_relay; then
  sed -n '1,160p' "$RELAY_LOG" >&2
  fail "cmd/eventbus-relay did not shut down cleanly within ${SHUTDOWN_TIMEOUT_S}s"
fi

TRACKER_BIN="$(mktemp "${TMPDIR:-/tmp}/spotter-tracker-verify.XXXXXX")"
TRACKER_LOG="$(mktemp "${TMPDIR:-/tmp}/spotter-tracker-log.XXXXXX")"
log "building and booting cmd/tracker"
go build -o "$TRACKER_BIN" ./cmd/tracker

TARGET_REDSKY_KEY="" "$TRACKER_BIN" >"$TRACKER_LOG" 2>&1 &
TRACKER_PID=$!

booted=0
for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
  if grep -q "no skus in allowlist; sleeping until signal" "$TRACKER_LOG"; then
    booted=1
    break
  fi
  kill -0 "$TRACKER_PID" 2>/dev/null || break
  sleep 1
done

if [[ "$booted" != "1" ]]; then
  sed -n '1,160p' "$TRACKER_LOG" >&2
  fail "cmd/tracker did not reach its empty-allowlist steady state"
fi

check_tracker_singleton
check_dynamic_tracker_reconciliation
check_tracker_unclean_restart

if ! stop_tracker; then
  sed -n '1,160p' "$TRACKER_LOG" >&2
  fail "cmd/tracker did not shut down cleanly within ${SHUTDOWN_TIMEOUT_S}s"
fi

log "checking dev supervisor startup-race TERM cleanup"
start_dev_supervisor_at_tracker_spawn_barrier
startup_relay_pid="$DEV_RELAY_PID"
startup_tracker_pid="$DEV_TRACKER_PID"
kill -TERM "$DEV_SUPERVISOR_PID"
if wait "$DEV_SUPERVISOR_PID"; then
  dev_status=0
else
  dev_status=$?
fi
DEV_SUPERVISOR_PID=""
[[ "$dev_status" == "143" ]] || {
  sed -n '1,160p' "$DEV_LOG" >&2
  fail "dev supervisor startup-race TERM exit status was $dev_status, want 143"
}
kill -0 "$startup_tracker_pid" 2>/dev/null \
  && fail "dev tracker child survived TERM before its pid assignment"
kill -0 "$startup_relay_pid" 2>/dev/null \
  && fail "dev relay child survived TERM during tracker pid assignment"
DEV_RELAY_PID=""
DEV_TRACKER_PID=""
clear_dev_artifacts

log "checking dev supervisor TERM cleanup"
start_dev_supervisor
term_relay_pid="$DEV_RELAY_PID"
term_tracker_pid="$DEV_TRACKER_PID"
kill -TERM "$DEV_SUPERVISOR_PID"
if wait "$DEV_SUPERVISOR_PID"; then
  dev_status=0
else
  dev_status=$?
fi
DEV_SUPERVISOR_PID=""
[[ "$dev_status" == "143" ]] || {
  sed -n '1,160p' "$DEV_LOG" >&2
  fail "dev supervisor TERM exit status was $dev_status, want 143"
}
kill -0 "$term_relay_pid" 2>/dev/null && fail "dev relay child survived supervisor TERM"
kill -0 "$term_tracker_pid" 2>/dev/null && fail "dev tracker child survived supervisor TERM"
DEV_RELAY_PID=""
DEV_TRACKER_PID=""
clear_dev_artifacts

log "checking dev supervisor peer-failure cleanup"
start_dev_supervisor
peer_relay_pid="$DEV_RELAY_PID"
peer_tracker_pid="$DEV_TRACKER_PID"
kill -KILL "$peer_relay_pid"
if wait "$DEV_SUPERVISOR_PID"; then
  dev_status=0
else
  dev_status=$?
fi
DEV_SUPERVISOR_PID=""
[[ "$dev_status" != "0" ]] || {
  sed -n '1,160p' "$DEV_LOG" >&2
  fail "dev supervisor returned success after a relay peer failure"
}
kill -0 "$peer_relay_pid" 2>/dev/null && fail "failed dev relay child is still running"
kill -0 "$peer_tracker_pid" 2>/dev/null && fail "dev tracker child survived relay failure"
DEV_RELAY_PID=""
DEV_TRACKER_PID=""
clear_dev_artifacts

if [[ "${KEEP_VERIFY_DB:-0}" != "1" ]]; then
  log "dropping disposable database $VERIFY_DB_NAME"
  if ! drop_verify_database; then
    fail "could not remove disposable database $VERIFY_DB_NAME"
  fi
else
  log "keeping disposable database $VERIFY_DB_NAME because KEEP_VERIFY_DB=1"
fi

log "all disposable Postgres and process checks passed"
