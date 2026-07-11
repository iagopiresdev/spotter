package eventbus

import (
	"errors"
	"testing"
	"time"
)

func TestHandlerRetryPolicySeparatesTransientAndPoisonFailures(t *testing.T) {
	consumer := &Consumer{
		RetryThreshold: 7,
		RetryBase:      10 * time.Second,
		RetryMax:       time.Minute,
	}
	config := consumer.handlerRetryConfig(2*time.Second, 3)
	poison := config.policy(errors.New("invalid payload"))
	if poison.threshold != 3 || retryBackoff(poison, 2) != 2*time.Second {
		t.Fatalf("poison policy = %+v", poison)
	}
	transient := config.policy(directedTransientError{after: 45 * time.Second})
	if transient.threshold != 7 || retryBackoff(transient, 1) != 45*time.Second || retryBackoff(transient, 4) != time.Minute {
		t.Fatalf("transient policy = %+v", transient)
	}
	oversizedDirected := config.policy(directedTransientError{after: 24 * time.Hour})
	if oversizedDirected.directed != maxDirectedRetry || retryBackoff(oversizedDirected, 1) != maxDirectedRetry {
		t.Fatalf("oversized directed policy = %+v", oversizedDirected)
	}
}

type directedTransientError struct {
	after time.Duration
}

func (e directedTransientError) Error() string                     { return "transient" }
func (e directedTransientError) Retryable() bool                   { return true }
func (e directedTransientError) RetryAfterDuration() time.Duration { return e.after }
