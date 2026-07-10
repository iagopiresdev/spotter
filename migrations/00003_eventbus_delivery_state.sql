-- +goose Up
-- +goose StatementBegin
-- Current consumers hold this session advisory lock, so fail fast when one is
-- still running. Probe before taking table locks so an in-flight consumer
-- cannot deadlock with the migration while the operator is being told to stop
-- it. Locks acquired successfully are held through the migration transaction,
-- which prevents those consumer names from starting during the migration.
DO $$
DECLARE
    consumer RECORD;
BEGIN
    FOR consumer IN
        SELECT consumer_name
          FROM consumer_offsets
         ORDER BY consumer_name
    LOOP
        IF NOT pg_try_advisory_xact_lock(1397772116, hashtext(consumer.consumer_name)) THEN
            RAISE EXCEPTION 'eventbus consumer % must be stopped before migration 00003',
                consumer.consumer_name
                USING HINT = 'Stop every eventbus consumer, then retry the migration.';
        END IF;
    END LOOP;
END;
$$;

-- Consumer acknowledgements and failure recording lock event_log before
-- consumer_offsets. Take migration locks in that same order so no in-flight
-- transaction can deadlock with the one-time replay rewind.
LOCK TABLE event_log IN ACCESS EXCLUSIVE MODE;
LOCK TABLE consumer_offsets IN ACCESS EXCLUSIVE MODE;

-- Legacy consumers did not take the advisory lock. The offset fence installed
-- below rejects their stale post-migration acknowledgement SQL.

ALTER TABLE consumer_offsets
    ADD COLUMN last_event_id_fence BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN failing_event_id BIGINT REFERENCES event_log(id),
    ADD COLUMN failure_count INT NOT NULL DEFAULT 0,
    ADD COLUMN failure_first_seen TIMESTAMPTZ,
    ADD COLUMN last_failure_code TEXT,
    ADD CONSTRAINT consumer_offsets_failure_count_ck
        CHECK (failure_count >= 0),
    ADD CONSTRAINT consumer_offsets_failure_state_ck
        CHECK (
            (failing_event_id IS NULL
                AND failure_count = 0
                AND failure_first_seen IS NULL
                AND last_failure_code IS NULL)
            OR
            (failing_event_id IS NOT NULL
                AND failure_count > 0
                AND failure_first_seen IS NOT NULL
                AND last_failure_code IS NOT NULL)
        );

-- Event IDs allocated before commit-order serialization could become visible
-- out of order. Rewind existing consumers once so a lower ID that committed
-- late cannot remain permanently hidden behind an already-advanced offset.
UPDATE consumer_offsets
   SET last_event_id = 0,
       last_event_id_fence = 0,
       failing_event_id = NULL,
       failure_count = 0,
       failure_first_seen = NULL,
       last_failure_code = NULL,
       updated_at = now();

-- Every acknowledgement must update both high-water columns to the same ID.
-- The v2 consumer only updates last_event_id, so an in-flight legacy handler
-- cannot undo the rewind after this migration releases its table locks.
ALTER TABLE consumer_offsets
    ADD CONSTRAINT consumer_offsets_last_event_fence_ck
        CHECK (last_event_id_fence = last_event_id);

ALTER TABLE event_dead_letter ADD COLUMN consumer_name TEXT;
UPDATE event_dead_letter SET consumer_name = 'legacy.' || id::TEXT;
ALTER TABLE event_dead_letter ALTER COLUMN consumer_name SET NOT NULL;
CREATE UNIQUE INDEX event_dead_letter_consumer_event_uq
    ON event_dead_letter (consumer_name, event_id);

-- Retry events emitted before the strict contract carried bucket_slug but no
-- idempotency key. Preserve the bucket and add a stable legacy key before the
-- validated constraints are installed.
WITH legacy_retry AS (
    SELECT id,
           COALESCE(idempotency_key, 'legacy:retry-scheduled:event:' || id::TEXT) AS repaired_key
      FROM event_log
     WHERE type = 'retry-scheduled'
)
UPDATE event_log AS events
   SET idempotency_key = legacy_retry.repaired_key,
       payload_json = events.payload_json
           || jsonb_build_object('idempotency_key', legacy_retry.repaired_key)
  FROM legacy_retry
 WHERE events.id = legacy_retry.id;

CREATE FUNCTION spotter_jsonb_text_valid(
    value JSONB,
    allowed_values TEXT[],
    nullable BOOLEAN
) RETURNS BOOLEAN
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
DECLARE
    text_value TEXT;
