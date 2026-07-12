// Package processhealth persists and supervises runtime process lifecycles.
package processhealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
)

const (
	ProcessTracker    = "tracker"
	ProcessAlertRelay = "alert_relay"

	HeartbeatInterval = 15 * time.Second
	StaleAfter        = time.Minute

	registrationLockScope int32 = 0x53505248
)

var (
	ErrRunFenced            = errors.New("process_health_run_fenced")
	ErrHeartbeatUnavailable = errors.New("process_health_heartbeat_unavailable")
	stableCodePattern       = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

// Run identifies one append-only process start and fences its mutable health
// fields with a unique instance identifier.
type Run struct {
	db                *sql.DB
	id                int64
	instanceID        string
	processName       string
	heartbeatInterval time.Duration
}

// InstanceID returns the non-secret UUID used to correlate this run with
// operator status and structured startup logs.
func (r *Run) InstanceID() string {
	if r == nil {
		return ""
	}
	return r.instanceID
}

// Register serializes starts for one process name and appends a new run. The
// new row records whether the previous latest run stopped cleanly.
func Register(ctx context.Context, db *sql.DB, processName string) (*Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("process health: nil database")
	}
	if !validProcessName(processName) {
		return nil, errors.New("process health: unsupported process name")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("process health: begin registration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		registrationLockScope,
		processName,
	); err != nil {
		return nil, fmt.Errorf("process health: serialize registration: %w", err)
	}

	priorRunID, uncleanRestart, err := latestRunState(ctx, tx, processName)
	if err != nil {
		return nil, err
	}
	if uncleanRestart {
		if err := fenceUncleanRun(ctx, tx, priorRunID); err != nil {
			return nil, err
		}
	}
	instanceID := uuid.NewString()
	var id int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO runtime_process_runs (
		    process_name, instance_id, started_at, last_heartbeat_at,
		    unclean_restart
		)
		SELECT $1, $2::uuid, stamp.at, stamp.at, $3
		  FROM (SELECT clock_timestamp() AS at) AS stamp
		RETURNING id
	`, processName, instanceID, uncleanRestart).Scan(&id); err != nil {
		return nil, fmt.Errorf("process health: append run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("process health: commit registration: %w", err)
	}
	return &Run{
		db:                db,
		id:                id,
		instanceID:        instanceID,
		processName:       processName,
		heartbeatInterval: HeartbeatInterval,
	}, nil
}

func latestRunState(ctx context.Context, tx *sql.Tx, processName string) (int64, bool, error) {
	var id int64
	var stoppedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `
		SELECT id, stopped_at
		  FROM runtime_process_runs
		 WHERE process_name = $1
		 ORDER BY id DESC
		 LIMIT 1
	`, processName).Scan(&id, &stoppedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("process health: inspect prior run: %w", err)
	}
	return id, !stoppedAt.Valid, nil
}

func fenceUncleanRun(ctx context.Context, tx *sql.Tx, id int64) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE runtime_process_runs AS run
		   SET stopped_at = stamp.at,
		       stop_code = 'process_replaced_unclean'
		  FROM (SELECT clock_timestamp() AS at) AS stamp
		 WHERE run.id = $1
		   AND run.stopped_at IS NULL
	`, id)
	if err != nil {
		return fmt.Errorf("process health: fence prior run: %w", err)
	}
	if err := requireOwnedRow(result); err != nil {
		return fmt.Errorf("process health: fence prior run: %w", err)
	}
	return nil
}

// Heartbeat advances the run with database time only while the instance still
// owns an active row.
func (r *Run) Heartbeat(ctx context.Context) error {
	if err := r.validate(); err != nil {
		return err
	}
	result, err := r.db.ExecContext(ctx, `
		UPDATE runtime_process_runs
		   SET last_heartbeat_at = clock_timestamp()
		 WHERE id = $1
		   AND instance_id = $2::uuid
		   AND process_name = $3
		   AND stopped_at IS NULL
		   AND NOT EXISTS (
		       SELECT 1
		         FROM runtime_process_runs AS newer
		        WHERE newer.process_name = $3
		          AND newer.id > $1
		   )
	`, r.id, r.instanceID, r.processName)
	if err != nil {
		return fmt.Errorf("process health: heartbeat: %w", err)
	}
	return requireOwnedRow(result)
}

// Monitor heartbeats until cancellation. Any database or fencing failure is
// returned so the caller can stop the owned runtime.
func (r *Run) Monitor(ctx context.Context) error {
	if err := r.validate(); err != nil {
		return err
	}
	interval := r.heartbeatInterval
	if interval <= 0 {
		interval = HeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := r.Heartbeat(ctx); err != nil {
				return err
			}
		}
	}
}

// Stop records a bounded stable code using a shutdown context supplied by the
// caller. A stopped or superseded instance cannot mutate the row again.
func (r *Run) Stop(ctx context.Context, code string) error {
	if err := r.validate(); err != nil {
		return err
	}
	if !stableCodePattern.MatchString(code) {
		return errors.New("process health: invalid stop code")
	}
	result, err := r.db.ExecContext(ctx, `
		UPDATE runtime_process_runs AS run
		   SET last_heartbeat_at = stamp.at,
		       stopped_at = stamp.at,
		       stop_code = $4
		  FROM (SELECT clock_timestamp() AS at) AS stamp
		 WHERE run.id = $1
		   AND run.instance_id = $2::uuid
		   AND run.process_name = $3
		   AND run.stopped_at IS NULL
		   AND NOT EXISTS (
		       SELECT 1
		         FROM runtime_process_runs AS newer
		        WHERE newer.process_name = $3
		          AND newer.id > $1
		   )
	`, r.id, r.instanceID, r.processName, code)
	if err != nil {
		return fmt.Errorf("process health: stop: %w", err)
	}
	return requireOwnedRow(result)
}

// Supervise runs a heartbeat monitor beside owned work. A monitor failure
// cancels the work and returns a stable sentinel without persisting raw errors.
func Supervise(
	ctx context.Context,
	monitor func(context.Context) error,
	runtime func(context.Context) error,
) error {
	if monitor == nil {
		return errors.New("process health: nil monitor")
	}
	if runtime == nil {
		return errors.New("process health: nil runtime")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	monitorDone := make(chan error, 1)
	runtimeDone := make(chan error, 1)
	go func() { monitorDone <- monitor(runCtx) }()
	go func() { runtimeDone <- runtime(runCtx) }()

	select {
	case runtimeErr := <-runtimeDone:
		cancel()
		monitorErr := <-monitorDone
		if monitorFailed(ctx, monitorErr) {
			return errors.Join(ErrHeartbeatUnavailable, monitorErr, runtimeErr)
		}
		return runtimeErr
	case monitorErr := <-monitorDone:
		if monitorFailed(ctx, monitorErr) {
			cancel()
			runtimeErr := <-runtimeDone
			return errors.Join(ErrHeartbeatUnavailable, monitorErr, runtimeErr)
		}
		cancel()
		return <-runtimeDone
	}
}

func monitorFailed(parent context.Context, err error) bool {
	return parent.Err() == nil && (err == nil || !errors.Is(err, context.Canceled))
}

func (r *Run) validate() error {
	if r == nil || r.db == nil || r.id <= 0 || uuid.Validate(r.instanceID) != nil || !validProcessName(r.processName) {
		return errors.New("process health: invalid run")
	}
	return nil
}

func requireOwnedRow(result sql.Result) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("process health: inspect update: %w", err)
	}
	if rows != 1 {
		return ErrRunFenced
	}
	return nil
}

func validProcessName(name string) bool {
	return name == ProcessTracker || name == ProcessAlertRelay
}
