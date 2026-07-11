-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS retailer_request_state (
    retailer_id BIGINT PRIMARY KEY REFERENCES retailers(id) ON DELETE CASCADE,
    next_request_at TIMESTAMPTZ,
    consecutive_challenge_failures INT NOT NULL DEFAULT 0,
    last_failure_code TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT retailer_request_state_failure_count_ck
        CHECK (consecutive_challenge_failures >= 0),
    CONSTRAINT retailer_request_state_failure_code_ck
        CHECK (
            last_failure_code IS NULL
            OR last_failure_code ~ '^[a-z0-9_]{1,64}$'
        )
);

INSERT INTO retailer_request_state (retailer_id)
SELECT id
  FROM retailers
ON CONFLICT (retailer_id) DO NOTHING;

CREATE INDEX IF NOT EXISTS retailer_request_state_next_request_idx
    ON retailer_request_state (next_request_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Retailer deadlines prevent premature traffic after rollback and restart.
-- Preserve the safety state so this migration can be reapplied without loss.
SELECT 1;
-- +goose StatementEnd
