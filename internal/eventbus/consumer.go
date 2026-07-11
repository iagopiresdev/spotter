package eventbus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

const (
	// PoisonThreshold is the default number of failures before a consumer
	// dead-letters one event and advances.
	PoisonThreshold = 5
	// DefaultPollInterval bounds delivery latency when a notification is lost.
	DefaultPollInterval = 2 * time.Second
	defaultBatchSize    = 100
	consumerLockScope   = int32(0x53504f54)
)

// ErrConsumerAlreadyRunning prevents two processes from sharing one durable
// offset and invoking the same handler concurrently.
var ErrConsumerAlreadyRunning = errors.New("eventbus: consumer name is already running")

// Row is one canonical event as read from event_log.
type Row struct {
	ID             int64
	Type           string
	Payload        []byte
	IdempotencyKey *string
	TraceID        string
	CreatedAt      time.Time
	ProcessedBy    []string
}

// Handler processes one row. Handlers must be idempotent because a successful
// side effect can be replayed if the following offset transaction fails.
type Handler func(ctx context.Context, row Row) error

// FailureCoder lets a handler provide a stable, redacted dead-letter reason.
// Arbitrary error text is never persisted by the event bus.
type FailureCoder interface {
	FailureCode() string
}

// Consumer delivers the global event log sequentially for one consumer name.
// DSN is used only for the dedicated LISTEN connection and is never logged.
// The advisory lock excludes healthy peers, but loss of that listener session
// can overlap an in-flight handler with a replacement process. Handlers must
// therefore remain idempotent even though offset updates are fenced.
type Consumer struct {
	Name    string
	DSN     string
	Handler Handler
	DB      *sql.DB
	Log     *slog.Logger

	PollInterval    time.Duration
	PoisonThreshold int
	RetryThreshold  int
	RetryBase       time.Duration
	RetryMax        time.Duration
	BatchSize       int
	// Ready receives a best-effort signal after the advisory lock, LISTEN, and
	// offset row are ready. The send is nonblocking.
	Ready chan<- struct{}
}

