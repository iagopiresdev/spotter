-- +goose Up
-- +goose StatementBegin
ALTER TABLE sku_allowlist
    ADD COLUMN IF NOT EXISTS enabled BOOLEAN NOT NULL DEFAULT true;

INSERT INTO retailers (slug, rate_limit_hint, region, posture_ref)
VALUES (
    'pokemoncenter_us',
    '30s',
    'US',
    'docs/retailers/pokemoncenter_us.md'
)
ON CONFLICT (slug) DO UPDATE
SET rate_limit_hint = COALESCE(retailers.rate_limit_hint, EXCLUDED.rate_limit_hint),
    posture_ref = COALESCE(retailers.posture_ref, EXCLUDED.posture_ref),
    updated_at = now();

UPDATE retailers
   SET rate_limit_hint = COALESCE(rate_limit_hint, '8s'),
       posture_ref = COALESCE(posture_ref, 'docs/retailers/target.md'),
       updated_at = now()
 WHERE slug = 'target'
   AND (rate_limit_hint IS NULL OR posture_ref IS NULL);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Retailer and allowlist rows can own historical data after this migration is
-- applied. Preserve those rows, the enabled flag, and operator-owned Target
-- settings on rollback; the Up migration is idempotent when applied again.
SELECT 1;
-- +goose StatementEnd
