package eventbus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

func insertWithoutNotify(t *testing.T, db *sql.DB, env Envelope) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
		RETURNING id
	`, env.Type, string(env.Payload), env.IdempotencyKey, env.TraceID).Scan(&id); err != nil {
		t.Fatalf("insert without notify: %v", err)
	}
	return id
}

func setOffset(t *testing.T, db *sql.DB, consumerName string, eventID int64) {
	t.Helper()
	if _, err := db.Exec(`
		INSERT INTO consumer_offsets (consumer_name, last_event_id, last_event_id_fence)
		VALUES ($1, $2, $2)
		ON CONFLICT (consumer_name) DO UPDATE
		   SET last_event_id = EXCLUDED.last_event_id,
		       last_event_id_fence = EXCLUDED.last_event_id,
		       failing_event_id = NULL,
		       failure_count = 0,
		       failure_first_seen = NULL,
		       last_failure_code = NULL,
		       next_retry_at = NULL,
		       updated_at = now()
	`, consumerName, eventID); err != nil {
		t.Fatalf("set offset: %v", err)
	}
}

func maxEventID(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM event_log`).Scan(&id); err != nil {
		t.Fatalf("max event id: %v", err)
	}
	return id
}

func startConsumer(t *testing.T, consumer *Consumer) (context.CancelFunc, <-chan error) {
	t.Helper()
	ready := make(chan struct{}, 1)
	consumer.Ready = ready
	ctx, cancel := context.WithCancel(context.Background())
	errorsCh := make(chan error, 1)
	go func() { errorsCh <- consumer.Run(ctx) }()
	select {
	case <-ready:
		return cancel, errorsCh
	case err := <-errorsCh:
		cancel()
		t.Fatalf("consumer stopped before ready: %v", err)
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("consumer did not become ready")
	}
	return nil, nil
}

func stopConsumer(t *testing.T, cancel context.CancelFunc, errorsCh <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-errorsCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("consumer shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not stop")
	}
}

func eventually(t *testing.T, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition did not become true before timeout")
}

func TestConsumerRejectsNamesThatCannotRoundTripThroughProcessedBy(t *testing.T) {
	consumer := &Consumer{
		Name:    "orders,primary",
		DSN:     "unused",
		DB:      &sql.DB{},
		Handler: func(context.Context, Row) error { return nil },
	}
	if _, _, _, _, err := consumer.config(); err == nil {
		t.Fatal("consumer accepted a name containing PostgreSQL array syntax")
	}
}

func TestDatabaseRejectsLegacyOffsetUpdateWithoutFence(t *testing.T) {
	db := openDB(t)
	name := "test.legacy-offset-fence." + uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, name)
	})
	setOffset(t, db, name, 0)
	if _, err := db.Exec(`
		UPDATE consumer_offsets
		   SET last_event_id = 42
		 WHERE consumer_name = $1
	`, name); err == nil {
		t.Fatal("database accepted a legacy offset update without its fence")
	}
	var offset, fence int64
	if err := db.QueryRow(`
		SELECT last_event_id, last_event_id_fence
		  FROM consumer_offsets
		 WHERE consumer_name = $1
	`, name).Scan(&offset, &fence); err != nil {
		t.Fatalf("read fenced offset: %v", err)
	}
	if offset != 0 || fence != 0 {
		t.Fatalf("failed legacy update changed offset=%d fence=%d", offset, fence)
	}
}

