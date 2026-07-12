package operator

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iagopiresdev/spotter/internal/alert"
	"github.com/iagopiresdev/spotter/internal/processhealth"
)

const (
	processHealthTestLockScope int32 = 0x53505448
	processHealthTestLockKey   int32 = 0x54455354
)

func TestStatusExposesProcessHistoryAndRequiresFreshRuntimes(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	lockProcessHealthTests(t, db)
	clearOperatorProcessRuns(t, db)
	t.Cleanup(func() { clearOperatorProcessRuns(t, db) })
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	store := &Store{DB: db, Actor: "process-health-test", Now: func() time.Time { return now }}

	idleReport, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("idle Status: %v", err)
	}
	if idleReport.Status != "idle" || len(idleReport.Processes) != 2 {
		t.Fatalf("idle process status = %+v", idleReport)
	}
	for _, process := range idleReport.Processes {
		if !process.Missing || process.Stale || process.StopState != "never_started" {
			t.Fatalf("never-started process = %+v", process)
		}
	}

	externalSKU := fmt.Sprintf("PROCESS-HEALTH-%d", now.UnixNano())
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)
	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Process health product",
		PriceCeilingUSD: 19.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'out_of_stock', 19.99, $2, $3)
		RETURNING id
	`, record.ID, "process-health-"+uuid.NewString(), now).Scan(&observationID); err != nil {
		t.Fatalf("insert observation: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, consecutive_failures, last_trace_id
		)
		VALUES ($1, 'healthy', $2, $2, $3, 0, 'process-health-test')
	`, record.ID, now, observationID); err != nil {
		t.Fatalf("insert monitor state: %v", err)
	}
	var eventHead int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM event_log`).Scan(&eventHead); err != nil {
		t.Fatalf("read event head: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, alert.ConsumerName); err != nil {
		t.Fatalf("clear alert consumer: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, alert.ConsumerName) })
	if _, err := db.Exec(`
		INSERT INTO consumer_offsets (
		    consumer_name, last_event_id, last_event_id_fence, updated_at
		)
		VALUES ($1, $2, $2, $3)
	`, alert.ConsumerName, eventHead, now); err != nil {
		t.Fatalf("insert alert consumer: %v", err)
	}

	missingReport, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("missing process Status: %v", err)
	}
	if missingReport.Status != "degraded" || !findProcess(t, missingReport.Processes, processhealth.ProcessTracker).Missing || !findProcess(t, missingReport.Processes, processhealth.ProcessAlertRelay).Missing {
		t.Fatalf("missing process report = %+v", missingReport)
	}

	trackerInstance := uuid.NewString()
	alertInstance := uuid.NewString()
	if _, err := db.Exec(`
		INSERT INTO runtime_process_runs (
		    process_name, instance_id, started_at, last_heartbeat_at,
		    stopped_at, stop_code, unclean_restart
		)
		VALUES
		    ($1, $2::uuid, $5::timestamptz - interval '10 minutes', $5::timestamptz - interval '9 minutes',
		     $5::timestamptz - interval '8 minutes', 'tracker_stopped', false),
		    ($1, $3::uuid, $5::timestamptz - interval '3 minutes', $5::timestamptz, NULL, NULL, true),
		    ($4, $6::uuid, $5::timestamptz - interval '3 minutes', $5::timestamptz, NULL, NULL, false)
	`, processhealth.ProcessTracker, uuid.NewString(), trackerInstance, processhealth.ProcessAlertRelay, now, alertInstance); err != nil {
		t.Fatalf("insert process history: %v", err)
	}

	healthyReport, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("healthy process Status: %v", err)
	}
	trackerStatus := findProcess(t, healthyReport.Processes, processhealth.ProcessTracker)
	if healthyReport.Status != "healthy" || trackerStatus.StartCount != 2 || trackerStatus.RestartCount != 1 || trackerStatus.UncleanRestartCount != 1 || !trackerStatus.UncleanRestart {
		t.Fatalf("healthy process report = %+v", healthyReport)
	}
	if trackerStatus.InstanceID == nil || *trackerStatus.InstanceID != trackerInstance || trackerStatus.StopState != "running" || trackerStatus.Missing || trackerStatus.Stale {
		t.Fatalf("latest tracker status = %+v", trackerStatus)
	}

	if _, err := db.Exec(`
		UPDATE runtime_process_runs
		   SET last_heartbeat_at = $2::timestamptz - interval '2 minutes'
		 WHERE instance_id = $1::uuid
	`, trackerInstance, now); err != nil {
		t.Fatalf("age tracker heartbeat: %v", err)
	}
	staleReport, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("stale process Status: %v", err)
	}
	if staleReport.Status != "degraded" || !findProcess(t, staleReport.Processes, processhealth.ProcessTracker).Stale {
		t.Fatalf("stale process report = %+v", staleReport)
	}

	if _, err := db.Exec(`
		UPDATE runtime_process_runs
		   SET stopped_at = $2, stop_code = 'tracker_stopped'
		 WHERE instance_id = $1::uuid
	`, trackerInstance, now); err != nil {
		t.Fatalf("stop tracker run: %v", err)
	}
	stoppedReport, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("stopped process Status: %v", err)
	}
	stoppedTracker := findProcess(t, stoppedReport.Processes, processhealth.ProcessTracker)
	if stoppedReport.Status != "degraded" || !stoppedTracker.Missing || stoppedTracker.Stale || stoppedTracker.StopState != "stopped" || stoppedTracker.StopCode == nil || *stoppedTracker.StopCode != "tracker_stopped" {
		t.Fatalf("stopped process report = %+v", stoppedReport)
	}

	if _, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, false); err != nil {
		t.Fatalf("disable SKU: %v", err)
	}
	idleWithHistory, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("idle history Status: %v", err)
	}
	if idleWithHistory.Status != "idle" || len(idleWithHistory.Processes) != 2 || findProcess(t, idleWithHistory.Processes, processhealth.ProcessTracker).StartCount != 2 {
		t.Fatalf("idle history report = %+v", idleWithHistory)
	}
}

func findProcess(t *testing.T, processes []ProcessStatus, name string) ProcessStatus {
	t.Helper()
	for _, process := range processes {
		if process.Name == name {
			return process
		}
	}
	t.Fatalf("process %q not found in %+v", name, processes)
	return ProcessStatus{}
}

func lockProcessHealthTests(t *testing.T, db *sql.DB) {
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

func clearOperatorProcessRuns(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM runtime_process_runs`); err != nil {
		t.Fatalf("clear process runs: %v", err)
	}
}

func seedFreshProcessRuns(t *testing.T, db *sql.DB, now time.Time) {
	t.Helper()
	clearOperatorProcessRuns(t, db)
	if _, err := db.Exec(`
		INSERT INTO runtime_process_runs (
		    process_name, instance_id, started_at, last_heartbeat_at
		)
		VALUES ($1, $2::uuid, $4, $4), ($3, $5::uuid, $4, $4)
	`, processhealth.ProcessTracker, uuid.NewString(), processhealth.ProcessAlertRelay, now, uuid.NewString()); err != nil {
		t.Fatalf("seed fresh process runs: %v", err)
	}
}
