package tracker

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

func TestRecordObservationPersistsHealthyMonitorState(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-monitor-state-healthy", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)

	scheduler := &Scheduler{DB: db}
	observationID, err := scheduler.recordObservation(context.Background(), "trace-monitor-healthy", sku, Observation{
		Status: "out_of_stock",
		Raw:    []byte(`{"state":"OUT_OF_STOCK"}`),
	}, 0)
	if err != nil {
		t.Fatalf("record observation: %v", err)
	}

	var health, traceID string
	var lastAttempt, lastSuccess time.Time
	var storedObservationID int64
	var failureCode sql.NullString
	var failures int
	err = db.QueryRow(`
		SELECT health, last_attempt_at, last_success_at, last_observation_id,
		       last_failure_code, consecutive_failures, last_trace_id
		  FROM monitor_state
		 WHERE sku_id = $1
	`, sku.ID).Scan(
		&health,
		&lastAttempt,
		&lastSuccess,
		&storedObservationID,
		&failureCode,
		&failures,
		&traceID,
	)
	if err != nil {
		t.Fatalf("read monitor state: %v", err)
	}
	if health != "healthy" || failures != 0 || failureCode.Valid {
		t.Fatalf("health=%q failures=%d failure=%v", health, failures, failureCode)
	}
	if storedObservationID != observationID || traceID != "trace-monitor-healthy" {
		t.Fatalf("observation=%d trace=%q", storedObservationID, traceID)
	}
	if lastAttempt.IsZero() || lastSuccess.IsZero() {
		t.Fatalf("missing monitor timestamps: attempt=%s success=%s", lastAttempt, lastSuccess)
	}
}

