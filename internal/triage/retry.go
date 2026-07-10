// Retry engine - reads retry_policies for a bucket, decides the next attempt
// timing + escalation, and emits a retry-scheduled event through the outbox.
//
// Policy is data, not code. The classifier picks a bucket; this file translates
// (bucket_id, attempt_count) into (delay, escalation). No hardcoded backoff.
package triage

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/pkg/events"
)

// EscalationAction mirrors the enum in retry_policies. Codes are stable
// strings so they round-trip through Postgres and Telegram cleanly.
type EscalationAction string

const (
	EscalationRotateProxy         EscalationAction = "rotate_proxy"
	EscalationRotateProfile       EscalationAction = "rotate_profile"
	EscalationSwitchProviderZone  EscalationAction = "switch_provider_zone"
	EscalationDisableSKUTemporary EscalationAction = "disable_sku_temp"
	EscalationPageOperator        EscalationAction = "page_operator"
	EscalationNone                EscalationAction = "none"
)

// BackoffStrategy names the shape of the delay curve. New strategies get
// added here; the Compute function switches on them.
type BackoffStrategy string

const (
	BackoffExponential BackoffStrategy = "exponential" // base * 2^n
	BackoffLinear      BackoffStrategy = "linear"      // base * n
	BackoffFixed       BackoffStrategy = "fixed"       // base
)

// Policy is one row of retry_policies plus the bucket slug for readability.
type Policy struct {
	BucketID              int64
	BucketSlug            string
	Backoff               BackoffStrategy
	BaseDelay             time.Duration
	MaxAttempts           int
	JitterMs              int
	Escalation            EscalationAction
	CooldownAfterEscalate time.Duration
}

// Decision is what the engine returns per attempt.
type Decision struct {
	// Retry indicates whether the caller should schedule another try.
	Retry bool
	// NextAttemptAt is when the retry should fire. Zero if Retry is false.
	NextAttemptAt time.Time
	// Escalation is set when Retry is false because the policy exhausted;
	// callers pipe this into their own action loop (rotate proxy, page, ...).
	Escalation EscalationAction
	// PolicyUsed is the resolved policy, for logging.
	PolicyUsed Policy
}

// Engine wraps a *sql.DB and reads policies lazily. It caches nothing so
// operator hot-patches to retry_policies take effect on the next classify.
type Engine struct {
	DB *sql.DB
}

// Schedule turns (attempt_id, bucket_slug, prior_attempt_count) into a
// Decision + persists a retry-scheduled event through the outbox when
// Retry is true.
//
// prevAttempts is the number of prior attempts for this bucket + attempt_id
// (not the global attempt count). If policy.MaxAttempts <= prevAttempts,
// the decision escalates instead of retrying.
func (e *Engine) Schedule(ctx context.Context, traceID string, attemptID int64, bucketSlug string, prevAttempts int) (Decision, error) {
	if bucketSlug == "" {
		return Decision{}, errors.New("triage.Schedule: empty bucket_slug")
	}
	pol, err := e.loadPolicy(ctx, bucketSlug)
	if err != nil {
		return Decision{}, err
	}
	if prevAttempts >= pol.MaxAttempts {
		return Decision{
			Retry:      false,
			Escalation: pol.Escalation,
			PolicyUsed: pol,
		}, nil
	}
	delay := computeBackoff(pol.Backoff, pol.BaseDelay, prevAttempts, pol.JitterMs)
	proposedNext := time.Now().Add(delay)

	// Emit the retry-scheduled event durably in a fresh tx so the caller's
	// checkout worker does not have to hold a tx across the wall time.
	next, err := e.emitRetry(ctx, traceID, attemptID, bucketSlug, prevAttempts, proposedNext)
	if err != nil {
		return Decision{}, err
	}
	return Decision{
		Retry:         true,
		NextAttemptAt: next,
		Escalation:    EscalationNone,
		PolicyUsed:    pol,
	}, nil
}