// Run owns one native pgx LISTEN session for the consumer lifetime. It listens
// before its initial event-log drain, ignores notification payloads, and polls
// on a timer as the durability fallback.
func (c *Consumer) Run(ctx context.Context) error {
	pollInterval, poisonThreshold, batchSize, log, err := c.config()
	if err != nil {
		return err
	}
	retryConfig := c.handlerRetryConfig(pollInterval, poisonThreshold)

	listener, err := openListener(ctx, c.DSN, c.Name)
	if err != nil {
		return err
	}
	defer func() { closeListener(listener) }()

	if err := c.ensureOffsetRow(ctx); err != nil {
		return fmt.Errorf("eventbus.Consumer.Run: ensure offset: %w", err)
	}
	log.Info("eventbus: consumer ready", "consumer", c.Name)
	if c.Ready != nil {
		select {
		case c.Ready <- struct{}{}:
		default:
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		drainErr := c.drain(ctx, batchSize, retryConfig, log)
		var retryPending *handlerRetryPending
		if errors.As(drainErr, &retryPending) {
			if err := c.touchHeartbeat(ctx); err != nil {
				log.Error("eventbus: heartbeat update failed",
					"consumer", c.Name,
					"failure_code", "event_store_unavailable")
			}
			wait := retryPending.delay
			if wait > pollInterval {
				wait = pollInterval
			}
			if err := waitForRetry(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if drainErr != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			log.Error("eventbus: durable drain failed",
				"consumer", c.Name,
				"failure_code", "event_store_unavailable")
		} else if err := c.touchHeartbeat(ctx); err != nil {
			log.Error("eventbus: heartbeat update failed",
				"consumer", c.Name,
				"failure_code", "event_store_unavailable")
		}

		waitCtx, cancel := context.WithTimeout(ctx, pollInterval)
		_, waitErr := listener.WaitForNotification(waitCtx)
		cancel()
		if waitErr == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			continue
		}
		log.Warn("eventbus: notification listener disconnected",
			"consumer", c.Name,
			"failure_code", "event_listener_disconnected")
		closeListener(listener)
		listener, err = reopenListener(ctx, c.DSN, c.Name, pollInterval, openListener)
		if err != nil {
			return fmt.Errorf("eventbus.Consumer.Run: restore notification listener: %w", err)
		}
		log.Info("eventbus: notification listener restored", "consumer", c.Name)
	}
}

func (c *Consumer) config() (time.Duration, int, int, *slog.Logger, error) {
	if c.Name == "" {
		return 0, 0, 0, nil, errors.New("eventbus.Consumer: empty name")
	}
	if !validConsumerName(c.Name) {
		return 0, 0, 0, nil, errors.New("eventbus.Consumer: name must use only letters, digits, dot, underscore, or hyphen")
	}
	if c.DSN == "" {
		return 0, 0, 0, nil, errors.New("eventbus.Consumer: empty DSN")
	}
	if c.Handler == nil {
		return 0, 0, 0, nil, errors.New("eventbus.Consumer: nil handler")
	}
	if c.DB == nil {
		return 0, 0, 0, nil, errors.New("eventbus.Consumer: nil DB")
	}
	pollInterval := c.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	poisonThreshold := c.PoisonThreshold
	if poisonThreshold <= 0 {
		poisonThreshold = PoisonThreshold
	}
	batchSize := c.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	return pollInterval, poisonThreshold, batchSize, log, nil
}

func (c *Consumer) drain(ctx context.Context, batchSize int, retryConfig handlerRetryConfig, log *slog.Logger) error {
	for {
		lastID, err := c.readOffset(ctx)
		if err != nil {
			return err
		}
		rows, err := c.fetchAfter(ctx, lastID, batchSize)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}

		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if contains(row.ProcessedBy, c.Name) {
				if err := c.ack(ctx, row.ID); err != nil {
					return err
				}
				continue
			}
			pendingDelay, err := c.pendingRetryDelay(ctx, row.ID)
			if err != nil {
				return err
			}
			if pendingDelay > 0 {
				return &handlerRetryPending{delay: pendingDelay}
			}
			if err := c.Handler(ctx, row); err != nil {
				code := safeFailureCode(err)
				policy := retryConfig.policy(err)
				attempts, deadLettered, nextRetryAt, persistErr := c.recordFailure(ctx, row.ID, code, policy)
				if persistErr != nil {
					return persistErr
				}
				log.Warn("eventbus: handler failed",
					"consumer", c.Name,
					"event_id", row.ID,
					"failure_code", code,
					"attempts", attempts,
					"dead_lettered", deadLettered)
				if !deadLettered {
					return &handlerRetryPending{delay: time.Until(nextRetryAt)}
				}
				continue
			}
			if err := c.ack(ctx, row.ID); err != nil {
				return err
			}
		}
		if len(rows) < batchSize {
			return nil
		}
	}
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Consumer) ensureOffsetRow(ctx context.Context) error {
	_, err := c.DB.ExecContext(ctx, `
		INSERT INTO consumer_offsets (consumer_name, last_event_id)
		VALUES ($1, 0)
		ON CONFLICT (consumer_name) DO NOTHING
	`, c.Name)
	return err
}

func (c *Consumer) touchHeartbeat(ctx context.Context) error {
	result, err := c.DB.ExecContext(ctx, `
		UPDATE consumer_offsets
		   SET updated_at = now()
		 WHERE consumer_name = $1
	`, c.Name)
	if err != nil {
		return err
	}
	return requireOneRow(result, "update consumer heartbeat")
}

func (c *Consumer) readOffset(ctx context.Context) (int64, error) {
	var id int64
	err := c.DB.QueryRowContext(ctx, `
		SELECT last_event_id FROM consumer_offsets WHERE consumer_name = $1
	`, c.Name).Scan(&id)
	return id, err
}

