// Package monitor owns shared monitor-health policy.
package monitor

import "time"

const (
	defaultPollInterval = 30 * time.Second
	minimumFreshness    = 2 * time.Minute
)

// IsStale reports whether a completed attempt is outside its retailer-aware
// freshness window. A future persisted next-poll deadline remains fresh.
func IsStale(lastAttempt time.Time, nextPoll *time.Time, intervalHint string, now time.Time) bool {
	if nextPoll != nil && nextPoll.After(now) {
		return false
	}
	interval, err := time.ParseDuration(intervalHint)
	if err != nil || interval <= 0 {
		interval = defaultPollInterval
	}
	grace := 3 * interval
	if grace < minimumFreshness {
		grace = minimumFreshness
	}
	return now.Sub(lastAttempt) > grace
}
