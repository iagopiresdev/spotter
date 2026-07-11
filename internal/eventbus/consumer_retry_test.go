package eventbus

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestConsumerTransientRetryDeadlineSurvivesRestart(t *testing.T) {
	db := openDB(t)
	name := "test.retry-restart." + uuid.NewString()
	traceID := "trace-retry-restart-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	eventID := publishEvent(t, db, testEvent(t, traceID, nil))
	setOffset(t, db, name, eventID-1)

	var attempts int
	attempted := make(chan time.Time, 2)
	newConsumer := func() *Consumer {
		return &Consumer{
			Name:           name,
			DSN:            testDSN(t),
			DB:             db,
			PollInterval:   20 * time.Millisecond,
			RetryThreshold: 3,
			RetryBase:      300 * time.Millisecond,
			RetryMax:       300 * time.Millisecond,
			Handler: func(context.Context, Row) error {
				attempts++
				attempted <- time.Now()
				if attempts == 1 {
					return transientTestError{}
				}
				return nil
			},
		}
	}

	cancel, errorsCh := startConsumer(t, newConsumer())
	select {
	case <-attempted:
	case <-time.After(time.Second):
		t.Fatal("consumer did not make the first attempt")
	}
	var retryAt time.Time
	eventually(t, time.Second, func() bool {
		return db.QueryRow(`
			SELECT next_retry_at
			  FROM consumer_offsets
			 WHERE consumer_name = $1
		`, name).Scan(&retryAt) == nil
	})
	stopConsumer(t, cancel, errorsCh)

	cancel, errorsCh = startConsumer(t, newConsumer())
	remaining := time.Until(retryAt)
	if remaining > 40*time.Millisecond {
		select {
		case <-attempted:
			t.Fatal("consumer retried before the persisted deadline")
		case <-time.After(remaining / 2):
		}
	}
	select {
	case retriedAt := <-attempted:
		if retriedAt.Before(retryAt.Add(-20 * time.Millisecond)) {
			t.Fatalf("retry at %s before persisted deadline %s", retriedAt, retryAt)
		}
	case <-time.After(time.Until(retryAt) + time.Second):
		t.Fatal("consumer did not retry after the persisted deadline")
	}
	eventually(t, time.Second, func() bool {
		var offset int64
		return db.QueryRow(`SELECT last_event_id FROM consumer_offsets WHERE consumer_name = $1`, name).Scan(&offset) == nil && offset == eventID
	})
	stopConsumer(t, cancel, errorsCh)
}

type transientTestError struct{}

func (transientTestError) Error() string       { return "transient test failure" }
func (transientTestError) FailureCode() string { return "transient_test_failure" }
func (transientTestError) Retryable() bool     { return true }

func TestPendingRetryDelayReturnsStoreErrors(t *testing.T) {
	db := openDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	consumer := &Consumer{Name: "test.closed-retry-store", DB: db}
	if _, err := consumer.pendingRetryDelay(context.Background(), 1); err == nil {
		t.Fatal("pending retry lookup swallowed a database error")
	}
}
