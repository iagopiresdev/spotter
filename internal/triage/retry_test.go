package triage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/pkg/events"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func testDSN(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("DATABASE_URL"); v != "" {
		return v
	}
	t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	return ""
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

type storedRetryEvent struct {
	ID      int64
	Payload []byte
	Key     string
	TraceID string
	Event   events.Event_RetryScheduled
	Fields  map[string]json.RawMessage
}

func readRetryEvent(t *testing.T, db *sql.DB, traceID string) storedRetryEvent {
	t.Helper()
	var stored storedRetryEvent
	if err := db.QueryRow(`
		SELECT id, payload_json, idempotency_key, trace_id
		  FROM event_log
		 WHERE trace_id = $1
		   AND type = 'retry-scheduled'
	`, traceID).Scan(&stored.ID, &stored.Payload, &stored.Key, &stored.TraceID); err != nil {
		t.Fatalf("read retry event: %v", err)
	}
	if err := json.Unmarshal(stored.Payload, &stored.Event); err != nil {
		t.Fatalf("decode retry event: %v", err)
	}
	if err := json.Unmarshal(stored.Payload, &stored.Fields); err != nil {
		t.Fatalf("decode retry event fields: %v", err)
	}
	return stored
}

func envelopeForRetry(stored storedRetryEvent) eventbus.Envelope {
	return eventbus.Envelope{
		EventID:        stored.Event.EventId,
		Type:           stored.Event.Type,
		TsMs:           stored.Event.TsMs,
		TraceID:        stored.Event.TraceId,
		IdempotencyKey: &stored.Event.IdempotencyKey,
		Payload:        stored.Payload,
	}
}

func publishRetryEnvelope(t *testing.T, db *sql.DB, envelope eventbus.Envelope) int64 {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin retry publish: %v", err)
	}
	id, err := eventbus.Publish(context.Background(), tx, envelope)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("publish retry event: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit retry publish: %v", err)
	}
	return id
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

func TestRetryIdempotencyKeyIncludesEncodedBucket(t *testing.T) {
	want := "triage:retry-scheduled:bucket:cmV0YWlsZXJfNDI5:attempt:424242:ordinal:1"
	if got := retryIdempotencyKey(424242, "retailer_429", 1); got != want {
		t.Fatalf("retry key=%q want=%q", got, want)
	}
	if first, second := retryIdempotencyKey(1, "a:b", 1), retryIdempotencyKey(1, "a", 1); first == second {
		t.Fatalf("different buckets produced the same retry key: %q", first)
	}
}

func TestScheduleRetryEmitsCanonicalEvent(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	traceID := "trace-triage-retry-canonical-1"
	cleanRetryEvents(t, db, "trace-triage-retry-canonical")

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

	stored := readRetryEvent(t, db, traceID)
	event := stored.Event
	wantKey := "triage:retry-scheduled:bucket:cmV0YWlsZXJfNDI5:attempt:424242:ordinal:1"
	if event.Type != "retry-scheduled" || event.TraceId != traceID || event.AttemptId != 424242 {
		t.Fatalf("unexpected retry event identity: %+v", event)
	}
	if event.BucketSlug != "retailer_429" {
		t.Fatalf("bucket_slug=%q want=retailer_429", event.BucketSlug)
	}
	if stored.TraceID != traceID {
		t.Fatalf("stored trace_id=%q want=%q", stored.TraceID, traceID)
	}
	if event.IdempotencyKey != wantKey || stored.Key != wantKey {
		t.Fatalf("idempotency keys payload=%v stored=%q want=%q", event.IdempotencyKey, stored.Key, wantKey)
	}
	if event.NextAttemptAtMs != dec.NextAttemptAt.UnixMilli() {
		t.Fatalf("next_attempt_at_ms=%d want=%d", event.NextAttemptAtMs, dec.NextAttemptAt.UnixMilli())
	}
	if event.EscalationAction == nil || *event.EscalationAction != string(EscalationNone) {
		t.Fatalf("escalation_action=%v want none", event.EscalationAction)
	}
	if _, exists := stored.Fields["bucket_slug"]; !exists {
		t.Fatal("retry event is missing bucket_slug")
	}
}

