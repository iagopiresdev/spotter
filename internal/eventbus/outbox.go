// Package eventbus implements the durable outbox pattern that is the seam
// between the Go tracker and the Node checkout workers.
//
// Semantics we guarantee:
//
//  1. A publisher writes an event to event_log inside the SAME transaction
//     as the state change that produced it. If the tx rolls back, the event
//     disappears. There is no "sent but not persisted" state.
//
//  2. A NOTIFY on channel "spotter_events" is only a wake signal. Consumers
//     never trust the NOTIFY payload; they read event_log by id range so a
//     dropped NOTIFY (LISTEN/NOTIFY is not durable) turns into at-most a few
//     seconds of extra latency, not a lost event.
//
//  3. Consumers track their position in consumer_offsets. On startup they
//     resume from last_event_id + 1. Restarting a consumer replays exactly
//     the events since its last commit; idempotency_key handles at-least-once
//     delivery.
//
//  4. Poison events (a consumer keeps failing on the same event id) are
//     moved to event_dead_letter after policy-driven retries and skipped so
//     one broken payload does not stall the whole stream.
//
// This file is the reference implementation of Publisher, Consumer, and
// DeadLetter. Retailer-specific consumers wire on top; they never touch
// event_log directly.
package eventbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ChannelName is the LISTEN/NOTIFY channel used as a wake signal.
const ChannelName = "spotter_events"

// PoisonThreshold is the default number of consecutive failures on a single
// event before the consumer dead-letters it and advances.
const PoisonThreshold = 5

// DefaultPollInterval is how often a consumer wakes up to check for new
// events when no NOTIFY has arrived.
const DefaultPollInterval = 2 * time.Second

// Envelope is the serialised shape written to event_log.payload_json.
// It intentionally mirrors ts/events/schema.ts SpotterEvent envelope.
type Envelope struct {
	EventID        string          `json:"event_id"`
	Type           string          `json:"type"`
	TsMs           int64           `json:"ts_ms"`
	TraceID        string          `json:"trace_id"`
	IdempotencyKey *string         `json:"idempotency_key"`
	Payload        json.RawMessage `json:"payload"`
}

// Row is the durable event as read from event_log.
type Row struct {
	ID             int64
	Type           string
	Payload        json.RawMessage
	IdempotencyKey *string
	TraceID        string
	CreatedAt      time.Time
	ProcessedBy    []string
}

