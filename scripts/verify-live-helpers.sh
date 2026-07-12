# shellcheck shell=bash

stop_tracker() {
  if [[ -z "$TRACKER_PID" ]]; then
    TRACKER_PID=""
    return 0
  fi
  if ! kill -0 "$TRACKER_PID" 2>/dev/null; then
    local exited_pid="$TRACKER_PID"
    TRACKER_PID=""
    wait "$exited_pid" 2>/dev/null || true
    return 1
  fi

  kill -TERM "$TRACKER_PID" 2>/dev/null || true
  for ((second = 0; second < SHUTDOWN_TIMEOUT_S; second++)); do
    if ! kill -0 "$TRACKER_PID" 2>/dev/null; then
      if wait "$TRACKER_PID"; then
        TRACKER_PID=""
        return 0
      fi
      TRACKER_PID=""
      return 1
    fi
    sleep 1
  done

  kill -KILL "$TRACKER_PID" 2>/dev/null || true
  wait "$TRACKER_PID" 2>/dev/null || true
  TRACKER_PID=""
  return 1
}

stop_relay() {
  if [[ -z "$RELAY_PID" ]]; then
    RELAY_PID=""
    return 0
  fi
  if ! kill -0 "$RELAY_PID" 2>/dev/null; then
    local exited_pid="$RELAY_PID"
    RELAY_PID=""
    wait "$exited_pid" 2>/dev/null || true
    return 1
  fi

  kill -TERM "$RELAY_PID" 2>/dev/null || true
  for ((second = 0; second < SHUTDOWN_TIMEOUT_S; second++)); do
    if ! kill -0 "$RELAY_PID" 2>/dev/null; then
      if wait "$RELAY_PID"; then
        RELAY_PID=""
        return 0
      fi
      RELAY_PID=""
      return 1
    fi
    sleep 1
  done

  kill -KILL "$RELAY_PID" 2>/dev/null || true
  wait "$RELAY_PID" 2>/dev/null || true
  RELAY_PID=""
  return 1
}

