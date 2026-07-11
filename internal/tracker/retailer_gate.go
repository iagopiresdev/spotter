package tracker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const maximumRetailerCooldown = time.Hour

// ErrInvalidRetailerRequestDelay reports a delay that the shared request gate
// cannot safely persist.
var ErrInvalidRetailerRequestDelay = errors.New("tracker: retailer request delay must be positive")

var errRetailerRequestGateUnavailable = errors.New("tracker: retailer request gate unavailable")

type retailerRequestGateError struct {
	cause error
}

func (*retailerRequestGateError) Error() string { return errRetailerRequestGateUnavailable.Error() }

func (err *retailerRequestGateError) Unwrap() []error {
	return []error{errRetailerRequestGateUnavailable, err.cause}
}

// SafeTransportError preserves this redacted sentinel through the Pokemon
// Center client's transport-error sanitizer.
func (*retailerRequestGateError) SafeTransportError() bool { return true }

func retailerRequestGateFailure(err error) error {
	if err == nil {
		return nil
	}
	return &retailerRequestGateError{cause: err}
}

// RetailerRequestGate serializes outbound request slots through Postgres so a
// process restart or overlapping process cannot discard retailer pacing state.
type RetailerRequestGate struct {
	DB *sql.DB
}

// Reserve waits for and atomically reserves one retailer request slot. The
// persisted deadline advances before this method returns to the transport.
func (g *RetailerRequestGate) Reserve(ctx context.Context, retailerID int64, minimumInterval time.Duration) error {
	if err := validateRetailerRequestDelay(minimumInterval); err != nil {
		return err
	}
	if g == nil || g.DB == nil {
		return errors.New("tracker: retailer request gate has no database")
	}

	for {
		wait, reserved, err := g.tryReserve(ctx, retailerID, minimumInterval)
		if err != nil {
			return fmt.Errorf("tracker: reserve retailer request: %w", err)
		}
		if reserved {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// RecordResult persists shared challenge and Retry-After cooldown state. A
// successful result clears challenge failures without changing the slot that
// Reserve already recorded.
func (g *RetailerRequestGate) RecordResult(
	ctx context.Context,
	retailerID int64,
	minimumInterval time.Duration,
	resultErr error,
) error {
	if err := validateRetailerRequestDelay(minimumInterval); err != nil {
		return err
	}
	if g == nil || g.DB == nil {
		return errors.New("tracker: retailer request gate has no database")
	}

	tx, err := g.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("tracker: begin retailer result update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureRetailerRequestState(ctx, tx, retailerID); err != nil {
		return err
	}

	var failures int
	if err := tx.QueryRowContext(ctx, `
		SELECT consecutive_challenge_failures
		  FROM retailer_request_state
		 WHERE retailer_id = $1
		 FOR UPDATE
	`, retailerID).Scan(&failures); err != nil {
		return fmt.Errorf("tracker: lock retailer result state: %w", err)
	}

	if resultErr == nil {
		if _, err := tx.ExecContext(ctx, `
			UPDATE retailer_request_state
			   SET consecutive_challenge_failures = 0,
			       last_failure_code = NULL,
			       updated_at = clock_timestamp()
			 WHERE retailer_id = $1
		`, retailerID); err != nil {
			return fmt.Errorf("tracker: reset retailer result state: %w", err)
		}
		return commitRetailerGateTransaction(tx)
	}

	retryAfter := retryAfterDelay(resultErr)
	challenge := isBan(resultErr)
	if !challenge && retryAfter == 0 {
		return commitRetailerGateTransaction(tx)
	}
	if challenge {
		failures++
	}
	cooldown := retryAfter
	if challenge {
		challengeDelay := cappedChallengeDelay(minimumInterval, failures)
		if challengeDelay > cooldown {
			cooldown = challengeDelay
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE retailer_request_state
		   SET next_request_at = GREATEST(
		           COALESCE(next_request_at, '-infinity'::timestamptz),
		           clock_timestamp() + ($2::bigint * interval '1 microsecond')
		       ),
		       consecutive_challenge_failures = $3,
		       last_failure_code = $4,
		       updated_at = clock_timestamp()
		 WHERE retailer_id = $1
	`, retailerID, durationMicroseconds(cooldown), failures, monitorFailureCode(resultErr)); err != nil {
		return fmt.Errorf("tracker: persist retailer cooldown: %w", err)
	}
	return commitRetailerGateTransaction(tx)
}

func (g *RetailerRequestGate) tryReserve(
	ctx context.Context,
	retailerID int64,
	minimumInterval time.Duration,
) (time.Duration, bool, error) {
	tx, err := g.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureRetailerRequestState(ctx, tx, retailerID); err != nil {
		return 0, false, err
	}

	var nextRequest sql.NullTime
	var databaseNow time.Time
	if err := tx.QueryRowContext(ctx, `
		SELECT next_request_at, clock_timestamp()
		  FROM retailer_request_state
		 WHERE retailer_id = $1
		 FOR UPDATE
	`, retailerID).Scan(&nextRequest, &databaseNow); err != nil {
		return 0, false, err
	}
	if nextRequest.Valid && nextRequest.Time.After(databaseNow) {
		wait := nextRequest.Time.Sub(databaseNow)
		if err := tx.Commit(); err != nil {
			return 0, false, err
		}
		return wait, false, nil
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE retailer_request_state
		   SET next_request_at = clock_timestamp()
		           + ($2::bigint * interval '1 microsecond'),
		       updated_at = clock_timestamp()
		 WHERE retailer_id = $1
	`, retailerID, durationMicroseconds(minimumInterval)); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return 0, true, nil
}

func ensureRetailerRequestState(ctx context.Context, tx *sql.Tx, retailerID int64) error {
	if retailerID <= 0 {
		return errors.New("tracker: retailer request gate requires a positive retailer id")
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO retailer_request_state (retailer_id)
		VALUES ($1)
		ON CONFLICT (retailer_id) DO NOTHING
	`, retailerID); err != nil {
		return fmt.Errorf("tracker: ensure retailer request state: %w", err)
	}
	return nil
}

func validateRetailerRequestDelay(delay time.Duration) error {
	if delay <= 0 {
		return ErrInvalidRetailerRequestDelay
	}
	return nil
}

func retryAfterDelay(err error) time.Duration {
	type retryAfterError interface{ RetryAfterDuration() time.Duration }
	var retryErr retryAfterError
	if !errors.As(err, &retryErr) {
		return 0
	}
	delay := retryErr.RetryAfterDuration()
	if delay <= 0 {
		return 0
	}
	if delay > maximumRetailerCooldown {
		return maximumRetailerCooldown
	}
	return delay
}

func cappedChallengeDelay(base time.Duration, failures int) time.Duration {
	if base > maximumRetailerCooldown {
		base = maximumRetailerCooldown
	}
	return backoffDuration(base, failures, maximumRetailerCooldown)
}

func durationMicroseconds(delay time.Duration) int64 {
	microseconds := int64(delay / time.Microsecond)
	if delay%time.Microsecond != 0 {
		microseconds++
	}
	return microseconds
}

func commitRetailerGateTransaction(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tracker: commit retailer request state: %w", err)
	}
	return nil
}