func TestRetryEventReplayDedupesAndRejectsConflicts(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	traceID := "trace-triage-retry-idempotency-1"
	cleanRetryEvents(t, db, "trace-triage-retry-idempotency")

	eng := &Engine{DB: db}
	if _, err := eng.Schedule(context.Background(), traceID, 424245, "retailer_429", 1); err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	stored := readRetryEvent(t, db, traceID)
	wantKey := "triage:retry-scheduled:bucket:cmV0YWlsZXJfNDI5:attempt:424245:ordinal:2"
	if stored.Event.IdempotencyKey != wantKey || stored.Key != wantKey {
		t.Fatalf("idempotency keys payload=%v stored=%q want=%q", stored.Event.IdempotencyKey, stored.Key, wantKey)
	}

	envelope := envelopeForRetry(stored)
	if replayedID := publishRetryEnvelope(t, db, envelope); replayedID != stored.ID {
		t.Fatalf("exact replay id=%d want=%d", replayedID, stored.ID)
	}

	var changed map[string]any
	if err := json.Unmarshal(stored.Payload, &changed); err != nil {
		t.Fatalf("decode conflicting retry event: %v", err)
	}
	changed["next_attempt_at_ms"] = stored.Event.NextAttemptAtMs + 1
	conflictingPayload, err := json.Marshal(changed)
	if err != nil {
		t.Fatalf("encode conflicting retry event: %v", err)
	}
	conflicting := envelope
	conflicting.Payload = conflictingPayload
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin conflicting replay: %v", err)
	}
	_, err = eventbus.Publish(context.Background(), tx, conflicting)
	_ = tx.Rollback()
	if !errors.Is(err, eventbus.ErrIdempotencyConflict) {
		t.Fatalf("conflicting replay error=%v want ErrIdempotencyConflict", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE idempotency_key = $1`, wantKey).Scan(&count); err != nil {
		t.Fatalf("count retry events: %v", err)
	}
	if count != 1 {
		t.Fatalf("retry idempotency key has %d events, want 1", count)
	}
}

func TestScheduleReplayReturnsPersistedDecision(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	cleanRetryEvents(t, db, "trace-triage-retry-replay")

	eng := &Engine{DB: db}
	first, err := eng.Schedule(context.Background(), "trace-triage-retry-replay-first", 424246, "retailer_429", 0)
	if err != nil {
		t.Fatalf("first Schedule: %v", err)
	}
	second, err := eng.Schedule(context.Background(), "trace-triage-retry-replay-second", 424246, "retailer_429", 0)
	if err != nil {
		t.Fatalf("replayed Schedule: %v", err)
	}
	if !first.NextAttemptAt.Equal(second.NextAttemptAt) {
		t.Fatalf("replay next time=%v want persisted=%v", second.NextAttemptAt, first.NextAttemptAt)
	}

	key := "triage:retry-scheduled:bucket:cmV0YWlsZXJfNDI5:attempt:424246:ordinal:1"
	var count int
	var traceID string
	if err := db.QueryRow(`
		SELECT COUNT(*), MIN(trace_id)
		  FROM event_log
		 WHERE idempotency_key = $1
	`, key).Scan(&count, &traceID); err != nil {
		t.Fatalf("read replayed schedule: %v", err)
	}
	if count != 1 || traceID != "trace-triage-retry-replay-first" {
		t.Fatalf("replay persisted count=%d trace=%q, want one first-call event", count, traceID)
	}
}

func TestScheduleReplayRejectsPersistedDifferentBucket(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	traceID := "trace-triage-retry-bucket-mismatch-first"
	cleanRetryEvents(t, db, "trace-triage-retry-bucket-mismatch")

	eng := &Engine{DB: db}
	if _, err := eng.Schedule(context.Background(), traceID, 424248, "unknown_bucket_a", 0); err != nil {
		t.Fatalf("first Schedule: %v", err)
	}
	if _, err := db.Exec(`
		UPDATE event_log
		   SET payload_json = jsonb_set(payload_json, '{bucket_slug}', '"unknown_bucket_b"'::jsonb)
		 WHERE trace_id = $1
	`, traceID); err != nil {
		t.Fatalf("corrupt persisted bucket: %v", err)
	}

	_, err := eng.Schedule(context.Background(), "trace-triage-retry-bucket-mismatch-replay", 424248, "unknown_bucket_a", 0)
	if !errors.Is(err, eventbus.ErrIdempotencyConflict) {
		t.Fatalf("replay error=%v want ErrIdempotencyConflict", err)
	}
}

func TestScheduleSeparatesRetryIdentityByBucket(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	cleanRetryEvents(t, db, "trace-triage-retry-buckets")

	eng := &Engine{DB: db}
	first, err := eng.Schedule(context.Background(), "trace-triage-retry-buckets-first", 424247, "unknown_bucket_a", 0)
	if err != nil {
		t.Fatalf("first bucket Schedule: %v", err)
	}
	second, err := eng.Schedule(context.Background(), "trace-triage-retry-buckets-second", 424247, "unknown_bucket_b", 0)
	if err != nil {
		t.Fatalf("second bucket Schedule: %v", err)
	}
	if !first.Retry || !second.Retry {
		t.Fatalf("bucket schedules retry flags=(%t, %t), want both true", first.Retry, second.Retry)
	}

	firstEvent := readRetryEvent(t, db, "trace-triage-retry-buckets-first")
	secondEvent := readRetryEvent(t, db, "trace-triage-retry-buckets-second")
	if firstEvent.Event.BucketSlug != "unknown_bucket_a" || secondEvent.Event.BucketSlug != "unknown_bucket_b" {
		t.Fatalf("stored bucket slugs=(%q, %q)", firstEvent.Event.BucketSlug, secondEvent.Event.BucketSlug)
	}
	firstKey := retryIdempotencyKey(424247, "unknown_bucket_a", 1)
	secondKey := retryIdempotencyKey(424247, "unknown_bucket_b", 1)
	if firstEvent.Key != firstKey || secondEvent.Key != secondKey {
		t.Fatalf("stored retry keys=(%q, %q) want=(%q, %q)", firstEvent.Key, secondEvent.Key, firstKey, secondKey)
	}
	if firstEvent.Key == secondEvent.Key || firstEvent.ID == secondEvent.ID {
		t.Fatalf("bucket-scoped retries collided: first=(%d, %q) second=(%d, %q)", firstEvent.ID, firstEvent.Key, secondEvent.ID, secondEvent.Key)
	}

	var count int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		  FROM event_log
		 WHERE trace_id LIKE 'trace-triage-retry-buckets%'
		   AND type = 'retry-scheduled'
	`).Scan(&count); err != nil {
		t.Fatalf("count bucket-scoped retry events: %v", err)
	}
	if count != 2 {
		t.Fatalf("bucket-scoped retry event count=%d want=2", count)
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
