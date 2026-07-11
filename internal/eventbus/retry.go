package eventbus

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	DefaultRetryThreshold = 8
	DefaultRetryBase      = 30 * time.Second
	DefaultRetryMax       = 15 * time.Minute
	maxDirectedRetry      = time.Hour
)

// RetryableFailure distinguishes transient infrastructure failures from poison
// events. Unknown handler errors remain on the short poison path.
type RetryableFailure interface {
	Retryable() bool
}

// RetryAfterFailure carries a provider-directed minimum delay without exposing
// provider response content.
type RetryAfterFailure interface {
	RetryAfterDuration() time.Duration
}

type handlerRetryConfig struct {
	poisonThreshold int
	retryThreshold  int
	poisonDelay     time.Duration
	retryBase       time.Duration
	retryMax        time.Duration
}

type handlerFailurePolicy struct {
	threshold int
	base      time.Duration
	maximum   time.Duration
	directed  time.Duration
}

type handlerRetryPending struct {
	delay time.Duration
}

func (e *handlerRetryPending) Error() string {
	return "eventbus: handler retry pending"
}

func (c *Consumer) handlerRetryConfig(pollInterval time.Duration, poisonThreshold int) handlerRetryConfig {
	retryThreshold := c.RetryThreshold
	if retryThreshold <= 0 {
		retryThreshold = DefaultRetryThreshold
	}
	retryBase := c.RetryBase
	if retryBase <= 0 {
		retryBase = DefaultRetryBase
	}
	retryMax := c.RetryMax
	if retryMax <= 0 {
		retryMax = DefaultRetryMax
	}
	if retryMax < retryBase {
		retryMax = retryBase
	}
	return handlerRetryConfig{
		poisonThreshold: poisonThreshold,
		retryThreshold:  retryThreshold,
		poisonDelay:     pollInterval,
		retryBase:       retryBase,
		retryMax:        retryMax,
	}
}

func (c handlerRetryConfig) policy(err error) handlerFailurePolicy {
	policy := handlerFailurePolicy{
		threshold: c.poisonThreshold,
		base:      c.poisonDelay,
		maximum:   c.poisonDelay,
	}
	var retryable RetryableFailure
	if !errors.As(err, &retryable) || !retryable.Retryable() {
		return policy
	}
	policy.threshold = c.retryThreshold
	policy.base = c.retryBase
	policy.maximum = c.retryMax
	var directed RetryAfterFailure
	if errors.As(err, &directed) {
		policy.directed = directed.RetryAfterDuration()
		if policy.directed > maxDirectedRetry {
			policy.directed = maxDirectedRetry
		}
	}
	return policy
}

func retryBackoff(policy handlerFailurePolicy, attempt int) time.Duration {
	delay := policy.base
	for current := 1; current < attempt && delay < policy.maximum; current++ {
		if delay >= policy.maximum/2 {
			delay = policy.maximum
			break
		}
		delay *= 2
	}
	if delay > policy.maximum {
		delay = policy.maximum
	}
	if policy.directed > delay {
		delay = policy.directed
	}
	return delay
}

func (c *Consumer) pendingRetryDelay(ctx context.Context, eventID int64) (time.Duration, error) {
	var nextRetryAt sql.NullTime
	err := c.DB.QueryRowContext(ctx, `
		SELECT next_retry_at
		  FROM consumer_offsets
		 WHERE consumer_name = $1
		   AND failing_event_id = $2
	`, c.Name, eventID).Scan(&nextRetryAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !nextRetryAt.Valid {
		return 0, nil
	}
	delay := time.Until(nextRetryAt.Time)
	if delay <= 0 {
		return 0, nil
	}
	return delay, nil
}
