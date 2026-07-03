-- +goose Up
-- +goose StatementBegin
--
-- Seed retry_policies for every currently-known failure bucket.
--
-- Rationale per bucket:
--   * captcha walls: retry once after a 45s cool-down and rotate proxy;
--     no point burning attempts against the same IP.
--   * retailer_403/418/429: exponential backoff up to 3 attempts, then
--     rotate proxy. 429 gets a higher base delay because retailers usually
--     publish a Retry-After hint we should respect.
--   * retailer_5xx: 5 exponential attempts — server-side transients recover.
--   * profile_velocity_hit: no retry; rotate profile.
--   * account_flagged: no retry; page operator.
--   * payment_declined + gift_card_zero: no retry; rotate profile OR page.
--   * shipping_address_rejected: 2 attempts (address service can be flaky);
--     if still failing, page.
--   * dom_hydration_race, iframe_load_failed, playwright_timeout: 3 attempts,
--     exponential. Real transients.
--   * session_expired: 1 attempt, rotate profile (re-auth on next attempt).
--   * otp_gate, three_ds_challenge: no retry; page.
--   * stock_flip_lost_race: 1 attempt (in case we saw a phantom OOS).
--   * network_partition: 4 attempts, exponential.
--   * proxy_ban_subnet: 1 attempt, switch provider zone.
--   * parser_regression: no retry; page. Parser needs a code fix.
--   * unclassified: no retry; page (do NOT swallow unknown failures).
--
-- The retry_policies table stores base delay + jitter overloaded into
-- jitter_ms (see Engine.loadPolicy for the reason). Values here are the
-- BASE DELAY in milliseconds; the engine derives jitter as half of that.

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 2, 45000, 'rotate_proxy', 60 FROM failure_buckets WHERE slug = 'captcha_wall_akamai'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 2, 45000, 'rotate_proxy', 60 FROM failure_buckets WHERE slug = 'captcha_wall_shape'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 15000, 'rotate_proxy', 120 FROM failure_buckets WHERE slug = 'retailer_403'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 15000, 'rotate_proxy', 120 FROM failure_buckets WHERE slug = 'retailer_418'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 30000, 'rotate_proxy', 60 FROM failure_buckets WHERE slug = 'retailer_429'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 5, 2000, 'page_operator', 30 FROM failure_buckets WHERE slug = 'retailer_5xx'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'rotate_profile', 300 FROM failure_buckets WHERE slug = 'profile_velocity_hit'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 600 FROM failure_buckets WHERE slug = 'account_flagged'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'rotate_profile', 60 FROM failure_buckets WHERE slug = 'payment_declined'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 60 FROM failure_buckets WHERE slug = 'payment_gift_card_zero_balance'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'linear', 2, 3000, 'page_operator', 60 FROM failure_buckets WHERE slug = 'shipping_address_rejected'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 500, 'page_operator', 30 FROM failure_buckets WHERE slug = 'dom_hydration_race'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 1000, 'page_operator', 30 FROM failure_buckets WHERE slug = 'iframe_load_failed'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 3, 1000, 'page_operator', 30 FROM failure_buckets WHERE slug = 'playwright_timeout'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 1, 500, 'rotate_profile', 60 FROM failure_buckets WHERE slug = 'session_expired'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 60 FROM failure_buckets WHERE slug = 'otp_gate'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 60 FROM failure_buckets WHERE slug = 'three_ds_challenge'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 1, 2000, 'disable_sku_temp', 180 FROM failure_buckets WHERE slug = 'stock_flip_lost_race'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'exponential', 4, 2000, 'rotate_proxy', 30 FROM failure_buckets WHERE slug = 'network_partition'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 1, 1000, 'switch_provider_zone', 60 FROM failure_buckets WHERE slug = 'proxy_ban_subnet'
ON CONFLICT (bucket_id) DO NOTHING;

INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 300 FROM failure_buckets WHERE slug = 'parser_regression'
ON CONFLICT (bucket_id) DO NOTHING;
INSERT INTO retry_policies (bucket_id, backoff_strategy, max_attempts, jitter_ms, escalation_action, cooldown_after_escalation_s)
SELECT id, 'fixed', 0, 0, 'page_operator', 300 FROM failure_buckets WHERE slug = 'unclassified'
ON CONFLICT (bucket_id) DO NOTHING;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM retry_policies;
-- +goose StatementEnd