func TestConsumerWakesOnNotification(t *testing.T) {
	db := openDB(t)
	name := "test.notify." + uuid.NewString()
	traceID := "trace-notify-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	setOffset(t, db, name, maxEventID(t, db))

	received := make(chan int64, 1)
	consumer := &Consumer{
		Name:         name,
		DSN:          testDSN(t),
		DB:           db,
		PollInterval: 10 * time.Second,
		Handler: func(_ context.Context, row Row) error {
			received <- row.ID
			return nil
		},
	}
	cancel, errorsCh := startConsumer(t, consumer)
	env := testEvent(t, traceID, nil)
	wantID := publishEvent(t, db, env)

	select {
	case gotID := <-received:
		if gotID != wantID {
			t.Fatalf("received id %d, want %d", gotID, wantID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not wake from NOTIFY")
	}
	eventually(t, time.Second, func() bool {
		var offset int64
		var processed bool
		err := db.QueryRow(`
			SELECT offsets.last_event_id, $1 = ANY(events.processed_by)
			  FROM consumer_offsets offsets
			  JOIN event_log events ON events.id = $2
			 WHERE offsets.consumer_name = $1
		`, name, wantID).Scan(&offset, &processed)
		return err == nil && offset == wantID && processed
	})
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerPollingFallback(t *testing.T) {
	db := openDB(t)
	name := "test.poll." + uuid.NewString()
	traceID := "trace-poll-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	setOffset(t, db, name, maxEventID(t, db))

	received := make(chan int64, 1)
	consumer := &Consumer{
		Name:         name,
		DSN:          testDSN(t),
		DB:           db,
		PollInterval: 50 * time.Millisecond,
		Handler: func(_ context.Context, row Row) error {
			received <- row.ID
			return nil
		},
	}
	cancel, errorsCh := startConsumer(t, consumer)
	wantID := insertWithoutNotify(t, db, testEvent(t, traceID, nil))
	select {
	case gotID := <-received:
		if gotID != wantID {
			t.Fatalf("received id %d, want %d", gotID, wantID)
		}
	case <-time.After(time.Second):
		t.Fatal("polling fallback did not find event")
	}
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerRefreshesHeartbeatWhileIdle(t *testing.T) {
	db := openDB(t)
	name := "test.heartbeat." + uuid.NewString()
	cleanupRows(t, db, "trace-heartbeat-unused", name)
	setOffset(t, db, name, maxEventID(t, db))

	consumer := &Consumer{
		Name:         name,
		DSN:          testDSN(t),
		DB:           db,
		PollInterval: 50 * time.Millisecond,
		Handler:      func(context.Context, Row) error { return nil },
	}
	cancel, errorsCh := startConsumer(t, consumer)
	if _, err := db.Exec(`
		UPDATE consumer_offsets
		   SET updated_at = now() - interval '10 minutes'
		 WHERE consumer_name = $1
	`, name); err != nil {
		cancel()
		t.Fatalf("age heartbeat: %v", err)
	}
	eventually(t, time.Second, func() bool {
		var fresh bool
		err := db.QueryRow(`
			SELECT updated_at > now() - interval '5 seconds'
			  FROM consumer_offsets
			 WHERE consumer_name = $1
		`, name).Scan(&fresh)
		return err == nil && fresh
	})
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerOffsetReplaySkipsPreviouslyProcessedEvents(t *testing.T) {
	db := openDB(t)
	name := "test.offset-replay." + uuid.NewString()
	firstTrace := "trace-offset-replay-first-" + uuid.NewString()
	secondTrace := "trace-offset-replay-second-" + uuid.NewString()
	cleanupRows(t, db, firstTrace, name)
	cleanupRows(t, db, secondTrace)

	firstID := publishEvent(t, db, testEvent(t, firstTrace, nil))
	secondID := publishEvent(t, db, testEvent(t, secondTrace, nil))
	if _, err := db.Exec(`
		UPDATE event_log
		   SET processed_by = array_append(processed_by, $1)
		 WHERE id = $2
	`, name, firstID); err != nil {
		t.Fatalf("mark first event previously processed: %v", err)
	}
	setOffset(t, db, name, firstID-1)

	received := make(chan int64, 2)
	consumer := &Consumer{
		Name:         name,
		DSN:          testDSN(t),
		DB:           db,
		PollInterval: 10 * time.Second,
		Handler: func(_ context.Context, row Row) error {
			received <- row.ID
			return nil
		},
	}
	cancel, errorsCh := startConsumer(t, consumer)
	select {
	case gotID := <-received:
		if gotID != secondID {
			t.Fatalf("handler received event %d, want only unprocessed event %d", gotID, secondID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not deliver the unprocessed replay event")
	}
	eventually(t, time.Second, func() bool {
		var offset int64
		return db.QueryRow(`
			SELECT last_event_id
			  FROM consumer_offsets
			 WHERE consumer_name = $1
		`, name).Scan(&offset) == nil && offset == secondID
	})
	select {
	case duplicateID := <-received:
		t.Fatalf("handler replayed previously processed event %d", duplicateID)
	case <-time.After(100 * time.Millisecond):
	}
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerIgnoresNotificationPayload(t *testing.T) {
	db := openDB(t)
	name := "test.wake-payload." + uuid.NewString()
	traceID := "trace-wake-payload-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	setOffset(t, db, name, maxEventID(t, db))

	received := make(chan int64, 1)
	consumer := &Consumer{
		Name:         name,
		DSN:          testDSN(t),
		DB:           db,
		PollInterval: 10 * time.Second,
		Handler: func(_ context.Context, row Row) error {
			received <- row.ID
			return nil
		},
	}
	cancel, errorsCh := startConsumer(t, consumer)
	wantID := insertWithoutNotify(t, db, testEvent(t, traceID, nil))
	if _, err := db.Exec(`SELECT pg_notify($1, $2)`, ChannelName, "not-an-event-id"); err != nil {
		t.Fatalf("send wake notification: %v", err)
	}
	select {
	case gotID := <-received:
		if gotID != wantID {
			t.Fatalf("received id %d, want %d", gotID, wantID)
		}
	case <-time.After(time.Second):
		t.Fatal("consumer trusted notification payload instead of draining the log")
	}
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerFailureStateSurvivesRestart(t *testing.T) {
	db := openDB(t)
	name := "test.restart-poison." + uuid.NewString()
	traceID := "trace-restart-poison-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	eventID := publishEvent(t, db, testEvent(t, traceID, nil))
	setOffset(t, db, name, eventID-1)

	newConsumer := func() *Consumer {
		return &Consumer{
			Name:            name,
			DSN:             testDSN(t),
			DB:              db,
			PollInterval:    50 * time.Millisecond,
			PoisonThreshold: 2,
			Handler: func(context.Context, Row) error {
				return errors.New("sensitive handler detail")
			},
		}
	}

	cancel, errorsCh := startConsumer(t, newConsumer())
	eventually(t, time.Second, func() bool {
		var count int
		return db.QueryRow(`SELECT failure_count FROM consumer_offsets WHERE consumer_name = $1`, name).Scan(&count) == nil && count == 1
	})
	stopConsumer(t, cancel, errorsCh)

	cancel, errorsCh = startConsumer(t, newConsumer())
	eventually(t, time.Second, func() bool {
		var attempts int
		var reason string
		err := db.QueryRow(`
			SELECT attempts, reason
			  FROM event_dead_letter
			 WHERE consumer_name = $1 AND event_id = $2
		`, name, eventID).Scan(&attempts, &reason)
		return err == nil && attempts == 2 && reason == "handler_failed"
	})
	eventually(t, time.Second, func() bool {
		var offset int64
		var failureCount int
		err := db.QueryRow(`
			SELECT last_event_id, failure_count
			  FROM consumer_offsets
			 WHERE consumer_name = $1
		`, name).Scan(&offset, &failureCount)
		return err == nil && offset == eventID && failureCount == 0
	})
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerPoisonRetriesRespectPollInterval(t *testing.T) {
	db := openDB(t)
	name := "test.retry-delay." + uuid.NewString()
	traceID := "trace-retry-delay-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	eventID := publishEvent(t, db, testEvent(t, traceID, nil))
	setOffset(t, db, name, eventID-1)

	const retryDelay = 200 * time.Millisecond
	attempts := make(chan time.Time, 3)
	consumer := &Consumer{
		Name:            name,
		DSN:             testDSN(t),
		DB:              db,
		PollInterval:    retryDelay,
		PoisonThreshold: 3,
		Handler: func(context.Context, Row) error {
			attempts <- time.Now()
			return errors.New("transient")
		},
	}
	cancel, errorsCh := startConsumer(t, consumer)
	var first time.Time
	select {
	case first = <-attempts:
	case <-time.After(time.Second):
		t.Fatal("consumer did not make the first handler attempt")
	}
	for range 3 {
		if _, err := db.Exec(`SELECT pg_notify($1, $2)`, ChannelName, "wake"); err != nil {
			t.Fatalf("send extra wake: %v", err)
		}
	}
	select {
	case second := <-attempts:
		t.Fatalf("poison event retried after %s, before %s delay", second.Sub(first), retryDelay)
	case <-time.After(retryDelay / 2):
	}
	select {
	case second := <-attempts:
		if elapsed := second.Sub(first); elapsed < retryDelay {
			t.Fatalf("poison retry delay=%s want at least %s", elapsed, retryDelay)
		}
	case <-time.After(2 * retryDelay):
		t.Fatal("poison event was not retried after the delay")
	}
	stopConsumer(t, cancel, errorsCh)
}

func TestConsumerNameHasSingletonOwnership(t *testing.T) {
	db := openDB(t)
	name := "test.singleton." + uuid.NewString()
	traceID := "trace-singleton-" + uuid.NewString()
	cleanupRows(t, db, traceID, name)
	setOffset(t, db, name, maxEventID(t, db))

	first := &Consumer{
		Name: name,
		DSN:  testDSN(t),
		DB:   db,
		Handler: func(context.Context, Row) error {
			return nil
		},
	}
	cancel, errorsCh := startConsumer(t, first)

	secondCtx, secondCancel := context.WithTimeout(context.Background(), time.Second)
	defer secondCancel()
	second := &Consumer{
		Name: name,
		DSN:  testDSN(t),
		DB:   db,
		Handler: func(context.Context, Row) error {
			return fmt.Errorf("should not run")
		},
	}
	err := second.Run(secondCtx)
	if !errors.Is(err, ErrConsumerAlreadyRunning) {
		t.Fatalf("expected singleton error, got %v", err)
	}
	stopConsumer(t, cancel, errorsCh)
}
