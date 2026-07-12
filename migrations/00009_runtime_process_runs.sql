-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS runtime_process_runs (
    id BIGSERIAL PRIMARY KEY,
    process_name TEXT NOT NULL,
    instance_id UUID NOT NULL UNIQUE,
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    stopped_at TIMESTAMPTZ,
    stop_code TEXT,
    unclean_restart BOOLEAN NOT NULL DEFAULT false,
    CONSTRAINT runtime_process_runs_name_ck
        CHECK (process_name IN ('tracker', 'alert_relay')),
    CONSTRAINT runtime_process_runs_stop_code_ck
        CHECK (
            stop_code IS NULL
            OR stop_code ~ '^[a-z0-9_]{1,64}$'
        ),
    CONSTRAINT runtime_process_runs_stop_state_ck
        CHECK (
            (stopped_at IS NULL AND stop_code IS NULL)
            OR (stopped_at IS NOT NULL AND stop_code IS NOT NULL)
        ),
    CONSTRAINT runtime_process_runs_timestamps_ck
        CHECK (
            last_heartbeat_at >= started_at
            AND (stopped_at IS NULL OR stopped_at >= last_heartbeat_at)
        )
);

CREATE INDEX IF NOT EXISTS runtime_process_runs_latest_idx
    ON runtime_process_runs (process_name, id DESC);

CREATE INDEX IF NOT EXISTS runtime_process_runs_active_idx
    ON runtime_process_runs (process_name, last_heartbeat_at DESC)
    WHERE stopped_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Process run history is operational evidence. Preserve it on rollback so a
-- later reapply cannot hide an unclean restart or reset lifecycle counters.
SELECT 1;
-- +goose StatementEnd
