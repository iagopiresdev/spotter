package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/processhealth"
)

const (
	processHealthTestLockScope int32 = 0x53505448
	processHealthTestLockKey   int32 = 0x54455354
)

func TestAlertProcessOutcomeUsesStableStopCodes(t *testing.T) {
	rawErr := errors.New("raw runtime detail")
	for _, test := range []struct {
		name         string
		err          error
		wantStopCode string
		wantFailure  string
	}{
		{name: "clean", wantStopCode: "alert_relay_stopped"},
		{name: "canceled", err: context.Canceled, wantStopCode: "alert_relay_stopped"},
		{name: "runtime", err: rawErr, wantStopCode: "alert_relay_runtime_failed", wantFailure: "alert_relay_runtime_failed"},
		{name: "health", err: processhealth.ErrHeartbeatUnavailable, wantStopCode: "alert_relay_process_health_unavailable", wantFailure: "alert_process_health_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stopCode, resultErr := alertProcessOutcome(test.err)
			if stopCode != test.wantStopCode {
				t.Fatalf("stop code = %q, want %q", stopCode, test.wantStopCode)
			}
			if failureCode := relayRuntimeFailureCode(resultErr); failureCode != test.wantFailure && !(resultErr == nil && test.wantFailure == "") {
				t.Fatalf("failure code = %q, want %q", failureCode, test.wantFailure)
			}
		})
	}
}

func TestAlertShutdownPreservesPrimaryFailure(t *testing.T) {
	primary := relayError("alert_process_health_unavailable")
	stopErr := errors.New("raw stop detail")
	if err := alertShutdownResult(primary, stopErr); err != primary {
		t.Fatalf("combined shutdown error = %v, want primary", err)
	}
	if code := relayRuntimeFailureCode(alertShutdownResult(nil, stopErr)); code != "alert_process_health_stop_failed" {
		t.Fatalf("stop-only failure code = %q", code)
	}
	if err := alertShutdownResult(nil, processhealth.ErrRunFenced); err != nil {
		t.Fatalf("fenced shutdown error = %v", err)
	}
}

func TestNormalizeConsumerResultRejectsUnexpectedCleanStop(t *testing.T) {
	activeCtx := context.Background()
	if code := relayRuntimeFailureCode(normalizeConsumerResult(activeCtx, nil)); code != "alert_consumer_stopped" {
		t.Fatalf("unexpected stop failure code = %q", code)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := normalizeConsumerResult(canceledCtx, context.Canceled); err != nil {
		t.Fatalf("canceled consumer result = %v", err)
	}
}

func clearAlertProcessRuns(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM runtime_process_runs WHERE process_name = $1`, processhealth.ProcessAlertRelay); err != nil {
		t.Fatalf("clear alert process runs: %v", err)
	}
}

func lockAlertProcessHealthTests(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("open process health test lock connection: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1, $2)`, processHealthTestLockScope, processHealthTestLockKey); err != nil {
		_ = conn.Close()
		t.Fatalf("acquire process health test lock: %v", err)
	}
	t.Cleanup(func() {
		unlockCtx, unlockCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer unlockCancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1, $2)`, processHealthTestLockScope, processHealthTestLockKey)
		_ = conn.Close()
	})
}