BEGIN
    IF value IS NULL THEN
        RETURN FALSE;
    END IF;
    IF jsonb_typeof(value) = 'null' THEN
        RETURN nullable;
    END IF;
    IF jsonb_typeof(value) <> 'string' THEN
        RETURN FALSE;
    END IF;

    text_value := value #>> '{}';
    IF length(text_value) = 0 THEN
        RETURN FALSE;
    END IF;
    IF allowed_values IS NULL THEN
        RETURN TRUE;
    END IF;
    RETURN text_value = ANY (allowed_values);
END;
$$;

CREATE FUNCTION spotter_jsonb_number_valid(
    value JSONB,
    minimum NUMERIC,
    maximum NUMERIC,
    integer_required BOOLEAN,
    nullable BOOLEAN
) RETURNS BOOLEAN
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
DECLARE
    number_value NUMERIC;
BEGIN
    IF value IS NULL THEN
        RETURN FALSE;
    END IF;
    IF jsonb_typeof(value) = 'null' THEN
        RETURN nullable;
    END IF;
    IF jsonb_typeof(value) <> 'number' THEN
        RETURN FALSE;
    END IF;

    BEGIN
        number_value := (value #>> '{}')::NUMERIC;
    EXCEPTION WHEN OTHERS THEN
        RETURN FALSE;
    END;

    IF minimum IS NOT NULL AND number_value < minimum THEN
        RETURN FALSE;
    END IF;
    IF maximum IS NOT NULL AND number_value > maximum THEN
        RETURN FALSE;
    END IF;
    IF integer_required AND trunc(number_value) <> number_value THEN
        RETURN FALSE;
    END IF;
    RETURN TRUE;
END;
$$;

CREATE FUNCTION spotter_jsonb_boolean_valid(value JSONB) RETURNS BOOLEAN
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
    SELECT COALESCE(jsonb_typeof(value) = 'boolean', FALSE);
$$;

CREATE FUNCTION spotter_jsonb_uuid_valid(value JSONB) RETURNS BOOLEAN
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
DECLARE
    uuid_value TEXT;
BEGIN
    IF NOT public.spotter_jsonb_text_valid(value, NULL, FALSE) THEN
        RETURN FALSE;
    END IF;
    uuid_value := value #>> '{}';
    IF uuid_value !~ '^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$' THEN
        RETURN FALSE;
    END IF;
    PERFORM uuid_value::UUID;
    RETURN TRUE;
EXCEPTION WHEN OTHERS THEN
    RETURN FALSE;
END;
$$;

CREATE FUNCTION spotter_jsonb_url_valid(value JSONB) RETURNS BOOLEAN
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
DECLARE
    url_value TEXT;
    authority_value TEXT;
    authority_parts TEXT[];
    host_value TEXT;
    port_value TEXT;
    tail_value TEXT;
    tail_char TEXT;
    tail_index INT;
BEGIN
    IF NOT public.spotter_jsonb_text_valid(value, NULL, FALSE) THEN
        RETURN FALSE;
    END IF;
    url_value := value #>> '{}';
    IF url_value !~ '^[Hh][Tt][Tt][Pp][Ss]?://' THEN
        RETURN FALSE;
    END IF;

    authority_value := substring(url_value FROM '^[Hh][Tt][Tt][Pp][Ss]?://([^/?#]+)');
    IF authority_value IS NULL OR position('@' IN authority_value) > 0 THEN
        RETURN FALSE;
    END IF;
    tail_value := substring(
        url_value FROM position('://' IN url_value) + 3 + length(authority_value)
    );
    IF tail_value <> '' AND left(tail_value, 1) !~ '^[/?#]$' THEN
        RETURN FALSE;
    END IF;
    tail_index := 1;
    WHILE tail_index <= length(tail_value) LOOP
        tail_char := substring(tail_value FROM tail_index FOR 1);
        IF ascii(tail_char) < 33 OR ascii(tail_char) > 126 OR tail_char = chr(92) THEN
            RETURN FALSE;
        END IF;
        IF tail_char = '%' THEN
            IF substring(tail_value FROM tail_index + 1 FOR 2) !~ '^[0-9A-Fa-f]{2}$' THEN
                RETURN FALSE;
            END IF;
            tail_index := tail_index + 3;
        ELSE
            tail_index := tail_index + 1;
        END IF;
    END LOOP;

    authority_parts := string_to_array(authority_value, ':');
    IF array_length(authority_parts, 1) > 2 THEN
        RETURN FALSE;
    END IF;
    host_value := authority_parts[1];
    IF host_value !~ '^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$' THEN
        RETURN FALSE;
    END IF;
    IF length(host_value) > 253
        OR (
            host_value !~ '^[Ll][Oo][Cc][Aa][Ll][Hh][Oo][Ss][Tt]$'
            AND position('.' IN host_value) = 0
        )
    THEN
        RETURN FALSE;
    END IF;
    IF host_value !~ '(^|\.)[^.]*[A-Za-z][^.]*$' THEN
        RETURN FALSE;
    END IF;

    IF array_length(authority_parts, 1) = 2 THEN
        port_value := authority_parts[2];
        IF port_value !~ '^[0-9]{1,5}$' THEN
            RETURN FALSE;
        END IF;
        IF port_value::INT < 1 OR port_value::INT > 65535 THEN
            RETURN FALSE;
        END IF;
    END IF;
    RETURN TRUE;
END;
$$;

CREATE FUNCTION spotter_event_payload_semantics_valid(
    payload JSONB,
    event_type TEXT
) RETURNS BOOLEAN
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
DECLARE
    retailer_slugs CONSTANT TEXT[] := ARRAY[
        'target', 'walmart', 'bestbuy', 'gamestop', 'samsclub', 'amazon',
        'pokemoncenter_us', 'pokemoncenter_jp', 'rakuten', 'yodobashi'
    ];
    stock_statuses CONSTANT TEXT[] := ARRAY[
        'in_stock', 'out_of_stock', 'preorder', 'unknown'
    ];
    signal_sources CONSTANT TEXT[] := ARRAY[
        'twitter', 'discord', 'reddit', 'manual'
    ];
    remediation_actions CONSTANT TEXT[] := ARRAY[
        'rotate_proxy', 'rotate_profile', 'switch_provider_zone',
        'disable_sku_temp', 'page_operator', 'none'
    ];
BEGIN
    IF jsonb_typeof(payload) <> 'object'
        OR NOT public.spotter_jsonb_uuid_valid(payload->'event_id')
        OR NOT public.spotter_jsonb_number_valid(payload->'ts_ms', 0, NULL, TRUE, FALSE)
        OR NOT public.spotter_jsonb_text_valid(payload->'trace_id', NULL, FALSE)
        OR NOT public.spotter_jsonb_text_valid(payload->'idempotency_key', NULL, TRUE)
        OR NOT public.spotter_jsonb_text_valid(payload->'type', ARRAY[event_type], FALSE)
    THEN
        RETURN FALSE;
    END IF;

    CASE event_type
        WHEN 'drop-detected' THEN
            RETURN public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, TRUE)
                AND public.spotter_jsonb_url_valid(payload->'url')
                AND public.spotter_jsonb_number_valid(payload->'price_usd', 0, NULL, FALSE, TRUE)
                AND public.spotter_jsonb_text_valid(payload->'source', signal_sources, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'source_confidence', 0, 1, FALSE, FALSE);
        WHEN 'stock-transition' THEN
            RETURN public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'from', stock_statuses, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'to', stock_statuses, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'price_usd', 0, NULL, FALSE, TRUE)
                AND public.spotter_jsonb_number_valid(payload->'proxy_id', 1, NULL, TRUE, TRUE)
                AND public.spotter_jsonb_number_valid(payload->'observation_id', 1, NULL, TRUE, FALSE);
        WHEN 'price-drop' THEN
            RETURN public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'from_price_usd', 0, NULL, FALSE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'to_price_usd', 0, NULL, FALSE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'observation_id', 1, NULL, TRUE, FALSE);
        WHEN 'checkout-attempt-started' THEN
            RETURN public.spotter_jsonb_number_valid(payload->'attempt_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'profile_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'proxy_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_boolean_valid(payload->'dry_run');
        WHEN 'checkout-attempt-succeeded' THEN
            RETURN public.spotter_jsonb_number_valid(payload->'attempt_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'order_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'qty', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'total_usd', 0, NULL, FALSE, FALSE)
                AND public.spotter_jsonb_text_valid(
                    payload->'payment_method',
                    ARRAY['gift_card', 'prepaid_debit', 'real_card'],
                    FALSE
                );
        WHEN 'checkout-attempt-failed' THEN
            RETURN public.spotter_jsonb_number_valid(payload->'attempt_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'external_sku', NULL, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'bucket_slug', NULL, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'classifier_version', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'classifier_confidence', 0, 1, FALSE, FALSE)
                AND public.spotter_jsonb_text_valid(
                    payload->'remediation_action', remediation_actions, TRUE
                );
        WHEN 'retailer-auto-disabled' THEN
            RETURN public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'reason', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'cooldown_s', 0, NULL, TRUE, FALSE);
        WHEN 'captcha-kill-switch-tripped' THEN
            RETURN public.spotter_jsonb_text_valid(payload->'retailer', retailer_slugs, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'success_rate_pct', 0, 100, FALSE, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'window_hours', 1, NULL, TRUE, FALSE);
        WHEN 'retry-scheduled' THEN
            RETURN public.spotter_jsonb_number_valid(payload->'attempt_id', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_text_valid(payload->'bucket_slug', NULL, FALSE)
                AND public.spotter_jsonb_number_valid(payload->'next_attempt_at_ms', 1, NULL, TRUE, FALSE)
                AND public.spotter_jsonb_text_valid(
                    payload->'escalation_action', remediation_actions, TRUE
                );
        ELSE
            RETURN FALSE;
    END CASE;
END;
$$;

ALTER TABLE event_log
    ADD CONSTRAINT event_log_type_ck
        CHECK (type IN (
            'drop-detected',
            'stock-transition',
            'price-drop',
            'checkout-attempt-started',
            'checkout-attempt-succeeded',
            'checkout-attempt-failed',
            'retailer-auto-disabled',
            'captcha-kill-switch-tripped',
            'retry-scheduled'
        )),
    ADD CONSTRAINT event_log_canonical_payload_ck
        CHECK (
            jsonb_typeof(payload_json) = 'object'
            AND payload_json ?& ARRAY['event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key']
            AND jsonb_typeof(payload_json->'event_id') = 'string'
            AND length(payload_json->>'event_id') > 0
            AND jsonb_typeof(payload_json->'type') = 'string'
            AND payload_json->>'type' = type
            AND jsonb_typeof(payload_json->'ts_ms') = 'number'
            AND jsonb_typeof(payload_json->'trace_id') = 'string'
            AND length(payload_json->>'trace_id') > 0
            AND payload_json->>'trace_id' = trace_id
            AND jsonb_typeof(payload_json->'idempotency_key') IN ('string', 'null')
            AND (
                jsonb_typeof(payload_json->'idempotency_key') = 'null'
                OR length(payload_json->>'idempotency_key') > 0
            )
            AND (payload_json->>'idempotency_key') IS NOT DISTINCT FROM idempotency_key
            AND (
                type NOT IN (
                    'checkout-attempt-started',
                    'checkout-attempt-succeeded',
                    'checkout-attempt-failed',
                    'retry-scheduled'
                )
                OR idempotency_key IS NOT NULL
            )
        ),
    ADD CONSTRAINT event_log_payload_shape_ck
        CHECK (
            CASE type
                WHEN 'drop-detected' THEN
                    payload_json ?& ARRAY['retailer', 'external_sku', 'url', 'price_usd', 'source', 'source_confidence']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'retailer', 'external_sku', 'url', 'price_usd', 'source', 'source_confidence'
                    ] = '{}'::jsonb
                WHEN 'stock-transition' THEN
                    payload_json ?& ARRAY['retailer', 'external_sku', 'from', 'to', 'price_usd', 'proxy_id', 'observation_id']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'retailer', 'external_sku', 'from', 'to', 'price_usd', 'proxy_id', 'observation_id'
                    ] = '{}'::jsonb
                WHEN 'price-drop' THEN
                    payload_json ?& ARRAY['retailer', 'external_sku', 'from_price_usd', 'to_price_usd', 'observation_id']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'retailer', 'external_sku', 'from_price_usd', 'to_price_usd', 'observation_id'
                    ] = '{}'::jsonb
                WHEN 'checkout-attempt-started' THEN
                    payload_json ?& ARRAY['attempt_id', 'retailer', 'external_sku', 'profile_id', 'proxy_id', 'dry_run']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'attempt_id', 'retailer', 'external_sku', 'profile_id', 'proxy_id', 'dry_run'
                    ] = '{}'::jsonb
                WHEN 'checkout-attempt-succeeded' THEN
                    payload_json ?& ARRAY['attempt_id', 'order_id', 'retailer', 'external_sku', 'qty', 'total_usd', 'payment_method']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'attempt_id', 'order_id', 'retailer', 'external_sku', 'qty', 'total_usd', 'payment_method'
                    ] = '{}'::jsonb
                WHEN 'checkout-attempt-failed' THEN
                    payload_json ?& ARRAY[
                        'attempt_id', 'retailer', 'external_sku', 'bucket_slug',
                        'classifier_version', 'classifier_confidence', 'remediation_action'
                    ]
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'attempt_id', 'retailer', 'external_sku', 'bucket_slug',
                        'classifier_version', 'classifier_confidence', 'remediation_action'
                    ] = '{}'::jsonb
                WHEN 'retailer-auto-disabled' THEN
                    payload_json ?& ARRAY['retailer', 'reason', 'cooldown_s']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'retailer', 'reason', 'cooldown_s'
                    ] = '{}'::jsonb
                WHEN 'captcha-kill-switch-tripped' THEN
                    payload_json ?& ARRAY['retailer', 'success_rate_pct', 'window_hours']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'retailer', 'success_rate_pct', 'window_hours'
                    ] = '{}'::jsonb
                WHEN 'retry-scheduled' THEN
                    payload_json ?& ARRAY['attempt_id', 'bucket_slug', 'next_attempt_at_ms', 'escalation_action']
                    AND payload_json - ARRAY[
                        'event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key',
                        'attempt_id', 'bucket_slug', 'next_attempt_at_ms', 'escalation_action'
                    ] = '{}'::jsonb
                ELSE false
            END
        ),
    ADD CONSTRAINT event_log_payload_semantics_ck
        CHECK (spotter_event_payload_semantics_valid(payload_json, type));

