package tracker

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

type gateRetryAfterError struct {
	delay time.Duration
}

func (e gateRetryAfterError) Error() string                     { return "retry after" }
func (e gateRetryAfterError) RetryAfterDuration() time.Duration { return e.delay }

type gateChallengeError struct{}

func (gateChallengeError) Error() string   { return "challenge" }
func (gateChallengeError) StatusCode() int { return 403 }

func TestRetailerRequestStateSeedsOneRowPerRetailer(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	var retailersWithoutOneState int
	if err := db.QueryRow(`
		SELECT count(*)
		  FROM retailers AS retailer
		 WHERE (
		     SELECT count(*)
		       FROM retailer_request_state AS state
		      WHERE state.retailer_id = retailer.id
		 ) <> 1
	`).Scan(&retailersWithoutOneState); err != nil {
		t.Fatalf("count retailer request states: %v", err)
	}
	if retailersWithoutOneState != 0 {
		t.Fatalf("retailers without exactly one request state = %d", retailersWithoutOneState)
	}
}

func TestRetailerRequestGateConcurrentReservationsSerialize(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	secondDB := openDB(t)
	t.Cleanup(func() { _ = secondDB.Close() })
	retailerID := resetRetailerRequestState(t, db)

	const interval = 120 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := make(chan struct{})
	results := make(chan reservationResult, 2)
	for _, gate := range []*RetailerRequestGate{{DB: db}, {DB: secondDB}} {
		go func(gate *RetailerRequestGate) {
			<-started
			err := gate.Reserve(ctx, retailerID, interval)
			results <- reservationResult{at: time.Now(), err: err}
		}(gate)
	}
	close(started)

	first := <-results
	if first.err != nil {
		t.Fatalf("first Reserve: %v", first.err)
	}
	assertReservedDeadlineInFuture(t, db, retailerID)
	second := <-results
	if second.err != nil {
		t.Fatalf("second Reserve: %v", second.err)
	}
	if gap := second.at.Sub(first.at); gap < interval-25*time.Millisecond {
		t.Fatalf("reservation completion gap = %s, want at least %s", gap, interval-25*time.Millisecond)
	}
}

func TestRetailerRequestGateCooldownSurvivesNewInstance(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	secondDB := openDB(t)
	t.Cleanup(func() { _ = secondDB.Close() })
	retailerID := resetRetailerRequestState(t, db)
	first := &RetailerRequestGate{DB: db}

	if err := first.Reserve(context.Background(), retailerID, 20*time.Millisecond); err != nil {
		t.Fatalf("initial Reserve: %v", err)
	}
	const retryAfter = 250 * time.Millisecond
	if err := first.RecordResult(
		context.Background(),
		retailerID,
		20*time.Millisecond,
		gateRetryAfterError{delay: retryAfter},
	); err != nil {
		t.Fatalf("RecordResult: %v", err)
	}

	restarted := &RetailerRequestGate{DB: secondDB}
	started := time.Now()
	if err := restarted.Reserve(context.Background(), retailerID, 20*time.Millisecond); err != nil {
		t.Fatalf("restarted Reserve: %v", err)
	}
	if elapsed := time.Since(started); elapsed < retryAfter-35*time.Millisecond {
		t.Fatalf("restarted gate waited %s, want at least %s", elapsed, retryAfter-35*time.Millisecond)
	}
}

func TestRetailerRequestGateSuccessResetsFailuresWithoutShorteningDeadline(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	retailerID := resetRetailerRequestState(t, db)
	gate := &RetailerRequestGate{DB: db}
	interval := 50 * time.Millisecond

	if err := gate.Reserve(context.Background(), retailerID, interval); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := gate.RecordResult(context.Background(), retailerID, interval, gateChallengeError{}); err != nil {
		t.Fatalf("record challenge: %v", err)
	}
	before, failures, failureCode := readRetailerRequestState(t, db, retailerID)
	if failures != 1 || !failureCode.Valid || failureCode.String != "retailer_403" {
		t.Fatalf("challenge state failures=%d code=%+v", failures, failureCode)
	}

	if err := gate.RecordResult(context.Background(), retailerID, interval, nil); err != nil {
		t.Fatalf("record success: %v", err)
	}
	after, failures, failureCode := readRetailerRequestState(t, db, retailerID)
	if failures != 0 || failureCode.Valid {
		t.Fatalf("success state failures=%d code=%+v", failures, failureCode)
	}
	if !after.Equal(before) {
		t.Fatalf("success changed reserved deadline from %s to %s", before, after)
	}
}

