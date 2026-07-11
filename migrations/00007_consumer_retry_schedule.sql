-- +goose Up
-- +goose StatementBegin
ALTER TABLE consumer_offsets
    ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ;

UPDATE consumer_offsets
   SET next_retry_at = NULL
 WHERE failing_event_id IS NULL
   AND next_retry_at IS NOT NULL;

UPDATE consumer_offsets
   SET next_retry_at = now()
 WHERE failing_event_id IS NOT NULL
   AND next_retry_at IS NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
          FROM pg_constraint
         WHERE conrelid = 'consumer_offsets'::regclass
           AND conname = 'consumer_offsets_retry_state_ck'
    ) THEN
        ALTER TABLE consumer_offsets
            ADD CONSTRAINT consumer_offsets_retry_state_ck
                CHECK (
                    (failing_event_id IS NULL AND next_retry_at IS NULL)
                    OR (failing_event_id IS NOT NULL AND next_retry_at IS NOT NULL)
                );
    END IF;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Clear retry deadlines so the previous relay binary can update failure state
-- without leaving an orphan deadline before a later reapply.
ALTER TABLE consumer_offsets
    DROP CONSTRAINT IF EXISTS consumer_offsets_retry_state_ck;

UPDATE consumer_offsets
   SET next_retry_at = NULL
 WHERE next_retry_at IS NOT NULL;
-- +goose StatementEnd
