// Package monitor owns shared monitor-health policy.
package monitor

import "time"

const (
	defaultPollInterval = 30 * time.Second
	minimumFreshness    = 2 * time.Minute
	maximumDuration     = time.Duration(1<<63 - 1)
	// MaximumScheduledCadence bounds persisted schedules used to extend
	// freshness or delay tracker startup.
	MaximumScheduledCadence = time.Hour
)

// IsStale reports whether a completed attempt is outside its retailer-aware
// freshness window. A persisted schedule can extend the base interval when a
// retailer-wide gate makes the expected per-SKU cadence longer.
func IsStale(lastAttempt time.Time, nextPoll *time.Time, intervalHint string, now time.Time) bool {
	interval, err := time.ParseDuration(intervalHint)
	if err != nil || interval <= 0 {
		interval = defaultPollInterval
	}
	if interval > MaximumScheduledCadence {
		interval = MaximumScheduledCadence
	}
	if nextPoll != nil {
		scheduledCadence := nextPoll.Sub(lastAttempt)
		if scheduledCadence > interval && scheduledCadence <= MaximumScheduledCadence {
			interval = scheduledCadence
		}
	}
	grace := maximumDuration
	if interval <= maximumDuration/3 {
		grace = 3 * interval
	}
	if grace < minimumFreshness {
		grace = minimumFreshness
	}
	return now.Sub(lastAttempt) > grace
}
