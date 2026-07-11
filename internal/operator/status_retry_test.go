package operator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestConsumerStatusExposesPersistedRetryDeadline(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC().Truncate(time.Microsecond)
	consumerName := fmt.Sprintf("test.retry-status.%d", now.UnixNano())
	traceID := fmt.Sprintf("operator-retry-status-%d", now.UnixNano())
	eventUUID := uuid.NewString()

	var eventID int64
	if err := db.QueryRow(`
		INSERT INTO event_log (type, payload_json, trace_id)
		VALUES (
		    'price-available',
		    jsonb_build_object(
		        'event_id', $1::text,
		        'type', 'price-available',
		        'ts_ms', (EXTRACT(EPOCH FROM $3::timestamptz) * 1000)::bigint,
		        'trace_id', $2::text,
		        'idempotency_key', NULL,
		        'retailer', 'pokemoncenter_us',
		        'external_sku', 'OPERATOR-RETRY-STATUS',
		        'price_usd', 19.99,
		        'observation_id', 1
		    ),
		    $2::text
		)
		RETURNING id
	`, eventUUID, traceID, now).Scan(&eventID); err != nil {
		t.Fatalf("insert retry status event: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, consumerName)
		_, _ = db.Exec(`DELETE FROM event_log WHERE id = $1`, eventID)
	})

	retryAt := now.Add(5 * time.Minute)
	if _, err := db.Exec(`
		INSERT INTO consumer_offsets (
		    consumer_name, last_event_id, last_event_id_fence,
		    failing_event_id, failure_count, failure_first_seen,
		    last_failure_code, next_retry_at, updated_at
		)
		VALUES ($1, 0, 0, $2, 1, $3, 'telegram_rate_limited', $4, $3)
	`, consumerName, eventID, now, retryAt); err != nil {
		t.Fatalf("insert retry status: %v", err)
	}

	statuses, err := (&Store{DB: db}).consumerStatuses(context.Background(), eventID, now, "")
	if err != nil {
		t.Fatalf("consumerStatuses: %v", err)
	}
	status := findConsumer(t, statuses, consumerName)
	if status.NextRetryAt == nil || !status.NextRetryAt.Equal(retryAt) {
		t.Fatalf("next retry = %v, want %s", status.NextRetryAt, retryAt)
	}
	if status.FailureCount != 1 || status.LastFailureCode == nil || *status.LastFailureCode != "telegram_rate_limited" {
		t.Fatalf("retry status = %+v", status)
	}
}
