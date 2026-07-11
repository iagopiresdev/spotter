package tracker

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

type tickResult struct {
	TraceID       string
	ObservationID int64
}

// MarkSKUConfigurationUnavailable records an enabled SKU that cannot run due
// to missing optional retailer configuration. It does not claim an HTTP poll.
func MarkSKUConfigurationUnavailable(ctx context.Context, db *sql.DB, skuID int64) error {
	if db == nil {
		return errors.New("tracker: cannot record configuration state with nil DB")
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO monitor_state (
		    sku_id, health, last_failure_code, consecutive_failures, updated_at
		)
		VALUES ($1, 'degraded', 'retailer_configuration_missing', 1, now())
		ON CONFLICT (sku_id) DO UPDATE
		   SET health = 'degraded',
		       last_failure_code = 'retailer_configuration_missing',
		       consecutive_failures = GREATEST(monitor_state.consecutive_failures, 1),
		       next_poll_at = NULL,
		       updated_at = now()
	`, skuID)
	return err
}

func (s *Scheduler) loadMonitorSchedule(ctx context.Context, skuID int64) (int, time.Time, error) {
	var failures int
	var nextPoll sql.NullTime
	err := s.DB.QueryRowContext(ctx, `
		SELECT consecutive_failures, next_poll_at
		  FROM monitor_state
		 WHERE sku_id = $1
	`, skuID).Scan(&failures, &nextPoll)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, err
	}
	return failures, nextPoll.Time, nil
}

func recordMonitorSuccess(
	ctx context.Context,
	tx *sql.Tx,
	skuID int64,
	traceID string,
	observationID int64,
	observedPrice *float64,
	observedStatus string,
) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, last_failure_code, consecutive_failures,
		    next_poll_at, last_trace_id, last_known_price_usd,
		    last_known_status, updated_at
		)
		VALUES (
		    $1, 'healthy', now(), now(), $2, NULL, 0, NULL, $3, $4,
		    NULLIF($5, 'unknown'), now()
		)
		ON CONFLICT (sku_id) DO UPDATE
		   SET health = 'healthy',
		       last_attempt_at = now(),
		       last_success_at = now(),
		       last_observation_id = EXCLUDED.last_observation_id,
		       last_failure_code = NULL,
		       consecutive_failures = 0,
		       next_poll_at = NULL,
		       last_trace_id = EXCLUDED.last_trace_id,
		       last_known_price_usd = COALESCE(
		           EXCLUDED.last_known_price_usd,
		           monitor_state.last_known_price_usd
		       ),
		       last_known_status = COALESCE(
		           EXCLUDED.last_known_status,
		           monitor_state.last_known_status
		       ),
		       updated_at = now()
	`, skuID, observationID, traceID, priceArg(observedPrice), observedStatus)
	return err
}

func (s *Scheduler) recordMonitorFailure(ctx context.Context, skuID int64, traceID string, failure error, nextPoll time.Time) error {
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_failure_code,
		    consecutive_failures, next_poll_at, last_trace_id, updated_at
		)
		VALUES ($1, 'degraded', now(), $2, 1, $3, $4, now())
		ON CONFLICT (sku_id) DO UPDATE
		   SET health = 'degraded',
		       last_attempt_at = now(),
		       last_failure_code = EXCLUDED.last_failure_code,
		       consecutive_failures = monitor_state.consecutive_failures + 1,
		       next_poll_at = EXCLUDED.next_poll_at,
		       last_trace_id = EXCLUDED.last_trace_id,
		       updated_at = now()
	`, skuID, monitorFailureCode(failure), nextPoll, traceID)
	return err
}

func (s *Scheduler) setMonitorNextPoll(ctx context.Context, skuID int64, nextPoll time.Time) error {
	_, err := s.DB.ExecContext(ctx, `
		UPDATE monitor_state
		   SET next_poll_at = $2,
		       updated_at = now()
		 WHERE sku_id = $1
	`, skuID, nextPoll)
	return err
}

func monitorFailureCode(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "request_timeout"
	case errors.Is(err, ErrInvalidRetailerRequestDelay):
		return "retailer_pacing_invalid"
	case errors.Is(err, errRetailerRequestGateUnavailable):
		return "retailer_request_state_unavailable"
	case errors.Is(err, proxy.ErrPoolExhausted):
		return "proxy_pool_exhausted"
	case errors.Is(err, errObservationStoreFailed):
		return "observation_store_failed"
	}

	switch statusCode(err) {
	case 401:
		return "retailer_401"
	case 403:
		return "retailer_403"
	case 404:
		return "retailer_404"
	case 418:
		return "retailer_418"
	case 429:
		return "retailer_429"
	case 500, 501, 502, 503, 504, 505, 506, 507, 508, 510, 511:
		return "retailer_5xx"
	}
	if isBan(err) {
		return "retailer_challenge"
	}

	type failureKinder interface{ FailureKind() string }
	var kindErr failureKinder
	if errors.As(err, &kindErr) {
		switch kindErr.FailureKind() {
		case "timeout":
			return "request_timeout"
		case "dns":
			return "dns_failure"
		case "network", "transport", "connection_refused", "connection_reset":
			return "transport_failure"
		case "eof", "unexpected_eof", "response_io":
			return "response_io_failure"
		}
	}
	return "fetch_failed"
}