-- A statement trigger runs before BIGSERIAL defaults are evaluated. Holding
-- this transaction lock through commit keeps visible event IDs commit-ordered,
-- which makes a durable high-water offset safe across concurrent publishers.
CREATE FUNCTION spotter_serialize_event_log_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(3554560861669380179);
    RETURN NULL;
END;
$$;

CREATE TRIGGER event_log_serialize_insert
    BEFORE INSERT ON event_log
    FOR EACH STATEMENT
    EXECUTE FUNCTION spotter_serialize_event_log_insert();

ALTER TABLE event_log ENABLE ALWAYS TRIGGER event_log_serialize_insert;

CREATE UNIQUE INDEX event_log_event_id_uq
    ON event_log (lower(payload_json->>'event_id'))
    WHERE payload_json ? 'event_id';

CREATE INDEX observations_sku_id_id_idx
    ON observations (sku_id, id DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Schema rollback is supported, but the replay rewind and legacy event repair
-- are intentionally not data-reversible.
DROP TRIGGER IF EXISTS event_log_serialize_insert ON event_log;
DROP FUNCTION IF EXISTS spotter_serialize_event_log_insert();

DROP INDEX IF EXISTS event_log_event_id_uq;
DROP INDEX IF EXISTS observations_sku_id_id_idx;
ALTER TABLE event_log
    DROP CONSTRAINT IF EXISTS event_log_payload_semantics_ck,
    DROP CONSTRAINT IF EXISTS event_log_payload_shape_ck,
    DROP CONSTRAINT IF EXISTS event_log_canonical_payload_ck,
    DROP CONSTRAINT IF EXISTS event_log_type_ck;

DROP FUNCTION IF EXISTS spotter_event_payload_semantics_valid(JSONB, TEXT);
DROP FUNCTION IF EXISTS spotter_jsonb_url_valid(JSONB);
DROP FUNCTION IF EXISTS spotter_jsonb_uuid_valid(JSONB);
DROP FUNCTION IF EXISTS spotter_jsonb_boolean_valid(JSONB);
DROP FUNCTION IF EXISTS spotter_jsonb_number_valid(JSONB, NUMERIC, NUMERIC, BOOLEAN, BOOLEAN);
DROP FUNCTION IF EXISTS spotter_jsonb_text_valid(JSONB, TEXT[], BOOLEAN);

DROP INDEX IF EXISTS event_dead_letter_consumer_event_uq;
ALTER TABLE event_dead_letter DROP COLUMN IF EXISTS consumer_name;

ALTER TABLE consumer_offsets
    DROP CONSTRAINT IF EXISTS consumer_offsets_last_event_fence_ck,
    DROP CONSTRAINT IF EXISTS consumer_offsets_failure_state_ck,
    DROP CONSTRAINT IF EXISTS consumer_offsets_failure_count_ck,
    DROP COLUMN IF EXISTS last_failure_code,
    DROP COLUMN IF EXISTS failure_first_seen,
    DROP COLUMN IF EXISTS failure_count,
    DROP COLUMN IF EXISTS failing_event_id,
    DROP COLUMN IF EXISTS last_event_id_fence;
-- +goose StatementEnd