// pgTextArray parses a Postgres TEXT[] literal into []string when the
// database/sql driver hands it to us as a raw string. pgx/stdlib returns
// TEXT[] as "{a,b,c}" (or "{}" empty); we intentionally keep this parser
// small because the column is only used for informational purposes.
func pgTextArray(raw string) []string {
	if raw == "" || raw == "{}" {
		return nil
	}
	inner := strings.TrimPrefix(strings.TrimSuffix(raw, "}"), "{")
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// DBTX is the minimal DB interface Publish requires. Wrap this so callers can
// pass either *sql.DB or *sql.Tx transparently.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Publish writes an event to the outbox inside the caller's transaction and
// fires a NOTIFY so consumers wake immediately. The caller's transaction is
// the durable boundary: if the tx rolls back, both the event row and the
// NOTIFY are undone.
//
// The payload stored in event_log.payload_json is EXACTLY env.Payload (the
// domain-specific body). Envelope fields (event_id, type, trace_id,
// idempotency_key) map to their dedicated columns; keeping payload_json
// scoped to domain data lets consumers write straightforward JSON paths
// against it (e.g. payload_json->>'external_sku') without worrying about
// envelope leakage.
//
// idempotencyKey is optional. When present, a partial UNIQUE index on
// event_log.idempotency_key deduplicates re-publishes across restarts.
func Publish(ctx context.Context, tx DBTX, env Envelope) (int64, error) {
	if env.Type == "" {
		return 0, errors.New("eventbus.Publish: empty type")
	}
	if env.TraceID == "" {
		return 0, errors.New("eventbus.Publish: empty trace_id")
	}
	if len(env.Payload) == 0 {
		return 0, errors.New("eventbus.Publish: empty payload")
	}

	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
		ON CONFLICT (idempotency_key) WHERE idempotency_key IS NOT NULL
		DO UPDATE SET type = event_log.type
		RETURNING id
	`, env.Type, string(env.Payload), env.IdempotencyKey, env.TraceID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("eventbus.Publish: insert: %w", err)
	}

	if _, err := tx.ExecContext(ctx, fmt.Sprintf("NOTIFY %s, '%d'", ChannelName, id)); err != nil {
		// NOTIFY failure is not fatal; consumers will pick up on their next
		// poll tick. Log and continue.
		slog.Warn("eventbus: NOTIFY failed (event still persisted)", "event_id", id, "err", err)
	}

	return id, nil
}

// Consumer polls event_log after its last committed offset, invokes Handler
// for each row, and advances the offset on success. On failure, it retries
// the same row until PoisonThreshold consecutive failures, then dead-letters
// it and advances.
//
// A Consumer is single-threaded per (consumer_name). Run two instances of
// the same consumer at your peril: consumer_offsets is per name, not per
// instance, so both will fight over the same offset row.
type Consumer struct {
	Name    string
	Handler Handler
	DB      *sql.DB
	Log     *slog.Logger
	// PollInterval is how often to check for new events when no NOTIFY is
	// received. 0 falls back to DefaultPollInterval.
	PollInterval time.Duration
	// PoisonThreshold is how many consecutive failures on the same event
	// before dead-lettering. 0 falls back to PoisonThreshold constant.
	PoisonThreshold int
	// BatchSize is how many rows to fetch per tick. 0 falls back to 100.
	BatchSize int
}

// Handler is invoked for each row. Return nil for success (advances offset);
// return a non-nil error to retry the same row on the next tick.
//
// Handlers MUST be idempotent. The outbox guarantees at-least-once delivery.
type Handler func(ctx context.Context, row Row) error

// Run drives the consumer loop. It returns only when ctx is cancelled. The
// caller is responsible for LISTEN registration on the same *sql.DB; this
// method treats LISTEN as an optional wake optimisation and polls anyway.
func (c *Consumer) Run(ctx context.Context) error {
	if c.Name == "" {
		return errors.New("eventbus.Consumer: empty name")
	}
	if c.Handler == nil {
		return errors.New("eventbus.Consumer: nil handler")
	}
	if c.DB == nil {
		return errors.New("eventbus.Consumer: nil DB")
	}
	log := c.Log
	if log == nil {
		log = slog.Default()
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
		batchSize = 100
	}

	if err := c.ensureOffsetRow(ctx); err != nil {
		return fmt.Errorf("eventbus.Consumer.Run: ensure offset: %w", err)
	}

	var (
		failingEventID int64
		failCount      int
	)

	tick := time.NewTicker(pollInterval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			// fall through
		}

		lastID, err := c.readOffset(ctx)
		if err != nil {
			log.Error("eventbus: read offset", "consumer", c.Name, "err", err)
			continue
		}
		rows, err := c.fetchAfter(ctx, lastID, batchSize)
		if err != nil {
			log.Error("eventbus: fetch", "consumer", c.Name, "after", lastID, "err", err)
			continue
		}
		for _, row := range rows {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			if err := c.Handler(ctx, row); err != nil {
				if row.ID == failingEventID {
					failCount++
				} else {
					failingEventID = row.ID
					failCount = 1
				}
				log.Warn("eventbus: handler failed",
					"consumer", c.Name,
					"event_id", row.ID,
					"fail_count", failCount,
					"err", err)

				if failCount >= poisonThreshold {
					if dlErr := c.deadLetter(ctx, row.ID, err.Error(), failCount); dlErr != nil {
						log.Error("eventbus: dead-letter failed",
							"consumer", c.Name,
							"event_id", row.ID,
							"err", dlErr)
						// Do not advance; try again next tick.
						break
					}
					log.Error("eventbus: event dead-lettered",
						"consumer", c.Name,
						"event_id", row.ID,
						"reason", err.Error(),
						"attempts", failCount)
					failingEventID = 0
					failCount = 0
					if err := c.advanceOffset(ctx, row.ID); err != nil {
						log.Error("eventbus: advance offset after dead-letter",
							"consumer", c.Name,
							"event_id", row.ID,
							"err", err)
						break
					}
					continue
				}
				// Not yet poison; stop the batch and retry same row next tick.
				break
			}

			failingEventID = 0
			failCount = 0
			if err := c.advanceOffset(ctx, row.ID); err != nil {
				log.Error("eventbus: advance offset",
					"consumer", c.Name,
					"event_id", row.ID,
					"err", err)
				break
			}
		}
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

func (c *Consumer) readOffset(ctx context.Context) (int64, error) {
	var id int64
	err := c.DB.QueryRowContext(ctx, `
		SELECT last_event_id FROM consumer_offsets WHERE consumer_name = $1
	`, c.Name).Scan(&id)
	return id, err
}

func (c *Consumer) advanceOffset(ctx context.Context, to int64) error {
	_, err := c.DB.ExecContext(ctx, `
		UPDATE consumer_offsets
		   SET last_event_id = $2,
		       updated_at    = now()
		 WHERE consumer_name = $1
		   AND last_event_id < $2
	`, c.Name, to)
	return err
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

	var out []Row
	for rows.Next() {
		var r Row
		var payload []byte
		var processedBy string
		if err := rows.Scan(&r.ID, &r.Type, &payload, &r.IdempotencyKey, &r.TraceID, &r.CreatedAt, &processedBy); err != nil {
			return nil, err
		}
		r.Payload = payload
		r.ProcessedBy = pgTextArray(processedBy)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (c *Consumer) deadLetter(ctx context.Context, eventID int64, reason string, attempts int) error {
	_, err := c.DB.ExecContext(ctx, `
		INSERT INTO event_dead_letter (event_id, reason, attempts, first_seen, last_seen)
		VALUES ($1, $2, $3, now(), now())
		ON CONFLICT DO NOTHING
	`, eventID, reason, attempts)
	return err
}