func TestInitialInStockObservationPublishesActionableTransition(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-monitor-initial-stock", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	price := 59.99

	scheduler := &Scheduler{DB: db}
	if _, err := scheduler.recordObservation(context.Background(), "trace-initial-stock", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"state":"AVAILABLE"}`),
	}, 0); err != nil {
		t.Fatalf("record initial stock: %v", err)
	}

	var from, to string
	if err := db.QueryRow(`
		SELECT payload_json->>'from', payload_json->>'to'
		  FROM event_log
		 WHERE trace_id = 'trace-initial-stock'
	`).Scan(&from, &to); err != nil {
		t.Fatalf("read initial transition: %v", err)
	}
	if from != "unknown" || to != "in_stock" {
		t.Fatalf("initial transition = %s -> %s", from, to)
	}
}

func TestUnknownObservationToActionableStatusPublishesTransition(t *testing.T) {
	for _, status := range []string{"in_stock", "preorder"} {
		t.Run(status, func(t *testing.T) {
			db := openDB(t)
			t.Cleanup(func() { _ = db.Close() })
			sku := seedSKU(t, db, "test-monitor-unknown-to-"+status, "pokemoncenter_us")
			resetSKU(t, db, sku.ID)

			scheduler := &Scheduler{DB: db}
			if _, err := scheduler.recordObservation(context.Background(), "trace-unknown-before-"+status, sku, Observation{
				Status: "unknown",
				Raw:    []byte(`{"state":"UNKNOWN"}`),
			}, 0); err != nil {
				t.Fatalf("record unknown observation: %v", err)
			}
			if _, err := scheduler.recordObservation(context.Background(), "trace-unknown-to-"+status, sku, Observation{
				Status: status,
				Raw:    []byte(`{"state":"ACTIONABLE"}`),
			}, 0); err != nil {
				t.Fatalf("record %s observation: %v", status, err)
			}

			var from, to string
			if err := db.QueryRow(`
				SELECT payload_json->>'from', payload_json->>'to'
				  FROM event_log
				 WHERE trace_id = $1
			`, "trace-unknown-to-"+status).Scan(&from, &to); err != nil {
				t.Fatalf("read transition: %v", err)
			}
			if from != "unknown" || to != status {
				t.Fatalf("transition = %s -> %s, want unknown -> %s", from, to, status)
			}
		})
	}
}

func TestMonitorFailureScheduleSurvivesRestartAndRecovers(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-monitor-state-restart", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)

	scheduler := &Scheduler{DB: db}
	nextPoll := time.Now().UTC().Add(4 * time.Minute).Truncate(time.Microsecond)
	if err := scheduler.recordMonitorFailure(
		context.Background(),
		sku.ID,
		"trace-monitor-failure",
		statusTestError{status: 403},
		nextPoll,
	); err != nil {
		t.Fatalf("record monitor failure: %v", err)
	}

	restarted := &Scheduler{DB: db}
	failures, loadedNextPoll, err := restarted.loadMonitorSchedule(context.Background(), sku.ID)
	if err != nil {
		t.Fatalf("load monitor schedule: %v", err)
	}
	if failures != 1 || !loadedNextPoll.Equal(nextPoll) {
		t.Fatalf("schedule failures=%d next=%s, want 1 and %s", failures, loadedNextPoll, nextPoll)
	}

	var health, failureCode string
	if err := db.QueryRow(`
		SELECT health, last_failure_code
		  FROM monitor_state
		 WHERE sku_id = $1
	`, sku.ID).Scan(&health, &failureCode); err != nil {
		t.Fatalf("read failed state: %v", err)
	}
	if health != "degraded" || failureCode != "retailer_403" {
		t.Fatalf("health=%q failure_code=%q", health, failureCode)
	}

	if _, err := restarted.recordObservation(context.Background(), "trace-monitor-recovered", sku, Observation{
		Status: "out_of_stock",
		Raw:    []byte(`{"state":"OUT_OF_STOCK"}`),
	}, 0); err != nil {
		t.Fatalf("record recovery: %v", err)
	}
	failures, loadedNextPoll, err = restarted.loadMonitorSchedule(context.Background(), sku.ID)
	if err != nil {
		t.Fatalf("reload recovered schedule: %v", err)
	}
	if failures != 0 || !loadedNextPoll.IsZero() {
		t.Fatalf("recovered schedule failures=%d next=%s", failures, loadedNextPoll)
	}
}

func TestMonitorFailureCodesAreStableAndRedacted(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "timeout", err: context.DeadlineExceeded, want: "request_timeout"},
		{name: "forbidden", err: statusTestError{status: 403}, want: "retailer_403"},
		{name: "rate limited", err: statusTestError{status: 429}, want: "retailer_429"},
		{name: "server failure", err: statusTestError{status: 503}, want: "retailer_5xx"},
		{name: "challenge", err: banSignalTestError{}, want: "retailer_challenge"},
		{name: "invalid pacing", err: ErrInvalidRetailerRequestDelay, want: "retailer_pacing_invalid"},
		{
			name: "request state unavailable",
			err:  retailerRequestGateFailure(errors.New("database details")),
			want: "retailer_request_state_unavailable",
		},
		{name: "pool exhausted", err: proxy.ErrPoolExhausted, want: "proxy_pool_exhausted"},
		{
			name: "unknown details",
			err:  errors.New("request failed at https://example.invalid/?token=do-not-persist"),
			want: "fetch_failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := monitorFailureCode(test.err); got != test.want {
				t.Fatalf("monitorFailureCode()=%q, want %q", got, test.want)
			}
		})
	}
}

func TestMissingRetailerConfigurationPersistsDegradedState(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "999000111", "target")
	resetSKU(t, db, sku.ID)

	if err := MarkSKUConfigurationUnavailable(context.Background(), db, sku.ID); err != nil {
		t.Fatalf("MarkSKUConfigurationUnavailable: %v", err)
	}
	var health, code string
	var attempts sql.NullTime
	var failures int
	if err := db.QueryRow(`
		SELECT health, last_failure_code, last_attempt_at, consecutive_failures
		  FROM monitor_state
		 WHERE sku_id = $1
	`, sku.ID).Scan(&health, &code, &attempts, &failures); err != nil {
		t.Fatalf("read configuration state: %v", err)
	}
	if health != "degraded" || code != "retailer_configuration_missing" || attempts.Valid || failures != 1 {
		t.Fatalf("health=%q code=%q attempt=%v failures=%d", health, code, attempts, failures)
	}
}
