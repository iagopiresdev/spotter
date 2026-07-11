package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	trackerOwnershipLockScope int32 = 0x53505452
	trackerOwnershipLockKey   int32 = 0x54524b52
	ownershipReleaseTimeout         = 2 * time.Second
)

var errTrackerAlreadyRunning = errors.New("tracker_already_running")
var errTrackerOwnershipReleased = errors.New("tracker_ownership_released")

// trackerOwnership holds a PostgreSQL session advisory lock. PostgreSQL
// releases the lock if the dedicated session is lost. Callers must treat a
// database connection failure as loss of ownership and stop tracker work.
type trackerOwnership struct {
	mu   sync.Mutex
	conn *sql.Conn

	releaseOnce sync.Once
	releaseErr  error
}

func acquireTrackerOwnership(ctx context.Context, db *sql.DB) (*trackerOwnership, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("tracker ownership: nil database")
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("tracker ownership: open dedicated session: %w", err)
	}
	var acquired bool
	if err := conn.QueryRowContext(ctx,
		`SELECT pg_try_advisory_lock($1, $2)`,
		trackerOwnershipLockScope,
		trackerOwnershipLockKey,
	).Scan(&acquired); err != nil {
		discardErr := discardTrackerOwnershipSession(conn)
		return nil, errors.Join(
			fmt.Errorf("tracker ownership: acquire advisory lock: %w", err),
			discardErr,
		)
	}
	if !acquired {
		if err := conn.Close(); err != nil {
			return nil, errors.Join(
				errTrackerAlreadyRunning,
				fmt.Errorf("tracker ownership: close unowned session: %w", err),
			)
		}
		return nil, errTrackerAlreadyRunning
	}
	return &trackerOwnership{conn: conn}, nil
}

// Check verifies the same session that owns the advisory lock. A failure means
// the caller can no longer prove singleton ownership and must stop tracker work.
func (ownership *trackerOwnership) Check(ctx context.Context) error {
	if ownership == nil {
		return errTrackerOwnershipReleased
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ownership.mu.Lock()
	defer ownership.mu.Unlock()
	if ownership.conn == nil {
		return errTrackerOwnershipReleased
	}
	if err := ownership.conn.PingContext(ctx); err != nil {
		return fmt.Errorf("tracker ownership: check dedicated session: %w", err)
	}
	return nil
}

// Release gives up ownership and is safe to call more than once. It uses its
// own bounded context so shutdown cancellation cannot strand a session lock.
func (ownership *trackerOwnership) Release() error {
	if ownership == nil {
		return nil
	}
	ownership.releaseOnce.Do(func() {
		ownership.mu.Lock()
		defer ownership.mu.Unlock()
		if ownership.conn == nil {
			return
		}
		conn := ownership.conn
		ownership.conn = nil

		ctx, cancel := context.WithTimeout(context.Background(), ownershipReleaseTimeout)
		defer cancel()
		var unlocked bool
		if err := conn.QueryRowContext(ctx,
			`SELECT pg_advisory_unlock($1, $2)`,
			trackerOwnershipLockScope,
			trackerOwnershipLockKey,
		).Scan(&unlocked); err != nil {
			ownership.releaseErr = errors.Join(
				fmt.Errorf("tracker ownership: release advisory lock: %w", err),
				discardTrackerOwnershipSession(conn),
			)
			return
		}
		if !unlocked {
			ownership.releaseErr = errors.Join(
				errors.New("tracker ownership: advisory lock was not held"),
				discardTrackerOwnershipSession(conn),
			)
			return
		}
		if err := conn.Close(); err != nil {
			ownership.releaseErr = fmt.Errorf("tracker ownership: close dedicated session: %w", err)
		}
	})
	return ownership.releaseErr
}

// discardTrackerOwnershipSession prevents an uncertain session from returning
// to the pool with a session advisory lock still attached.
func discardTrackerOwnershipSession(conn *sql.Conn) error {
	if conn == nil {
		return nil
	}
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if err != nil && !errors.Is(err, driver.ErrBadConn) && !errors.Is(err, sql.ErrConnDone) {
		return fmt.Errorf("tracker ownership: discard dedicated session: %w", err)
	}
	if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		return fmt.Errorf("tracker ownership: close discarded session: %w", err)
	}
	return nil
}