func TestRetailerRequestGateSanitizesInvalidDelays(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	retailerID := resetRetailerRequestState(t, db)
	gate := &RetailerRequestGate{DB: db}

	for _, delay := range []time.Duration{0, -time.Second} {
		if err := gate.Reserve(context.Background(), retailerID, delay); !errors.Is(err, ErrInvalidRetailerRequestDelay) {
			t.Fatalf("Reserve delay %s error = %v", delay, err)
		}
	}
	if err := gate.RecordResult(context.Background(), retailerID, 0, nil); !errors.Is(err, ErrInvalidRetailerRequestDelay) {
		t.Fatalf("RecordResult invalid interval error = %v", err)
	}

	if err := gate.Reserve(context.Background(), retailerID, 50*time.Millisecond); err != nil {
		t.Fatalf("valid Reserve: %v", err)
	}
	initial, _, _ := readRetailerRequestState(t, db, retailerID)
	if err := gate.RecordResult(
		context.Background(),
		retailerID,
		50*time.Millisecond,
		gateRetryAfterError{delay: -time.Minute},
	); err != nil {
		t.Fatalf("negative Retry-After: %v", err)
	}
	afterNegative, failures, failureCode := readRetailerRequestState(t, db, retailerID)
	if !afterNegative.Equal(initial) || failures != 0 || failureCode.Valid {
		t.Fatalf("negative Retry-After changed state deadline=%s failures=%d code=%+v", afterNegative, failures, failureCode)
	}

	if err := gate.RecordResult(
		context.Background(),
		retailerID,
		50*time.Millisecond,
		gateRetryAfterError{delay: 2 * time.Hour},
	); err != nil {
		t.Fatalf("oversized Retry-After: %v", err)
	}
	remaining := retailerRequestDelay(t, db, retailerID)
	if remaining < 59*time.Minute || remaining > maximumRetailerCooldown {
		t.Fatalf("capped Retry-After remaining = %s", remaining)
	}
}

func TestRetailerRequestGateCapsChallengeCooldown(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	retailerID := resetRetailerRequestState(t, db)
	gate := &RetailerRequestGate{DB: db}

	if err := gate.RecordResult(
		context.Background(),
		retailerID,
		40*time.Minute,
		gateChallengeError{},
	); err != nil {
		t.Fatalf("RecordResult: %v", err)
	}
	remaining := retailerRequestDelay(t, db, retailerID)
	if remaining < 59*time.Minute || remaining > maximumRetailerCooldown {
		t.Fatalf("capped challenge remaining = %s", remaining)
	}
}

func TestRetailerRequestGateAllowsLongConfiguredIntervals(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	retailerID := resetRetailerRequestState(t, db)
	gate := &RetailerRequestGate{DB: db}

	if err := gate.Reserve(context.Background(), retailerID, 2*time.Hour); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	remaining := retailerRequestDelay(t, db, retailerID)
	if remaining < 119*time.Minute || remaining > 2*time.Hour {
		t.Fatalf("long configured interval remaining = %s", remaining)
	}
}

func TestRetailerRequestGateDatabaseErrorsFailClosed(t *testing.T) {
	db := openDB(t)
	var retailerID int64
	if err := db.QueryRow(`SELECT id FROM retailers WHERE slug = 'pokemoncenter_us'`).Scan(&retailerID); err != nil {
		t.Fatalf("read retailer: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	gate := &RetailerRequestGate{DB: db}
	if err := gate.Reserve(context.Background(), retailerID, time.Second); err == nil {
		t.Fatal("Reserve accepted a closed database")
	}
	if err := gate.RecordResult(context.Background(), retailerID, time.Second, nil); err == nil {
		t.Fatal("RecordResult accepted a closed database")
	}
	if err := (&RetailerRequestGate{}).Reserve(context.Background(), retailerID, time.Second); err == nil {
		t.Fatal("Reserve accepted a nil database")
	}
}

type reservationResult struct {
	at  time.Time
	err error
}

func resetRetailerRequestState(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var retailerID int64
	if err := db.QueryRow(`SELECT id FROM retailers WHERE slug = 'pokemoncenter_us'`).Scan(&retailerID); err != nil {
		t.Fatalf("read Pokemon Center retailer: %v", err)
	}
	reset := func() {
		if _, err := db.Exec(`
			INSERT INTO retailer_request_state (retailer_id)
			VALUES ($1)
			ON CONFLICT (retailer_id) DO UPDATE
			   SET next_request_at = NULL,
			       consecutive_challenge_failures = 0,
			       last_failure_code = NULL,
			       updated_at = clock_timestamp()
		`, retailerID); err != nil {
			t.Errorf("reset retailer request state: %v", err)
		}
	}
	reset()
	t.Cleanup(reset)
	return retailerID
}

func assertReservedDeadlineInFuture(t *testing.T, db *sql.DB, retailerID int64) {
	t.Helper()
	if delay := retailerRequestDelay(t, db, retailerID); delay <= 0 {
		t.Fatalf("reserved deadline delay = %s, want positive", delay)
	}
}

func retailerRequestDelay(t *testing.T, db *sql.DB, retailerID int64) time.Duration {
	t.Helper()
	var nextRequest, databaseNow time.Time
	if err := db.QueryRow(`
		SELECT next_request_at, clock_timestamp()
		  FROM retailer_request_state
		 WHERE retailer_id = $1
	`, retailerID).Scan(&nextRequest, &databaseNow); err != nil {
		t.Fatalf("read retailer request delay: %v", err)
	}
	return nextRequest.Sub(databaseNow)
}

func readRetailerRequestState(t *testing.T, db *sql.DB, retailerID int64) (time.Time, int, sql.NullString) {
	t.Helper()
	var nextRequest time.Time
	var failures int
	var failureCode sql.NullString
	if err := db.QueryRow(`
		SELECT next_request_at, consecutive_challenge_failures, last_failure_code
		  FROM retailer_request_state
		 WHERE retailer_id = $1
	`, retailerID).Scan(&nextRequest, &failures, &failureCode); err != nil {
		t.Fatalf("read retailer request state: %v", err)
	}
	return nextRequest, failures, failureCode
}