stop_pid() {
  local pid="$1"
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
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

cleanup_dev_supervisor() {
  stop_pid "$DEV_SUPERVISOR_PID"
  stop_pid "$DEV_TRACKER_PID"
  stop_pid "$DEV_RELAY_PID"
  DEV_SUPERVISOR_PID=""
  DEV_TRACKER_PID=""
  DEV_RELAY_PID=""
}

read_dev_pid() {
  local name="$1"
  local value
  value="$(awk -F= -v name="$name" '$1 == name { print $2 }' "$DEV_PID_FILE")"
  [[ "$value" =~ ^[1-9][0-9]*$ ]] || fail "dev supervisor wrote an invalid $name pid"
  printf '%s\n' "$value"
}

start_dev_supervisor() {
  DEV_LOG="$(mktemp "${TMPDIR:-/tmp}/spotter-dev-log.XXXXXX")"
  DEV_PID_FILE="$(mktemp "${TMPDIR:-/tmp}/spotter-dev-pids.XXXXXX")"
  : >"$DEV_PID_FILE"

  SPOTTER_DEV_PID_FILE="$DEV_PID_FILE" \
    bash scripts/dev.sh >"$DEV_LOG" 2>&1 &
  DEV_SUPERVISOR_PID=$!

  local ready=0
  local second
  for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
    if [[ -s "$DEV_PID_FILE" ]] \
      && grep -q "eventbus: consumer ready" "$DEV_LOG" \
      && grep -q "no skus in allowlist; sleeping until signal" "$DEV_LOG"; then
      ready=1
      break
    fi
    kill -0 "$DEV_SUPERVISOR_PID" 2>/dev/null || break
    sleep 1
  done
  if [[ "$ready" != "1" ]]; then
    sed -n '1,160p' "$DEV_LOG" >&2
    fail "scripts/dev.sh did not reach its ready state"
  fi

  DEV_RELAY_PID="$(read_dev_pid relay)"
  DEV_TRACKER_PID="$(read_dev_pid tracker)"
  kill -0 "$DEV_RELAY_PID" 2>/dev/null || fail "dev relay child is not running"
  kill -0 "$DEV_TRACKER_PID" 2>/dev/null || fail "dev tracker child is not running"
}

start_dev_supervisor_at_tracker_spawn_barrier() {
  DEV_LOG="$(mktemp "${TMPDIR:-/tmp}/spotter-dev-log.XXXXXX")"
  DEV_SPAWN_BARRIER_FILE="$(mktemp "${TMPDIR:-/tmp}/spotter-dev-spawn-barrier.XXXXXX")"
  rm -f "$DEV_SPAWN_BARRIER_FILE" "${DEV_SPAWN_BARRIER_FILE}.release"

  SPOTTER_DEV_TEST_TRACKER_SPAWN_BARRIER_FILE="$DEV_SPAWN_BARRIER_FILE" \
    bash scripts/dev.sh >"$DEV_LOG" 2>&1 &
  DEV_SUPERVISOR_PID=$!

  local reached_barrier=0
  local second
  for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
    if [[ -s "$DEV_SPAWN_BARRIER_FILE" ]]; then
      reached_barrier=1
      break
    fi
    kill -0 "$DEV_SUPERVISOR_PID" 2>/dev/null || break
    sleep 1
  done
  if [[ "$reached_barrier" != "1" ]]; then
    sed -n '1,160p' "$DEV_LOG" >&2
    fail "scripts/dev.sh did not reach the tracker spawn barrier"
  fi

  DEV_RELAY_PID="$(awk -F= '$1 == "relay" { print $2 }' "$DEV_SPAWN_BARRIER_FILE")"
  DEV_TRACKER_PID="$(awk -F= '$1 == "tracker" { print $2 }' "$DEV_SPAWN_BARRIER_FILE")"
  [[ "$DEV_RELAY_PID" =~ ^[1-9][0-9]*$ ]] \
    || fail "dev supervisor wrote an invalid relay spawn pid"
  [[ "$DEV_TRACKER_PID" =~ ^[1-9][0-9]*$ ]] \
    || fail "dev supervisor wrote an invalid tracker spawn pid"
  kill -0 "$DEV_RELAY_PID" 2>/dev/null || fail "dev relay spawn child is not running"
  kill -0 "$DEV_TRACKER_PID" 2>/dev/null || fail "dev tracker spawn child is not running"
}

clear_dev_artifacts() {
  [[ -z "$DEV_LOG" ]] || rm -f "$DEV_LOG"
  [[ -z "$DEV_PID_FILE" ]] || rm -f "$DEV_PID_FILE"
  if [[ -n "$DEV_SPAWN_BARRIER_FILE" ]]; then
    rm -f "$DEV_SPAWN_BARRIER_FILE" "${DEV_SPAWN_BARRIER_FILE}.release"
  fi
  DEV_LOG=""
  DEV_PID_FILE=""
  DEV_SPAWN_BARRIER_FILE=""
}

drop_verify_database() {
  psql -X -v ON_ERROR_STOP=1 -d postgres -c \
    "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$VERIFY_DB_NAME' AND pid <> pg_backend_pid();" \
    >/dev/null
  dropdb "$VERIFY_DB_NAME" >/dev/null
  DB_CREATED=0
}

cleanup() {
  local exit_status=$?
  set +e
  cleanup_dev_supervisor || true
  stop_pid "$SECOND_TRACKER_PID" || true
  SECOND_TRACKER_PID=""
  stop_relay || true
  stop_tracker || true
  clear_dev_artifacts
  [[ -z "$RELAY_BIN" ]] || rm -f "$RELAY_BIN"
  [[ -z "$RELAY_LOG" ]] || rm -f "$RELAY_LOG"
  [[ -z "$TRACKER_BIN" ]] || rm -f "$TRACKER_BIN"
  [[ -z "$TRACKER_LOG" ]] || rm -f "$TRACKER_LOG"
  [[ -z "$SECOND_TRACKER_LOG" ]] || rm -f "$SECOND_TRACKER_LOG"
  if [[ "$DB_CREATED" == "1" && "${KEEP_VERIFY_DB:-0}" != "1" ]]; then
    drop_verify_database >/dev/null 2>&1 || true
  fi
  return "$exit_status"
}

check_tracker_singleton() {
  local duplicate_timeout_ticks=30
  local duplicate_status
  local exited=0
  local tick

  log "checking tracker singleton ownership"
  SECOND_TRACKER_LOG="$(mktemp "${TMPDIR:-/tmp}/spotter-second-tracker-log.XXXXXX")"
  TARGET_REDSKY_KEY="" "$TRACKER_BIN" >"$SECOND_TRACKER_LOG" 2>&1 &
  SECOND_TRACKER_PID=$!

  for ((tick = 0; tick < duplicate_timeout_ticks; tick++)); do
    if ! kill -0 "$SECOND_TRACKER_PID" 2>/dev/null; then
      exited=1
      break
    fi
    sleep 0.1
  done
  if [[ "$exited" != "1" ]]; then
    sed -n '1,160p' "$SECOND_TRACKER_LOG" >&2
    fail "second tracker did not reject duplicate ownership promptly"
  fi

  if wait "$SECOND_TRACKER_PID"; then
    duplicate_status=0
  else
    duplicate_status=$?
  fi
  SECOND_TRACKER_PID=""
  [[ "$duplicate_status" != "0" ]] || {
    sed -n '1,160p' "$SECOND_TRACKER_LOG" >&2
    fail "second tracker returned success after duplicate ownership"
  }
  grep -F '"failure_code":"tracker_already_running"' "$SECOND_TRACKER_LOG" >/dev/null || {
    sed -n '1,160p' "$SECOND_TRACKER_LOG" >&2
    fail "second tracker did not report tracker_already_running"
  }
  kill -0 "$TRACKER_PID" 2>/dev/null \
    || fail "duplicate ownership attempt stopped the first tracker"

  rm -f "$SECOND_TRACKER_LOG"
  SECOND_TRACKER_LOG=""
}

check_dynamic_tracker_reconciliation() {
  local dynamic_target_sku="990001234"
  local second
  local status_json
  local target_degraded=0
  local target_state

  log "checking live allowlist reconciliation and retailer failure isolation"
  SPOTTER_ACTOR="verify-live" go run ./cmd/spotter-cli sku add \
    --retailer target \
    --sku "$dynamic_target_sku" \
    --label "verify dynamic target" \
    --max-price 1.00 \
    --json >/dev/null

  for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
    target_state="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
      "SELECT state.health || ':' || state.last_failure_code
         FROM monitor_state AS state
         JOIN sku_allowlist AS sku ON sku.id = state.sku_id
         JOIN retailers AS retailer ON retailer.id = sku.retailer_id
        WHERE retailer.slug = 'target'
          AND sku.external_sku = '$dynamic_target_sku';")"
    if [[ "$target_state" == "degraded:retailer_configuration_missing" ]]; then
      target_degraded=1
      break
    fi
    kill -0 "$TRACKER_PID" 2>/dev/null || break
    sleep 1
  done
  if [[ "$target_degraded" != "1" ]]; then
    sed -n '1,160p' "$TRACKER_LOG" >&2
    fail "running tracker did not reconcile an added SKU into durable degraded state"
  fi
  kill -0 "$TRACKER_PID" 2>/dev/null \
    || fail "missing Target configuration stopped the tracker process"

  status_json="$(mktemp "${TMPDIR:-/tmp}/spotter-status-verify.XXXXXX")"
  if go run ./cmd/spotter-cli status --json >"$status_json" 2>/dev/null; then
    rm -f "$status_json"
    fail "spotter-cli status returned success for a degraded monitor"
  fi
  grep -F '"status": "degraded"' "$status_json" >/dev/null || {
    sed -n '1,160p' "$status_json" >&2
    rm -f "$status_json"
    fail "spotter-cli status did not return its degraded JSON contract"
  }
  rm -f "$status_json"

  if go run ./cmd/spotter-cli handoff \
    --retailer target \
    --sku "$dynamic_target_sku" \
    --json >/dev/null 2>&1; then
    fail "spotter-cli handoff allowed a degraded monitor"
  fi

  SPOTTER_ACTOR="verify-live" go run ./cmd/spotter-cli sku disable \
    --retailer target \
    --sku "$dynamic_target_sku" \
    --json >/dev/null
  sleep 6
  kill -0 "$TRACKER_PID" 2>/dev/null \
    || fail "disabling the final live SKU stopped the tracker process"
  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "DELETE FROM sku_allowlist AS sku
      USING retailers AS retailer
      WHERE sku.retailer_id = retailer.id
        AND retailer.slug = 'target'
        AND sku.external_sku = '$dynamic_target_sku';" >/dev/null
}

check_tracker_unclean_restart() {
  local history_valid
  local restarted=0
  local second

  # This check must follow dynamic reconciliation because it expects no SKUs
  # and intentionally remains the final tracker check before clean shutdown.
  log "checking forced tracker termination and unclean restart history"
  kill -KILL "$TRACKER_PID"
  if wait "$TRACKER_PID"; then
    fail "force-killed tracker returned success"
  fi
  TRACKER_PID=""

  : >"$TRACKER_LOG"
  TARGET_REDSKY_KEY="" "$TRACKER_BIN" >"$TRACKER_LOG" 2>&1 &
  TRACKER_PID=$!
  for ((second = 0; second < BOOT_TIMEOUT_S; second++)); do
    if grep -q "no skus in allowlist; sleeping until signal" "$TRACKER_LOG"; then
      restarted=1
      break
    fi
    kill -0 "$TRACKER_PID" 2>/dev/null || break
    sleep 1
  done
  if [[ "$restarted" != "1" ]]; then
    sed -n '1,160p' "$TRACKER_LOG" >&2
    fail "tracker did not restart after forced termination"
  fi

  history_valid="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "WITH ordered AS (
         SELECT id, stopped_at, stop_code, unclean_restart,
                row_number() OVER (ORDER BY id DESC) AS newest
           FROM runtime_process_runs
          WHERE process_name = 'tracker'
     )
     SELECT count(*) = 2
            AND count(*) FILTER (WHERE unclean_restart) = 1
            AND bool_and(
                CASE newest
                    WHEN 1 THEN stopped_at IS NULL
                                AND stop_code IS NULL
                                AND unclean_restart
                    WHEN 2 THEN stopped_at IS NOT NULL
                                AND stop_code = 'process_replaced_unclean'
                                AND NOT unclean_restart
                    ELSE false
                END
            )
       FROM ordered;")"
  [[ "$history_valid" == "t" ]] || {
    psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
      "TABLE runtime_process_runs;" >&2
    fail "tracker restart did not preserve and fence its unclean prior run"
  }
}
