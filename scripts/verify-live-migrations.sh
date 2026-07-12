# shellcheck shell=bash

prepare_migration_regression_state() {
  log "migrating through the legacy monitor state schema"
  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 5 >/dev/null

  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" <<'SQL' >/dev/null
DO $$
DECLARE
    verify_sku_id BIGINT;
    latest_observation_id BIGINT;
BEGIN
    INSERT INTO sku_allowlist (
        retailer_id,
        external_sku,
        label,
        auto_checkout,
        max_qty_per_drop,
        price_ceiling_usd,
        regions,
        enabled
    )
    SELECT id,
           '__verify_migration_state__',
           'Migration state verification',
           FALSE,
           1,
           100.00,
           ARRAY['US']::TEXT[],
           FALSE
      FROM retailers
     WHERE slug = 'pokemoncenter_us'
    RETURNING id INTO verify_sku_id;

    IF verify_sku_id IS NULL THEN
        RAISE EXCEPTION 'Pokemon Center retailer seed is missing';
    END IF;

    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'out_of_stock', 19.99, '__verify_initial_known__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'legacy_invalid_status', 29.99, '__verify_initial_price__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'preorder', -1.00, '__verify_initial_status__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'unknown', NULL, '__verify_initial_latest__')
    RETURNING id INTO latest_observation_id;

    INSERT INTO monitor_state (
        sku_id,
        health,
        last_attempt_at,
        last_success_at,
        last_observation_id,
        last_failure_code,
        consecutive_failures,
        next_poll_at,
        last_trace_id
    ) VALUES (
        verify_sku_id,
        'healthy',
        now(),
        now(),
        latest_observation_id,
        NULL,
        0,
        now() + interval '1 minute',
        '__verify_initial_monitor__'
    );
END;
$$;
SQL

  log "migrating from version 5 through retry scheduling"
  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 7 >/dev/null
}

check_initial_monitor_baseline() {
  initial_monitor_baseline="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT state.last_known_price_usd = 29.99
            AND state.last_known_status = 'preorder'
       FROM monitor_state AS state
       JOIN sku_allowlist AS sku ON sku.id = state.sku_id
      WHERE sku.external_sku = '__verify_migration_state__';")"
  [[ "$initial_monitor_baseline" == "t" ]] \
    || fail "version 6 did not choose the latest valid legacy price and status"
}

check_legacy_writer_migration_compatibility() {
  log "rolling migrations back to version 5 for legacy writer compatibility"
  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations down-to 5 >/dev/null

  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" <<'SQL' >/dev/null
DO $$
DECLARE
    verify_sku_id BIGINT;
    latest_observation_id BIGINT;
BEGIN
    SELECT id
      INTO STRICT verify_sku_id
      FROM sku_allowlist
     WHERE external_sku = '__verify_migration_state__';

    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'out_of_stock', 39.99, '__verify_advanced_known__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'legacy_invalid_status', 49.99, '__verify_advanced_price__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'in_stock', -2.00, '__verify_advanced_status__');
    INSERT INTO observations (sku_id, status, price_usd, raw_hash)
    VALUES (verify_sku_id, 'unknown', NULL, '__verify_advanced_latest__')
    RETURNING id INTO latest_observation_id;

    UPDATE monitor_state
       SET health = 'healthy',
           last_attempt_at = now(),
           last_success_at = now(),
           last_observation_id = latest_observation_id,
           last_failure_code = NULL,
           consecutive_failures = 0,
           next_poll_at = now() + interval '1 minute',
           last_trace_id = '__verify_advanced_monitor__',
           updated_at = now()
     WHERE sku_id = verify_sku_id;
END;
$$;

UPDATE consumer_offsets
   SET failing_event_id = (
           SELECT id FROM event_log WHERE trace_id = '__verify_legacy_retry__'
       ),
       failure_count = 1,
       failure_first_seen = now(),
       last_failure_code = '__verify_retryable__',
       updated_at = now()
 WHERE consumer_name = '__verify_pre_v3_offset__';