func (e *Engine) loadPolicy(ctx context.Context, bucketSlug string) (Policy, error) {
	row := e.DB.QueryRowContext(ctx, `
		SELECT rp.bucket_id,
		       fb.slug,
		       rp.backoff_strategy,
		       rp.jitter_ms,
		       rp.max_attempts,
		       rp.escalation_action,
		       rp.cooldown_after_escalation_s
		  FROM retry_policies rp
		  JOIN failure_buckets fb ON fb.id = rp.bucket_id
		 WHERE fb.slug = $1
	`, bucketSlug)
	var pol Policy
	var strategy string
	var esc string
	var cooldownS int
	var baseDelayMs int
	// We store base delay as jitter_ms + backoff_strategy for now; a
	// dedicated base_delay_ms would be a cleaner column, but the M0
	// migration was scoped tight. We overload jitter_ms as base delay
	// when strategy != "fixed", and use half of it as jitter. Documented
	// in AGENTS.md if this pattern spreads.
	err := row.Scan(&pol.BucketID, &pol.BucketSlug, &strategy, &baseDelayMs, &pol.MaxAttempts, &esc, &cooldownS)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// No policy defined for this bucket. Fall back to a conservative
			// single-retry default so we do not silently drop failures.
			return Policy{
				BucketSlug:            bucketSlug,
				Backoff:               BackoffFixed,
				BaseDelay:             30 * time.Second,
				MaxAttempts:           1,
				JitterMs:              5000,
				Escalation:            EscalationPageOperator,
				CooldownAfterEscalate: 5 * time.Minute,
			}, nil
		}
		return Policy{}, fmt.Errorf("triage.loadPolicy: %w", err)
	}
	pol.Backoff = BackoffStrategy(strategy)
	pol.BaseDelay = time.Duration(baseDelayMs) * time.Millisecond
	pol.JitterMs = baseDelayMs / 2
	pol.Escalation = EscalationAction(esc)
	pol.CooldownAfterEscalate = time.Duration(cooldownS) * time.Second
	return pol, nil
}

func (e *Engine) emitRetry(ctx context.Context, traceID string, attemptID int64, bucketSlug string, prevAttempts int, next time.Time) (time.Time, error) {
	retryOrdinal := prevAttempts + 1
	key := retryIdempotencyKey(attemptID, bucketSlug, retryOrdinal)
	escalation := string(EscalationNone)
	event := events.Event_RetryScheduled{
		EventId:          uuid.NewString(),
		TsMs:             time.Now().UnixMilli(),
		TraceId:          traceID,
		IdempotencyKey:   key,
		Type:             "retry-scheduled",
		AttemptId:        attemptID,
		BucketSlug:       bucketSlug,
		NextAttemptAtMs:  next.UnixMilli(),
		EscalationAction: &escalation,
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return time.Time{}, err
	}
	tx, err := e.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return time.Time{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if _, err := eventbus.Publish(ctx, tx, eventbus.Envelope{
		EventID:        event.EventId,
		Type:           event.Type,
		TsMs:           event.TsMs,
		TraceID:        event.TraceId,
		IdempotencyKey: &event.IdempotencyKey,
		Payload:        raw,
	}); err != nil {
		if errors.Is(err, eventbus.ErrIdempotencyConflict) {
			persistedNext, replayErr := persistedRetryTime(ctx, tx, key, attemptID, bucketSlug)
			if replayErr == nil {
				return persistedNext, nil
			}
			return time.Time{}, errors.Join(err, replayErr)
		}
		return time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, err
	}
	committed = true
	return time.UnixMilli(event.NextAttemptAtMs), nil
}

func persistedRetryTime(ctx context.Context, tx *sql.Tx, key string, attemptID int64, bucketSlug string) (time.Time, error) {
	var raw []byte
	var storedKey string
	if err := tx.QueryRowContext(ctx, `
		SELECT payload_json, idempotency_key
		  FROM event_log
		 WHERE idempotency_key = $1
	`, key).Scan(&raw, &storedKey); err != nil {
		return time.Time{}, fmt.Errorf("triage.persistedRetryTime: %w", err)
	}
	var event events.Event_RetryScheduled
	if err := json.Unmarshal(raw, &event); err != nil {
		return time.Time{}, fmt.Errorf("triage.persistedRetryTime: decode: %w", err)
	}
	if storedKey != key || event.IdempotencyKey != key ||
		event.Type != "retry-scheduled" || event.AttemptId != attemptID || event.BucketSlug != bucketSlug || event.NextAttemptAtMs <= 0 ||
		event.EscalationAction == nil || *event.EscalationAction != string(EscalationNone) {
		return time.Time{}, errors.New("triage.persistedRetryTime: idempotency key belongs to a different retry decision")
	}
	return time.UnixMilli(event.NextAttemptAtMs), nil
}

func retryIdempotencyKey(attemptID int64, bucketSlug string, retryOrdinal int) string {
	encodedBucket := base64.RawURLEncoding.EncodeToString([]byte(bucketSlug))
	return fmt.Sprintf("triage:retry-scheduled:bucket:%s:attempt:%d:ordinal:%d", encodedBucket, attemptID, retryOrdinal)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func computeBackoff(strategy BackoffStrategy, base time.Duration, prev int, jitterMs int) time.Duration {
	var d time.Duration
	switch strategy {
	case BackoffExponential:
		mult := math.Pow(2, float64(prev))
		d = time.Duration(float64(base) * mult)
	case BackoffLinear:
		d = base * time.Duration(prev+1)
	case BackoffFixed, "":
		d = base
	default:
		d = base
	}
	if jitterMs > 0 {
		//nolint:gosec // jitter, not crypto
		off := time.Duration(rand.Int64N(int64(jitterMs))) * time.Millisecond
		d += off
	}
	return d
}
