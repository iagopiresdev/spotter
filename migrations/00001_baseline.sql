-- +goose Up
-- +goose StatementBegin
CREATE TABLE retailers (
    id BIGSERIAL PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    rate_limit_hint TEXT,
    region TEXT NOT NULL,
    posture_ref TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE failure_buckets (
    id BIGSERIAL PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL,
    evidence_required_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE profiles (
    id BIGSERIAL PRIMARY KEY,
    label TEXT NOT NULL,
    account_ref TEXT,
    account_email_masked TEXT,
    account_ciphertext BYTEA,
    payment_ciphertext BYTEA,
    shipping_address_ciphertext BYTEA,
    fingerprint_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE proxies (
    id BIGSERIAL PRIMARY KEY,
    provider TEXT NOT NULL,
    zone TEXT,
    endpoint TEXT NOT NULL,
    credentials_ref TEXT,
    asn TEXT,
    country TEXT NOT NULL,
    sticky_ttl_s INT,
    health_score INT NOT NULL DEFAULT 100,
    ban_events INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE sku_allowlist (
    id BIGSERIAL PRIMARY KEY,
    retailer_id BIGINT NOT NULL REFERENCES retailers(id),
    external_sku TEXT NOT NULL,
    label TEXT NOT NULL,
    auto_checkout BOOLEAN NOT NULL DEFAULT false,
    max_qty_per_drop INT NOT NULL DEFAULT 1,
    price_ceiling_usd NUMERIC(12,2),
    regions TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (retailer_id, external_sku)
);

CREATE TABLE observations (
    id BIGSERIAL PRIMARY KEY,
    sku_id BIGINT NOT NULL REFERENCES sku_allowlist(id),
    proxy_id BIGINT REFERENCES proxies(id),
    status TEXT NOT NULL,
    price_usd NUMERIC(12,2),
    raw_hash TEXT NOT NULL,
    ts TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE event_log (
    id BIGSERIAL PRIMARY KEY,
    type TEXT NOT NULL,
    payload_json JSONB NOT NULL,
    idempotency_key TEXT,
    trace_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_by TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[]
);

CREATE UNIQUE INDEX event_log_idempotency_key_uq
    ON event_log (idempotency_key)
    WHERE idempotency_key IS NOT NULL;

CREATE TABLE consumer_offsets (
    consumer_name TEXT PRIMARY KEY,
    last_event_id BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE event_dead_letter (
    id BIGSERIAL PRIMARY KEY,
    event_id BIGINT NOT NULL REFERENCES event_log(id),
    reason TEXT NOT NULL,
    attempts INT NOT NULL DEFAULT 0,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE attempts (
    id BIGSERIAL PRIMARY KEY,
    retailer_id BIGINT NOT NULL REFERENCES retailers(id),
    sku_id BIGINT NOT NULL REFERENCES sku_allowlist(id),
    profile_id BIGINT REFERENCES profiles(id),
    proxy_id BIGINT REFERENCES proxies(id),
    drop_window_id TEXT,
    outcome TEXT NOT NULL,
    bucket_id BIGINT REFERENCES failure_buckets(id),
    classifier_version TEXT,
    classifier_confidence NUMERIC(5,4),
    playwright_trace_uri TEXT NOT NULL,
    har_uri TEXT NOT NULL,
    dom_snapshot_uri TEXT NOT NULL,
    screenshot_uri TEXT NOT NULL,
    proxy_history_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    captcha_call_ids TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    remediation_action TEXT,
    remediation_outcome TEXT,
    trace_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (profile_id, drop_window_id, retailer_id)
);

CREATE TABLE classifier_suggestions (
    id BIGSERIAL PRIMARY KEY,
    attempt_id BIGINT NOT NULL REFERENCES attempts(id),
    proposed_bucket_id BIGINT NOT NULL REFERENCES failure_buckets(id),
    confidence NUMERIC(5,4) NOT NULL,
    rationale_redacted TEXT NOT NULL,
    promoted_at TIMESTAMPTZ,
    promoted_by TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE retry_policies (
    bucket_id BIGINT PRIMARY KEY REFERENCES failure_buckets(id),
    backoff_strategy TEXT NOT NULL,
    max_attempts INT NOT NULL,
    jitter_ms INT NOT NULL,
    escalation_action TEXT NOT NULL,
    cooldown_after_escalation_s INT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE proxy_burn_events (
    id BIGSERIAL PRIMARY KEY,
    proxy_id BIGINT NOT NULL REFERENCES proxies(id),
    retailer_id BIGINT NOT NULL REFERENCES retailers(id),
    event TEXT NOT NULL,
    ts TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE captcha_attempts (
    id BIGSERIAL PRIMARY KEY,
    retailer_id BIGINT NOT NULL REFERENCES retailers(id),
    solver TEXT NOT NULL,
    kind TEXT NOT NULL,
    cost_usd NUMERIC(12,2) NOT NULL DEFAULT 0,
    latency_ms INT NOT NULL,
    outcome TEXT NOT NULL,
    attempt_id BIGINT REFERENCES attempts(id),
    ts TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE orders (
    id BIGSERIAL PRIMARY KEY,
    attempt_id BIGINT NOT NULL REFERENCES attempts(id),
    retailer_id BIGINT NOT NULL REFERENCES retailers(id),
    sku_id BIGINT NOT NULL REFERENCES sku_allowlist(id),
    qty INT NOT NULL,
    total_usd NUMERIC(12,2) NOT NULL,
    idempotency_key TEXT NOT NULL UNIQUE,
    payment_method TEXT NOT NULL,
    masked_pan_last4 TEXT,
    ts TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE sources (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    median_latency_ms INT,
    true_positive_rate NUMERIC(5,4),
    false_positive_rate NUMERIC(5,4),
    last_signal_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE system_state (
    key TEXT PRIMARY KEY,
    value_json JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by TEXT NOT NULL
);

CREATE TABLE slo_definitions (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    target_pct NUMERIC(5,2) NOT NULL,
    "window" TEXT NOT NULL,
    alert_channel TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE audit_log (
    id BIGSERIAL PRIMARY KEY,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    subject_type TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    ts TIMESTAMPTZ NOT NULL DEFAULT now(),
    redacted_payload_json JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX attempts_bucket_id_idx ON attempts (bucket_id);
CREATE INDEX attempts_trace_id_idx ON attempts (trace_id);
CREATE INDEX observations_sku_id_ts_idx ON observations (sku_id, ts DESC);
CREATE INDEX event_log_processed_by_id_idx ON event_log (processed_by, id);
CREATE INDEX event_dead_letter_event_id_idx ON event_dead_letter (event_id);
CREATE INDEX captcha_attempts_retailer_id_ts_idx ON captcha_attempts (retailer_id, ts DESC);
CREATE INDEX audit_log_actor_ts_idx ON audit_log (actor, ts DESC);

INSERT INTO failure_buckets (slug, description, evidence_required_json) VALUES
    ('retailer_403', 'Retailer returned HTTP 403 for a monitor or checkout request.', '["status_code","proxy_id","trace_id"]'::jsonb),
    ('retailer_418', 'Retailer returned HTTP 418 or equivalent bot-defense response.', '["status_code","proxy_id","trace_id"]'::jsonb),
    ('retailer_429', 'Retailer rate-limited the request.', '["status_code","rate_limit_hint","trace_id"]'::jsonb),
    ('retailer_5xx', 'Retailer returned a server-side error.', '["status_code","endpoint","trace_id"]'::jsonb),
    ('captcha_wall_akamai', 'Akamai captcha wall blocked progress.', '["screenshot_uri","solver","trace_id"]'::jsonb),
    ('captcha_wall_shape', 'Shape captcha wall blocked progress.', '["screenshot_uri","solver","trace_id"]'::jsonb),
    ('stock_flip_lost_race', 'Stock changed before checkout could reserve the item.', '["sku_id","event_id","trace_id"]'::jsonb),
    ('profile_velocity_hit', 'Profile velocity rule blocked another attempt in the same drop window.', '["profile_id","drop_window_id","trace_id"]'::jsonb),
    ('payment_declined', 'Payment method was declined by the retailer or processor.', '["attempt_id","payment_method","trace_id"]'::jsonb),
    ('payment_gift_card_zero_balance', 'Gift-card balance was zero or insufficient.', '["attempt_id","payment_method","trace_id"]'::jsonb),
    ('shipping_address_rejected', 'Retailer rejected the shipping address.', '["attempt_id","field_errors","trace_id"]'::jsonb),
    ('account_flagged', 'Retailer account was flagged or blocked from checkout.', '["profile_id","trace_id","screenshot_uri"]'::jsonb),
    ('session_expired', 'Browser session expired before checkout completed.', '["profile_id","trace_id","dom_snapshot_uri"]'::jsonb),
    ('playwright_timeout', 'Playwright operation exceeded its timeout.', '["trace_id","playwright_trace_uri","step"]'::jsonb),
    ('parser_regression', 'Retailer response could not be parsed by the current parser.', '["raw_hash","parser_version","trace_id"]'::jsonb),
    ('dom_hydration_race', 'Page hydration changed the DOM during form fill or submit.', '["dom_snapshot_uri","trace_id","step"]'::jsonb),
    ('iframe_load_failed', 'Required iframe failed to load or become interactive.', '["dom_snapshot_uri","trace_id","frame_url"]'::jsonb),
    ('otp_gate', 'Checkout encountered a one-time-password challenge.', '["profile_id","trace_id","screenshot_uri"]'::jsonb),
    ('three_ds_challenge', 'Checkout encountered a 3DS payment challenge.', '["attempt_id","trace_id","screenshot_uri"]'::jsonb),
    ('network_partition', 'Network path failed between worker and retailer.', '["proxy_id","trace_id","error"]'::jsonb),
    ('proxy_ban_subnet', 'Proxy subnet was banned or degraded for the retailer.', '["proxy_id","retailer_id","trace_id"]'::jsonb),
    ('unclassified', 'Failure has not been promoted into a real bucket yet.', '["trace_id","redacted_signature"]'::jsonb);

INSERT INTO retailers (slug, rate_limit_hint, region, posture_ref)
VALUES ('target', NULL, 'US', NULL);

INSERT INTO system_state (key, value_json, updated_by) VALUES
    ('checkout_enabled', 'false'::jsonb, 'migration'),
    ('quiet_hours', '"02:00-10:00"'::jsonb, 'migration');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS audit_log;
DROP TABLE IF EXISTS slo_definitions;
DROP TABLE IF EXISTS system_state;
DROP TABLE IF EXISTS sources;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS captcha_attempts;
DROP TABLE IF EXISTS proxy_burn_events;
DROP TABLE IF EXISTS retry_policies;
DROP TABLE IF EXISTS classifier_suggestions;
DROP TABLE IF EXISTS attempts;
DROP TABLE IF EXISTS event_dead_letter;
DROP TABLE IF EXISTS consumer_offsets;
DROP TABLE IF EXISTS event_log;
DROP TABLE IF EXISTS observations;
DROP TABLE IF EXISTS sku_allowlist;
DROP TABLE IF EXISTS proxies;
DROP TABLE IF EXISTS profiles;
DROP TABLE IF EXISTS failure_buckets;
DROP TABLE IF EXISTS retailers;
-- +goose StatementEnd