SQL

  legacy_writes_recorded="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT state.last_known_price_usd = 29.99
            AND state.last_known_status = 'preorder'
            AND consumer.failing_event_id IS NOT NULL
            AND consumer.next_retry_at IS NULL
       FROM monitor_state AS state
       JOIN sku_allowlist AS sku ON sku.id = state.sku_id
       CROSS JOIN consumer_offsets AS consumer
      WHERE sku.external_sku = '__verify_migration_state__'
        AND consumer.consumer_name = '__verify_pre_v3_offset__';")"
  [[ "$legacy_writes_recorded" == "t" ]] \
    || fail "version 5 compatibility writes did not preserve the expected legacy state"

  log "reapplying versions 6 and 7 after legacy writes"
  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 7 >/dev/null

  reapplied_state_valid="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT state.last_known_price_usd = 49.99
            AND state.last_known_status = 'in_stock'
            AND consumer.failing_event_id IS NOT NULL
            AND consumer.next_retry_at IS NOT NULL
            AND consumer.next_retry_at <= now()
            AND EXISTS (
                SELECT 1
                  FROM pg_constraint
                 WHERE conrelid = 'consumer_offsets'::regclass
                   AND conname = 'consumer_offsets_retry_state_ck'
                   AND convalidated
            )
       FROM monitor_state AS state
       JOIN sku_allowlist AS sku ON sku.id = state.sku_id
       CROSS JOIN consumer_offsets AS consumer
      WHERE sku.external_sku = '__verify_migration_state__'
        AND consumer.consumer_name = '__verify_pre_v3_offset__';")"
  [[ "$reapplied_state_valid" == "t" ]] \
    || fail "versions 6 and 7 did not repair monitor baselines and retry state"

  if psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "UPDATE consumer_offsets
        SET next_retry_at = NULL
      WHERE consumer_name = '__verify_pre_v3_offset__';" >/dev/null 2>&1; then
    fail "database accepted an incomplete retry state after version 7 was reapplied"
  fi

  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up >/dev/null
}

check_retailer_request_state_rollback() {
  local initial_signature
  local reapplied_state_valid
  local rollback_signature
  local state_reset

  log "checking retailer request state rollback and reapply"
  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "UPDATE retailer_request_state
        SET next_request_at = clock_timestamp() + interval '20 minutes',
            consecutive_challenge_failures = 3,
            last_failure_code = 'retailer_429',
            updated_at = clock_timestamp()
      WHERE retailer_id = (
          SELECT id FROM retailers WHERE slug = 'pokemoncenter_us'
      );" >/dev/null

  initial_signature="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT extract(epoch FROM state.next_request_at)::TEXT
            || '|' || state.consecutive_challenge_failures::TEXT
            || '|' || state.last_failure_code
       FROM retailer_request_state AS state
       JOIN retailers AS retailer ON retailer.id = state.retailer_id
      WHERE retailer.slug = 'pokemoncenter_us'
        AND state.next_request_at > clock_timestamp()
        AND state.consecutive_challenge_failures = 3
        AND state.last_failure_code = 'retailer_429';")"
  [[ -n "$initial_signature" ]] || fail "version 8 retailer request state seed failed"

  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations down-to 7 >/dev/null
  rollback_signature="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT extract(epoch FROM state.next_request_at)::TEXT
            || '|' || state.consecutive_challenge_failures::TEXT
            || '|' || state.last_failure_code
       FROM retailer_request_state AS state
       JOIN retailers AS retailer ON retailer.id = state.retailer_id
      WHERE retailer.slug = 'pokemoncenter_us';")"
  [[ "$rollback_signature" == "$initial_signature" ]] \
    || fail "version 8 rollback did not preserve retailer request safety state"

  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 8 >/dev/null
  reapplied_state_valid="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT (
              extract(epoch FROM state.next_request_at)::TEXT
              || '|' || state.consecutive_challenge_failures::TEXT
              || '|' || state.last_failure_code
            ) = '$initial_signature'
            AND state.next_request_at > clock_timestamp()
            AND (
                SELECT count(*) = 2
                  FROM pg_constraint
                 WHERE conrelid = 'retailer_request_state'::regclass
                   AND conname IN (
                       'retailer_request_state_failure_count_ck',
                       'retailer_request_state_failure_code_ck'
                   )
                   AND convalidated
            )
            AND EXISTS (
                SELECT 1
                  FROM pg_index
                 WHERE indexrelid = 'retailer_request_state_next_request_idx'::regclass
                   AND indisvalid
                   AND indisready
            )
       FROM retailer_request_state AS state
       JOIN retailers AS retailer ON retailer.id = state.retailer_id
      WHERE retailer.slug = 'pokemoncenter_us';")"
  [[ "$reapplied_state_valid" == "t" ]] \
    || fail "version 8 reapply did not preserve constrained retailer request state"

  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "UPDATE retailer_request_state
        SET next_request_at = NULL,
            consecutive_challenge_failures = 0,
            last_failure_code = NULL,
            updated_at = clock_timestamp()
      WHERE retailer_id = (
          SELECT id FROM retailers WHERE slug = 'pokemoncenter_us'
      );" >/dev/null
  state_reset="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT state.next_request_at IS NULL
            AND state.consecutive_challenge_failures = 0
            AND state.last_failure_code IS NULL
       FROM retailer_request_state AS state
       JOIN retailers AS retailer ON retailer.id = state.retailer_id
      WHERE retailer.slug = 'pokemoncenter_us';")"
  [[ "$state_reset" == "t" ]] || fail "retailer request state was not reset after migration verification"
}

