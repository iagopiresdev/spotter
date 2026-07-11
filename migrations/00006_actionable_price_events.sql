-- +goose Up
-- +goose StatementBegin
ALTER TABLE monitor_state
    ADD COLUMN IF NOT EXISTS last_known_price_usd NUMERIC(12,2),
    ADD COLUMN IF NOT EXISTS last_known_status TEXT;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
          FROM pg_constraint
         WHERE conrelid = 'monitor_state'::regclass
           AND conname = 'monitor_state_last_known_price_ck'
    ) THEN
        ALTER TABLE monitor_state
            ADD CONSTRAINT monitor_state_last_known_price_ck
                CHECK (last_known_price_usd IS NULL OR last_known_price_usd >= 0);
    END IF;
    IF NOT EXISTS (
        SELECT 1
          FROM pg_constraint
         WHERE conrelid = 'monitor_state'::regclass
           AND conname = 'monitor_state_last_known_status_ck'
    ) THEN
        ALTER TABLE monitor_state
            ADD CONSTRAINT monitor_state_last_known_status_ck
                CHECK (
                    last_known_status IS NULL
                    OR last_known_status IN ('in_stock', 'out_of_stock', 'preorder')
                );
    END IF;
END;
$$;

UPDATE monitor_state AS state
	SET last_known_price_usd = (
	       SELECT observation.price_usd
         FROM observations AS observation
        WHERE observation.sku_id = state.sku_id
          AND observation.id <= state.last_observation_id
          AND observation.price_usd IS NOT NULL
          AND observation.price_usd >= 0
        ORDER BY observation.id DESC
	       LIMIT 1
	   ),
	       last_known_status = (
	       SELECT observation.status
         FROM observations AS observation
        WHERE observation.sku_id = state.sku_id
          AND observation.id <= state.last_observation_id
	         AND observation.status IN ('in_stock', 'out_of_stock', 'preorder')
        ORDER BY observation.id DESC
	       LIMIT 1
	   );

CREATE OR REPLACE FUNCTION spotter_event_common_payload_semantics_valid(
    payload JSONB,
    event_type TEXT
) RETURNS BOOLEAN
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
    SELECT COALESCE(
        jsonb_typeof(payload) = 'object'
        AND public.spotter_jsonb_uuid_valid(payload->'event_id')
        AND public.spotter_jsonb_number_valid(payload->'ts_ms', 0, NULL, TRUE, FALSE)
        AND public.spotter_jsonb_text_valid(payload->'trace_id', NULL, FALSE)
        AND public.spotter_jsonb_text_valid(payload->'idempotency_key', NULL, TRUE)
        AND public.spotter_jsonb_text_valid(payload->'type', ARRAY[event_type], FALSE),
        FALSE
    );
$$;

CREATE OR REPLACE FUNCTION spotter_event_domain_fields(event_type TEXT)
RETURNS TEXT[]
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog, public
AS $$
    SELECT CASE event_type
        WHEN 'drop-detected' THEN
            ARRAY['retailer', 'external_sku', 'url', 'price_usd', 'source', 'source_confidence']
        WHEN 'stock-transition' THEN
            ARRAY['retailer', 'external_sku', 'from', 'to', 'price_usd', 'proxy_id', 'observation_id']
        WHEN 'price-drop' THEN
            ARRAY['retailer', 'external_sku', 'from_price_usd', 'to_price_usd', 'observation_id']
        WHEN 'price-available' THEN
            ARRAY['retailer', 'external_sku', 'price_usd', 'observation_id']
        WHEN 'checkout-attempt-started' THEN
            ARRAY['attempt_id', 'retailer', 'external_sku', 'profile_id', 'proxy_id', 'dry_run']
        WHEN 'checkout-attempt-succeeded' THEN
            ARRAY['attempt_id', 'order_id', 'retailer', 'external_sku', 'qty', 'total_usd', 'payment_method']
        WHEN 'checkout-attempt-failed' THEN
            ARRAY[
                'attempt_id', 'retailer', 'external_sku', 'bucket_slug',
                'classifier_version', 'classifier_confidence', 'remediation_action'
            ]
        WHEN 'retailer-auto-disabled' THEN
            ARRAY['retailer', 'reason', 'cooldown_s']
        WHEN 'captcha-kill-switch-tripped' THEN
            ARRAY['retailer', 'success_rate_pct', 'window_hours']
        WHEN 'retry-scheduled' THEN
            ARRAY['attempt_id', 'bucket_slug', 'next_attempt_at_ms', 'escalation_action']
        ELSE NULL
    END;
$$;

ALTER TABLE event_log
    DROP CONSTRAINT event_log_type_ck,
    DROP CONSTRAINT event_log_payload_shape_ck,
    DROP CONSTRAINT event_log_payload_semantics_ck;

ALTER TABLE event_log
    ADD CONSTRAINT event_log_type_ck
        CHECK (type IN (
            'drop-detected',
            'stock-transition',
            'price-drop',
            'price-available',
            'checkout-attempt-started',
            'checkout-attempt-succeeded',
            'checkout-attempt-failed',
            'retailer-auto-disabled',
            'captcha-kill-switch-tripped',
            'retry-scheduled'
        )),
    ADD CONSTRAINT event_log_payload_shape_ck
        CHECK (
            public.spotter_event_domain_fields(type) IS NOT NULL
            AND payload_json ?& public.spotter_event_domain_fields(type)
            AND payload_json - (
                ARRAY['event_id', 'type', 'ts_ms', 'trace_id', 'idempotency_key']
                || public.spotter_event_domain_fields(type)
            ) = '{}'::jsonb
        ),
	   ADD CONSTRAINT event_log_payload_semantics_ck
	       CHECK (
	           CASE type
	               WHEN 'price-available' THEN
	                   public.spotter_event_common_payload_semantics_valid(payload_json, type)
	                   AND public.spotter_jsonb_text_valid(payload_json->'retailer', ARRAY[
                        'target', 'walmart', 'bestbuy', 'gamestop', 'samsclub', 'amazon',
                        'pokemoncenter_us', 'pokemoncenter_jp', 'rakuten', 'yodobashi'
                    ], FALSE)
                    AND public.spotter_jsonb_text_valid(payload_json->'external_sku', NULL, FALSE)
                    AND public.spotter_jsonb_number_valid(payload_json->'price_usd', 0, NULL, FALSE, FALSE)
                    AND public.spotter_jsonb_number_valid(payload_json->'observation_id', 1, NULL, TRUE, FALSE)
                ELSE public.spotter_event_payload_semantics_valid(payload_json, type)
            END
        );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Price availability events and monitor price baselines are operational history.
-- Preserve them on rollback; the Up migration is idempotent after this no-op.
SELECT 1;
-- +goose StatementEnd
