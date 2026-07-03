package eventbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// These tests require a live Postgres reachable at $DATABASE_URL (or the
// default local socket-based dev DB). They exercise the actual outbox
// contract: durability, offset advance, and poison-event dead-lettering.

func testDSN(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("DATABASE_URL"); v != "" {
		return v
	}
	return "postgres:///spotter_dev?host=/tmp"
}

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	return db
}

// cleanTables removes rows that belong to a specific test consumer only,
// so parallel packages (e.g. tracker tests) hitting the same DB do not
// stomp on each other. Each test uses a unique consumerName + trace_id
// prefix; deletion is scoped to those.
func cleanTables(t *testing.T, db *sql.DB, consumerName, traceIDPrefix string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		`DELETE FROM event_dead_letter WHERE event_id IN (SELECT id FROM event_log WHERE trace_id LIKE $1 || '%')`,
		traceIDPrefix,
	); err != nil {
		t.Fatalf("clean event_dead_letter: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM event_log WHERE trace_id LIKE $1 || '%'`, traceIDPrefix); err != nil {
		t.Fatalf("clean event_log: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM consumer_offsets WHERE consumer_name = $1`, consumerName); err != nil {
		t.Fatalf("clean consumer_offsets: %v", err)
	}
}

func TestPublishAndConsumeHappyPath(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	consumerName := "test.happy"
	traceIDPrefix := "trace-happy"
	cleanTables(t, db, consumerName, traceIDPrefix)

	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	id, err := Publish(ctx, tx, Envelope{
		EventID: "evt-1",
		Type:    "drop-detected",
		TsMs:    time.Now().UnixMilli(),
		TraceID: "trace-happy",
		Payload: json.RawMessage(`{"hello":"world"}`),
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if id <= 0 {
		t.Fatalf("publish returned non-positive id: %d", id)
	}

	var got atomic.Int32
	handler := func(ctx context.Context, row Row) error {
		if row.ID != id {
			return fmt.Errorf("wrong row id: got %d want %d", row.ID, id)
		}
		got.Add(1)
		return nil
	}

	runCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	c := &Consumer{
		Name:         consumerName,
		Handler:      handler,
		DB:           db,
		PollInterval: 100 * time.Millisecond,
	}
	// Consumer resumes from its offset; ensure it starts BEFORE the row we
	// just published so the test row is in scope.
	_, _ = db.Exec(`INSERT INTO consumer_offsets (consumer_name, last_event_id) VALUES ($1, $2 - 1) ON CONFLICT (consumer_name) DO UPDATE SET last_event_id = $2 - 1`, consumerName, id)
	_ = c.Run(runCtx)

	if got.Load() < 1 {
		t.Fatalf("handler never invoked (offset stalled)")
	}

	var advanced int64
	if err := db.QueryRow(`SELECT last_event_id FROM consumer_offsets WHERE consumer_name = $1`, consumerName).Scan(&advanced); err != nil {
		t.Fatalf("read offset: %v", err)
	}
	if advanced < id {
		t.Fatalf("offset not advanced past test row: got %d want >= %d", advanced, id)
	}
}

func TestPoisonEventDeadLetters(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	consumerName := "test.poison"
	traceIDPrefix := "trace-poison"
	cleanTables(t, db, consumerName, traceIDPrefix)

	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	poisonID, err := Publish(ctx, tx, Envelope{
		EventID: "evt-poison",
		Type:    "drop-detected",
		TsMs:    time.Now().UnixMilli(),
		TraceID: "trace-poison",
		Payload: json.RawMessage(`{"poison":true}`),
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	handler := func(ctx context.Context, row Row) error {
		return errors.New("always fails on purpose")
	}

	runCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	c := &Consumer{
		Name:            consumerName,
		Handler:         handler,
		DB:              db,
		PollInterval:    100 * time.Millisecond,
		PoisonThreshold: 3, // small for the test
	}
	_, _ = db.Exec(`INSERT INTO consumer_offsets (consumer_name, last_event_id) VALUES ($1, $2 - 1) ON CONFLICT (consumer_name) DO UPDATE SET last_event_id = $2 - 1`, consumerName, poisonID)
	_ = c.Run(runCtx)

	var dlEventID int64
	var attempts int
	if err := db.QueryRow(`SELECT event_id, attempts FROM event_dead_letter WHERE event_id = $1`, poisonID).Scan(&dlEventID, &attempts); err != nil {
		t.Fatalf("expected dead-letter row: %v", err)
	}
	if dlEventID != poisonID {
		t.Fatalf("wrong dead-letter event_id: got %d want %d", dlEventID, poisonID)
	}
	if attempts < 3 {
		t.Fatalf("expected >=3 attempts logged, got %d", attempts)
	}
	var advanced int64
	if err := db.QueryRow(`SELECT last_event_id FROM consumer_offsets WHERE consumer_name = $1`, consumerName).Scan(&advanced); err != nil {
		t.Fatalf("read offset: %v", err)
	}
	if advanced != poisonID {
		t.Fatalf("offset not advanced past poison event: got %d want %d", advanced, poisonID)
	}
}

func TestIdempotentPublishDedupes(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	consumerName := "test.idempotent"
	traceIDPrefix := "trace-idem"
	cleanTables(t, db, consumerName, traceIDPrefix)

	ctx := context.Background()
	key := "idem-1"

	publishOnce := func(t *testing.T) int64 {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		id, err := Publish(ctx, tx, Envelope{
			EventID:        "evt-idem",
			Type:           "drop-detected",
			TsMs:           time.Now().UnixMilli(),
			TraceID:        "trace-idem",
			IdempotencyKey: &key,
			Payload:        json.RawMessage(`{"idempotent":true}`),
		})
		if err != nil {
			t.Fatalf("publish: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return id
	}

	first := publishOnce(t)
	second := publishOnce(t)
	if first != second {
		t.Fatalf("idempotent publish returned different ids: first=%d second=%d", first, second)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE idempotency_key = $1`, key).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 event with idempotency key, got %d", count)
	}
}
