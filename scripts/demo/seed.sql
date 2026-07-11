-- Demo seed for the readme GIF: synthetic attempts across the taxonomy so
-- `spotter-cli digest --since 24h` renders a realistic operator surface.
--
-- Idempotent; safe to re-run against spotter_dev. Never run against a real
-- environment: the seed uses fake retailer/sku/profile/proxy ids and marks
-- every row with trace_id `demo-*` so a wipe is trivial.

BEGIN;

DELETE FROM attempts WHERE trace_id LIKE 'demo-%';

-- Reuse the retailer + sku that already exist in the dev DB. Profile / proxy
-- are optional on `attempts`, so the demo does not need to fabricate them.
WITH r AS (SELECT id FROM retailers WHERE slug = 'target'),
     s AS (SELECT id FROM sku_allowlist WHERE external_sku = '95120834'),
     b AS (SELECT slug, id FROM failure_buckets)
INSERT INTO attempts (
  retailer_id, sku_id, outcome, bucket_id,
  classifier_version, classifier_confidence,
  playwright_trace_uri, har_uri, dom_snapshot_uri, screenshot_uri,
  proxy_history_json, trace_id, updated_at
)
SELECT
  (SELECT id FROM r),
  (SELECT id FROM s),
  'failure',
  (SELECT id FROM b WHERE b.slug = payload.bucket),
  'v1.1.0',
  payload.conf,
  '', '', '', '', '[]'::jsonb,
  'demo-' || payload.trace,
  now() - (payload.age_min || ' minutes')::interval
FROM (VALUES
  ('captcha_wall_akamai',            0.97,  8, '001'),
  ('captcha_wall_akamai',            0.97, 22, '002'),
  ('captcha_wall_akamai',            0.94, 41, '003'),
  ('captcha_wall_akamai',            0.96, 63, '004'),
  ('captcha_wall_akamai',            0.95, 88, '005'),
  ('captcha_wall_akamai',            0.97,110, '006'),
  ('captcha_wall_akamai',            0.98,133, '007'),
  ('captcha_wall_akamai',            0.96,205, '008'),
  ('captcha_wall_shape',             0.92, 17, '020'),
  ('captcha_wall_shape',             0.93, 55, '021'),
  ('captcha_wall_shape',             0.94, 82, '022'),
  ('captcha_wall_shape',             0.91,164, '023'),
  ('captcha_wall_shape',             0.93,301, '024'),
  ('proxy_ban_subnet',               0.90, 11, '030'),
  ('proxy_ban_subnet',               0.90, 46, '031'),
  ('proxy_ban_subnet',               0.89, 71, '032'),
  ('proxy_ban_subnet',               0.91,120, '033'),
  ('retailer_429',                   0.99, 24, '040'),
  ('retailer_429',                   0.99, 66, '041'),
  ('retailer_429',                   0.99,148, '042'),
  ('payment_declined',               0.98, 33, '050'),
  ('payment_declined',               0.98, 91, '051'),
  ('payment_declined',               0.97,212, '052'),
  ('payment_gift_card_zero_balance', 1.00, 44, '060'),
  ('shipping_address_rejected',      0.95, 77, '070'),
  ('shipping_address_rejected',      0.94,180, '071'),
  ('profile_velocity_hit',           1.00, 12, '080'),
  ('profile_velocity_hit',           1.00, 58, '081'),
  ('session_expired',                0.90, 95, '090'),
  ('dom_hydration_race',             0.85,140, '100'),
  ('stock_flip_lost_race',           0.88, 29, '110'),
  ('stock_flip_lost_race',           0.87, 74, '111'),
  ('unclassified',                    NULL,167, '900'),
  ('unclassified',                    NULL,244, '901')
) AS payload(bucket, conf, age_min, trace);

COMMIT;

SELECT slug, count(*) AS n
  FROM attempts a
  JOIN failure_buckets b ON b.id = a.bucket_id
 WHERE trace_id LIKE 'demo-%'
 GROUP BY slug
 ORDER BY n DESC;