func (c *Consumer) fetchAfter(ctx context.Context, after int64, limit int) ([]Row, error) {
	rows, err := c.DB.QueryContext(ctx, `
		SELECT id, type, payload_json, idempotency_key, trace_id, created_at, processed_by
		  FROM event_log
		 WHERE id > $1
		 ORDER BY id ASC
		 LIMIT $2
	`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []Row
	for rows.Next() {
		var row Row
		var processedBy string
		if err := rows.Scan(
			&row.ID,
			&row.Type,
			&row.Payload,
			&row.IdempotencyKey,
			&row.TraceID,
			&row.CreatedAt,
			&processedBy,
		); err != nil {
			return nil, err
		}
		row.ProcessedBy = pgTextArray(processedBy)
		events = append(events, row)
	}
	return events, rows.Err()
}

func (c *Consumer) ack(ctx context.Context, eventID int64) error {
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := markProcessed(ctx, tx, c.Name, eventID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE consumer_offsets
		   SET last_event_id = $2,
		       last_event_id_fence = $2,
		       failing_event_id = NULL,
		       failure_count = 0,
		       failure_first_seen = NULL,
		       last_failure_code = NULL,
		       next_retry_at = NULL,
		       updated_at = now()
		 WHERE consumer_name = $1
		   AND last_event_id < $2
	`, c.Name, eventID)
	if err != nil {
		return err
	}
	if err := requireOneRow(result, "advance consumer offset"); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *Consumer) recordFailure(
	ctx context.Context,
	eventID int64,
	code string,
	policy handlerFailurePolicy,
) (int, bool, time.Time, error) {
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var lockedEventID int64
	if err := tx.QueryRowContext(ctx, `
		SELECT id
		  FROM event_log
		 WHERE id = $1
		 FOR UPDATE
	`, eventID).Scan(&lockedEventID); err != nil {
		return 0, false, time.Time{}, err
	}

	var lastID int64
	var failingEventID sql.NullInt64
	var failureCount int
	var firstSeen sql.NullTime
	if err := tx.QueryRowContext(ctx, `
		SELECT last_event_id, failing_event_id, failure_count, failure_first_seen
		  FROM consumer_offsets
		 WHERE consumer_name = $1
		 FOR UPDATE
	`, c.Name).Scan(&lastID, &failingEventID, &failureCount, &firstSeen); err != nil {
		return 0, false, time.Time{}, err
	}
	if lastID >= eventID {
		return 0, false, time.Time{}, errors.New("eventbus: cannot fail an event behind the committed offset")
	}

	now := time.Now().UTC()
	if !failingEventID.Valid || failingEventID.Int64 != eventID {
		failureCount = 1
		firstSeen = sql.NullTime{Time: now, Valid: true}
	} else {
		failureCount++
	}
	if !firstSeen.Valid {
		firstSeen = sql.NullTime{Time: now, Valid: true}
	}

	if failureCount < policy.threshold {
		nextRetryAt := now.Add(retryBackoff(policy, failureCount))
		result, err := tx.ExecContext(ctx, `
			UPDATE consumer_offsets
			   SET failing_event_id = $2,
			       failure_count = $3,
			       failure_first_seen = $4,
			       last_failure_code = $5,
			       next_retry_at = $6,
			       updated_at = now()
			 WHERE consumer_name = $1
		`, c.Name, eventID, failureCount, firstSeen.Time, code, nextRetryAt)
		if err != nil {
			return 0, false, time.Time{}, err
		}
		if err := requireOneRow(result, "persist consumer failure"); err != nil {
			return 0, false, time.Time{}, err
		}
		if err := tx.Commit(); err != nil {
			return 0, false, time.Time{}, err
		}
		return failureCount, false, nextRetryAt, nil
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO event_dead_letter
		    (consumer_name, event_id, reason, attempts, first_seen, last_seen)
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (consumer_name, event_id) DO UPDATE
		   SET reason = EXCLUDED.reason,
		       attempts = GREATEST(event_dead_letter.attempts, EXCLUDED.attempts),
		       first_seen = LEAST(event_dead_letter.first_seen, EXCLUDED.first_seen),
		       last_seen = now()
	`, c.Name, eventID, code, failureCount, firstSeen.Time); err != nil {
		return 0, false, time.Time{}, err
	}
	if err := markProcessed(ctx, tx, c.Name, eventID); err != nil {
		return 0, false, time.Time{}, err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE consumer_offsets
		   SET last_event_id = $2,
		       last_event_id_fence = $2,
		       failing_event_id = NULL,
		       failure_count = 0,
		       failure_first_seen = NULL,
		       last_failure_code = NULL,
		       next_retry_at = NULL,
		       updated_at = now()
		 WHERE consumer_name = $1
		   AND last_event_id < $2
	`, c.Name, eventID)
	if err != nil {
		return 0, false, time.Time{}, err
	}
	if err := requireOneRow(result, "advance consumer offset after dead letter"); err != nil {
		return 0, false, time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, time.Time{}, err
	}
	return failureCount, true, time.Time{}, nil
}