check_runtime_process_history_rollback() {
  local initial_signature
  local reapplied_state_valid
  local rollback_signature

  log "checking runtime process history rollback and reapply"
  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 9 >/dev/null

  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" <<'SQL' >/dev/null
WITH stamp AS (
    SELECT clock_timestamp() AS at
)
INSERT INTO runtime_process_runs (
    process_name, instance_id, started_at, last_heartbeat_at,
    stopped_at, stop_code
)
SELECT 'tracker', '00000000-0000-4000-8000-000000000009'::uuid,
       stamp.at, stamp.at, stamp.at, 'tracker_stopped'
  FROM stamp;
SQL

  initial_signature="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT process_name || '|' || instance_id::text || '|' || stop_code
       FROM runtime_process_runs
      WHERE instance_id = '00000000-0000-4000-8000-000000000009'::uuid;")"
  [[ "$initial_signature" == "tracker|00000000-0000-4000-8000-000000000009|tracker_stopped" ]] \
    || fail "version 9 runtime process history seed failed"

  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations down-to 8 >/dev/null
  rollback_signature="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT process_name || '|' || instance_id::text || '|' || stop_code
       FROM runtime_process_runs
      WHERE instance_id = '00000000-0000-4000-8000-000000000009'::uuid;")"
  [[ "$rollback_signature" == "$initial_signature" ]] \
    || fail "version 9 rollback destroyed runtime process history"

  GOOSE_DRIVER=postgres GOOSE_DBSTRING="$VERIFY_DATABASE_DSN" \
    "$GOOSE_BIN" -dir migrations up-to 9 >/dev/null
  reapplied_state_valid="$(psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -tAc \
    "SELECT count(*) = 4
            AND EXISTS (
                SELECT 1
                  FROM pg_index
                 WHERE indexrelid = 'runtime_process_runs_latest_idx'::regclass
                   AND indisvalid
                   AND indisready
            )
            AND EXISTS (
                SELECT 1
                  FROM pg_index
                 WHERE indexrelid = 'runtime_process_runs_active_idx'::regclass
                   AND indisvalid
                   AND indisready
            )
       FROM pg_constraint
      WHERE conrelid = 'runtime_process_runs'::regclass
        AND conname IN (
            'runtime_process_runs_name_ck',
            'runtime_process_runs_stop_code_ck',
            'runtime_process_runs_stop_state_ck',
            'runtime_process_runs_timestamps_ck'
        )
        AND convalidated;")"
  [[ "$reapplied_state_valid" == "t" ]] \
    || fail "version 9 reapply did not preserve constrained process history"

  if psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "UPDATE runtime_process_runs
        SET stop_code = 'RAW ERROR'
      WHERE instance_id = '00000000-0000-4000-8000-000000000009'::uuid;" >/dev/null 2>&1; then
    fail "database accepted an unstable runtime stop code"
  fi

  psql -X -v ON_ERROR_STOP=1 -d "$VERIFY_DB_NAME" -c \
    "DELETE FROM runtime_process_runs
      WHERE instance_id = '00000000-0000-4000-8000-000000000009'::uuid;" >/dev/null
}
