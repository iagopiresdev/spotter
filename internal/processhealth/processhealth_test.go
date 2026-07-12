package processhealth

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	processHealthTestLockScope int32 = 0x53505448
	processHealthTestLockKey   int32 = 0x54455354
)

func TestRegisterRejectsInvalidInputs(t *testing.T) {
	if run, err := Register(context.Background(), nil, ProcessTracker); run != nil || err == nil {
		t.Fatalf("nil database registration run=%v err=%v", run, err)
	}
	if run, err := Register(context.Background(), &sql.DB{}, "unknown"); run != nil || err == nil {
		t.Fatalf("unknown process registration run=%v err=%v", run, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if run, err := Register(canceled, &sql.DB{}, ProcessTracker); run != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled registration run=%v err=%v", run, err)
	}
}

func TestSuperviseCancelsRuntimeOnMonitorFailure(t *testing.T) {
	heartbeatErr := errors.New("synthetic heartbeat failure")
	runtimeCanceled := make(chan struct{})
	err := Supervise(
		context.Background(),
		func(context.Context) error { return heartbeatErr },
		func(ctx context.Context) error {
			<-ctx.Done()
			close(runtimeCanceled)
			return ctx.Err()
		},
	)
	if !errors.Is(err, ErrHeartbeatUnavailable) || !errors.Is(err, heartbeatErr) {
		t.Fatalf("Supervise error = %v", err)
	}
	select {
	case <-runtimeCanceled:
	default:
		t.Fatal("heartbeat failure did not cancel runtime")
	}
}

func TestSupervisePreservesRuntimeResult(t *testing.T) {
	runtimeErr := errors.New("synthetic runtime failure")
	err := Supervise(
		context.Background(),
		func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
		func(context.Context) error { return runtimeErr },
	)
	if !errors.Is(err, runtimeErr) || errors.Is(err, ErrHeartbeatUnavailable) {
		t.Fatalf("Supervise error = %v", err)
	}

	if err := Supervise(context.Background(), nil, func(context.Context) error { return nil }); err == nil {
		t.Fatal("nil monitor was accepted")
	}
	if err := Supervise(context.Background(), func(context.Context) error { return nil }, nil); err == nil {
		t.Fatal("nil runtime was accepted")
	}
}

func TestSupervisePreservesConcurrentMonitorAndRuntimeFailures(t *testing.T) {
	heartbeatErr := errors.New("synthetic heartbeat failure")
	runtimeErr := errors.New("synthetic runtime failure")
	err := Supervise(
		context.Background(),
		func(context.Context) error { return heartbeatErr },
		func(context.Context) error { return runtimeErr },
	)
	if !errors.Is(err, ErrHeartbeatUnavailable) || !errors.Is(err, heartbeatErr) || !errors.Is(err, runtimeErr) {
		t.Fatalf("Supervise error = %v", err)
	}
}

func TestRunLifecycleUsesDatabaseTimeAndFencesSupersededInstances(t *testing.T) {
	db := openProcessHealthTestDB(t)
	lockProcessHealthTests(t, db)
	clearProcessRuns(t, db, ProcessTracker)
	t.Cleanup(func() { clearProcessRuns(t, db, ProcessTracker) })
	ctx := context.Background()

	first, err := Register(ctx, db, ProcessTracker)
	if err != nil {
		t.Fatalf("register first run: %v", err)
	}
	if err := uuid.Validate(first.InstanceID()); err != nil {
		t.Fatalf("registered run instance ID = %q: %v", first.InstanceID(), err)
	}
	var nilRun *Run
	if nilRun.InstanceID() != "" {
		t.Fatal("nil run exposed an instance ID")
	}
	var firstStarted time.Time
	var firstHeartbeat time.Time
	var firstUnclean bool
	if err := db.QueryRow(`
		SELECT started_at, last_heartbeat_at, unclean_restart
		  FROM runtime_process_runs
		 WHERE id = $1
	`, first.id).Scan(&firstStarted, &firstHeartbeat, &firstUnclean); err != nil {
		t.Fatalf("read first run: %v", err)
	}
	if firstUnclean || !firstHeartbeat.Equal(firstStarted) {
		t.Fatalf("first run started=%s heartbeat=%s unclean=%t", firstStarted, firstHeartbeat, firstUnclean)
	}

	time.Sleep(2 * time.Millisecond)
	var databaseBefore time.Time
	if err := db.QueryRow(`SELECT clock_timestamp()`).Scan(&databaseBefore); err != nil {
		t.Fatalf("read database time before heartbeat: %v", err)
	}
	if err := first.Heartbeat(ctx); err != nil {
		t.Fatalf("heartbeat first run: %v", err)
	}
	var databaseAfter time.Time
	var persistedHeartbeat time.Time
	if err := db.QueryRow(`
		SELECT clock_timestamp(), last_heartbeat_at
		  FROM runtime_process_runs
		 WHERE id = $1
	`, first.id).Scan(&databaseAfter, &persistedHeartbeat); err != nil {
		t.Fatalf("read heartbeat: %v", err)
	}
	if persistedHeartbeat.Before(databaseBefore) || persistedHeartbeat.After(databaseAfter) || !persistedHeartbeat.After(firstHeartbeat) {
		t.Fatalf("heartbeat %s is outside database interval [%s, %s]", persistedHeartbeat, databaseBefore, databaseAfter)
	}
	if err := first.Stop(ctx, "tracker_stopped"); err != nil {
		t.Fatalf("stop first run: %v", err)
	}
	if err := first.Heartbeat(ctx); !errors.Is(err, ErrRunFenced) {
		t.Fatalf("stopped run heartbeat error = %v", err)
	}
	if err := first.Stop(ctx, "INVALID"); err == nil {
		t.Fatal("invalid stop code was accepted")
	}

	second, err := Register(ctx, db, ProcessTracker)
	if err != nil {
		t.Fatalf("register second run: %v", err)
	}
	third, err := Register(ctx, db, ProcessTracker)
	if err != nil {
		t.Fatalf("register third run: %v", err)
	}
	if err := second.Heartbeat(ctx); !errors.Is(err, ErrRunFenced) {
		t.Fatalf("superseded run heartbeat error = %v", err)
	}
	if err := second.Stop(ctx, "tracker_stopped"); !errors.Is(err, ErrRunFenced) {
		t.Fatalf("superseded run stop error = %v", err)
	}
	var replacementCode string
	if err := db.QueryRow(`SELECT stop_code FROM runtime_process_runs WHERE id = $1`, second.id).Scan(&replacementCode); err != nil {
		t.Fatalf("read replacement stop code: %v", err)
	}
	if replacementCode != "process_replaced_unclean" {
		t.Fatalf("replacement stop code = %q", replacementCode)
	}
	if err := third.Stop(ctx, "tracker_stopped"); err != nil {
		t.Fatalf("stop third run: %v", err)
	}

	var starts int
	var uncleanRestarts int
	if err := db.QueryRow(`
		SELECT count(*), count(*) FILTER (WHERE unclean_restart)
		  FROM runtime_process_runs
		 WHERE process_name = $1
	`, ProcessTracker).Scan(&starts, &uncleanRestarts); err != nil {
		t.Fatalf("count run history: %v", err)
	}
	if starts != 3 || uncleanRestarts != 1 {
		t.Fatalf("run history starts=%d unclean=%d", starts, uncleanRestarts)
	}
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

func openProcessHealthTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping database: %v", err)
	}
	return db
}

func clearProcessRuns(t *testing.T, db *sql.DB, processName string) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM runtime_process_runs WHERE process_name = $1`, processName); err != nil {
		t.Fatalf("clear process runs: %v", err)
	}
}
