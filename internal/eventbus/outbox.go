// Package eventbus implements Spotter's Postgres-backed durable event log.
package eventbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
)

// ChannelName is the LISTEN/NOTIFY channel used as a wake signal.
const ChannelName = "spotter_events"

const publishTransactionTimeout = "5s"

// ErrIdempotencyConflict means an idempotency key already belongs to a
// different canonical event.
var ErrIdempotencyConflict = errors.New("eventbus: idempotency key collision")

// Envelope describes the indexed metadata and canonical flat event written to
// event_log. Payload must be the complete SpotterEvent JSON object, including
// the same event_id, type, ts_ms, trace_id, and idempotency_key values.
type Envelope struct {
	EventID        string
	Type           string
	TsMs           int64
	TraceID        string
	IdempotencyKey *string
	Payload        json.RawMessage
}

// Publish writes a canonical event and its wake notification through the
// caller's transaction. PostgreSQL delivers pg_notify only if that transaction
// commits, so a rolled-back state change cannot wake consumers for a missing
// event. Migration 00003 serializes event_log INSERT statements before ID
// allocation. Callers must use READ COMMITTED, acquire domain locks before
// Publish, make Publish the transaction's final database operation, and commit
// immediately afterward.
func Publish(ctx context.Context, tx *sql.Tx, env Envelope) (int64, error) {
	if tx == nil {
		return 0, errors.New("eventbus.Publish: nil transaction")
	}
	if err := validateCanonicalEnvelope(env); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`SELECT set_config('lock_timeout', $1, true),
		        set_config('idle_in_transaction_session_timeout', $1, true),
		        set_config('statement_timeout', $1, true)`,
		publishTransactionTimeout,
	); err != nil {
		return 0, fmt.Errorf("eventbus.Publish: set lock timeout: %w", err)
	}

	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
		ON CONFLICT (idempotency_key) WHERE idempotency_key IS NOT NULL
		DO NOTHING
		RETURNING id
	`, env.Type, string(env.Payload), env.IdempotencyKey, env.TraceID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if env.IdempotencyKey == nil {
			return 0, errors.New("eventbus.Publish: insert returned no row without an idempotency key")
		}
		var matches bool
		err = tx.QueryRowContext(ctx, `
			SELECT id,
			       type = $2
			       AND payload_json = $3::jsonb
			       AND trace_id = $4
			  FROM event_log
			 WHERE idempotency_key = $1
		`, *env.IdempotencyKey, env.Type, string(env.Payload), env.TraceID).Scan(&id, &matches)
		if err != nil {
			return 0, fmt.Errorf("eventbus.Publish: inspect idempotency collision: %w", err)
		}
		if !matches {
			return 0, ErrIdempotencyConflict
		}
	} else if err != nil {
		return 0, fmt.Errorf("eventbus.Publish: insert: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `SELECT pg_notify($1, $2)`, ChannelName, strconv.FormatInt(id, 10)); err != nil {
		return 0, fmt.Errorf("eventbus.Publish: notify: %w", err)
	}
	return id, nil
}

type canonicalEnvelope struct {
	EventID        string  `json:"event_id"`
	Type           string  `json:"type"`
	TsMs           int64   `json:"ts_ms"`
	TraceID        string  `json:"trace_id"`
	IdempotencyKey *string `json:"idempotency_key"`
}

func validateCanonicalEnvelope(env Envelope) error {
	if env.Type == "" {
		return errors.New("eventbus.Publish: empty type")
	}
	if env.TraceID == "" {
		return errors.New("eventbus.Publish: empty trace_id")
	}
	if !canonicalEventIDPattern.MatchString(env.EventID) {
		return errors.New("eventbus.Publish: event_id must use canonical UUID syntax")
	}
	if _, err := uuid.Parse(env.EventID); err != nil {
		return fmt.Errorf("eventbus.Publish: event_id must be a UUID: %w", err)
	}
	if env.TsMs < 0 {
		return errors.New("eventbus.Publish: negative ts_ms")
	}
	if env.IdempotencyKey != nil && *env.IdempotencyKey == "" {
		return errors.New("eventbus.Publish: empty idempotency_key")
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(env.Payload, &fields); err != nil {
		return fmt.Errorf("eventbus.Publish: payload is not valid JSON: %w", err)
	}
	if fields == nil {
		return errors.New("eventbus.Publish: payload must be a JSON object")
	}
	for _, field := range []string{"event_id", "type", "ts_ms", "trace_id", "idempotency_key"} {
		if _, ok := fields[field]; !ok {
			return fmt.Errorf("eventbus.Publish: payload missing %s", field)
		}
	}

	var payload canonicalEnvelope
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return fmt.Errorf("eventbus.Publish: invalid payload envelope: %w", err)
	}
	if payload.EventID != env.EventID {
		return errors.New("eventbus.Publish: payload event_id does not match envelope")
	}
	if payload.Type != env.Type {
		return errors.New("eventbus.Publish: payload type does not match envelope")
	}
	if payload.TsMs != env.TsMs {
		return errors.New("eventbus.Publish: payload ts_ms does not match envelope")
	}
	if payload.TraceID != env.TraceID {
		return errors.New("eventbus.Publish: payload trace_id does not match envelope")
	}
	if !equalOptionalString(payload.IdempotencyKey, env.IdempotencyKey) {
		return errors.New("eventbus.Publish: payload idempotency_key does not match envelope")
	}
	return validateDomainEvent(env.Type, env.Payload, fields, env.IdempotencyKey)
}

func equalOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
