package triage

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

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

func cleanRetryEvents(t *testing.T, db *sql.DB, traceIDPrefix string) {
	t.Helper()
	ctx := context.Background()
	_, _ = db.ExecContext(ctx, `DELETE FROM event_dead_letter WHERE event_id IN (SELECT id FROM event_log WHERE trace_id LIKE $1 || '%')`, traceIDPrefix)
	_, _ = db.ExecContext(ctx, `DELETE FROM event_log WHERE trace_id LIKE $1 || '%'`, traceIDPrefix)
}

func TestComputeBackoff(t *testing.T) {
	// exponential doubles with each attempt
	base := time.Second
	if d := computeBackoff(BackoffExponential, base, 0, 0); d != base {
		t.Fatalf("exp attempt 0 want %s got %s", base, d)
	}
	if d := computeBackoff(BackoffExponential, base, 3, 0); d != 8*time.Second {
		t.Fatalf("exp attempt 3 want 8s got %s", d)
	}
	// linear grows by base
	if d := computeBackoff(BackoffLinear, base, 2, 0); d != 3*time.Second {
		t.Fatalf("linear attempt 2 want 3s got %s", d)
	}
	// fixed ignores attempt count
	if d := computeBackoff(BackoffFixed, base, 5, 0); d != base {
		t.Fatalf("fixed want %s got %s", base, d)
	}
	// jitter adds within [0, jitterMs)
	if d := computeBackoff(BackoffFixed, base, 0, 100); d < base || d >= base+100*time.Millisecond {
		t.Fatalf("jittered fixed out of range: %s", d)
	}
}

func TestScheduleRetryEmitsEvent(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	traceID := "trace-triage-retry-emit-1"
	cleanRetryEvents(t, db, "trace-triage-retry-emit")

	eng := &Engine{DB: db}
	dec, err := eng.Schedule(context.Background(), traceID, 424242, "retailer_429", 0)
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	if !dec.Retry {
		t.Fatalf("expected retry=true, got escalation=%s", dec.Escalation)
	}
	if dec.NextAttemptAt.Before(time.Now()) {
		t.Fatalf("next attempt in the past: %v", dec.NextAttemptAt)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE trace_id = $1 AND type = 'retry-scheduled'`, traceID).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 retry-scheduled event, got %d", count)
	}
}

func TestScheduleExhaustionEscalates(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	cleanRetryEvents(t, db, "trace-triage-exhaust")

	eng := &Engine{DB: db}
	// account_flagged has max_attempts=0 → immediate escalation.
	dec, err := eng.Schedule(context.Background(), "trace-triage-exhaust-1", 424243, "account_flagged", 0)
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	if dec.Retry {
		t.Fatalf("expected no retry for account_flagged, got NextAt=%v", dec.NextAttemptAt)
	}
	if dec.Escalation != EscalationPageOperator {
		t.Fatalf("expected page_operator, got %s", dec.Escalation)
	}

	// No event emitted on escalation-only.
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE trace_id LIKE 'trace-triage-exhaust%' AND type = 'retry-scheduled'`).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 retry-scheduled on escalation, got %d", count)
	}
}

func TestScheduleUnknownBucketFallsBackToConservative(t *testing.T) {
	db := openDB(t)
	defer db.Close()
	cleanRetryEvents(t, db, "trace-triage-fallback")

	eng := &Engine{DB: db}
	dec, err := eng.Schedule(context.Background(), "trace-triage-fallback-1", 424244, "not_a_real_bucket_slug", 0)
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	// Fallback policy is: 1 attempt, fixed 30s, page.
	if !dec.Retry {
		t.Fatalf("fallback should retry once, got escalation=%s", dec.Escalation)
	}
	if dec.PolicyUsed.MaxAttempts != 1 {
		t.Fatalf("fallback max_attempts want 1 got %d", dec.PolicyUsed.MaxAttempts)
	}
	if dec.PolicyUsed.Escalation != EscalationPageOperator {
		t.Fatalf("fallback escalation want page_operator got %s", dec.PolicyUsed.Escalation)
	}
}
