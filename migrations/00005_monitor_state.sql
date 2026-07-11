-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS monitor_state (
    sku_id BIGINT PRIMARY KEY REFERENCES sku_allowlist(id) ON DELETE CASCADE,
    health TEXT NOT NULL DEFAULT 'pending'
        CHECK (health IN ('pending', 'healthy', 'degraded')),
    last_attempt_at TIMESTAMPTZ,
    last_success_at TIMESTAMPTZ,
    last_observation_id BIGINT REFERENCES observations(id) ON DELETE SET NULL,
    last_failure_code TEXT,
    consecutive_failures INT NOT NULL DEFAULT 0,
    next_poll_at TIMESTAMPTZ,
    last_trace_id TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (consecutive_failures >= 0),
    CHECK (
        last_failure_code IS NULL
        OR last_failure_code ~ '^[a-z0-9_]{1,64}$'
    ),
    CHECK (
        (health = 'healthy' AND consecutive_failures = 0 AND last_failure_code IS NULL)
        OR health <> 'healthy'
    )
);

CREATE INDEX IF NOT EXISTS monitor_state_health_next_poll_idx
    ON monitor_state (health, next_poll_at);

CREATE INDEX IF NOT EXISTS monitor_state_last_success_idx
    ON monitor_state (last_success_at DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Monitor state is operational history. Preserve it on rollback; the Up
-- migration is idempotent if this version is applied again.
SELECT 1;
-- +goose StatementEnd
