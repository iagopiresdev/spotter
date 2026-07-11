package monitor

import (
	"testing"
	"time"
)

func TestIsStaleUsesIntervalGraceAndFutureSchedule(t *testing.T) {
	now := time.Date(2026, time.July, 11, 2, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		lastAttempt time.Time
		nextPoll    *time.Time
		interval    string
		want        bool
	}{
		"recent attempt": {
			lastAttempt: now.Add(-time.Minute),
			interval:    "30s",
		},
		"minimum grace exceeded": {
			lastAttempt: now.Add(-3 * time.Minute),
			interval:    "30s",
			want:        true,
		},
		"long interval grace": {
			lastAttempt: now.Add(-4 * time.Minute),
			interval:    "2m",
		},
		"invalid interval fallback": {
			lastAttempt: now.Add(-3 * time.Minute),
			interval:    "invalid",
			want:        true,
		},
		"future retry deadline": {
			lastAttempt: now.Add(-10 * time.Minute),
			nextPoll:    timePointer(now.Add(time.Minute)),
			interval:    "30s",
		},
		"implausible future deadline cannot hide stale state": {
			lastAttempt: now.Add(-3 * time.Minute),
			nextPoll:    timePointer(now.Add(365 * 24 * time.Hour)),
			interval:    "30s",
			want:        true,
		},
		"four sku aggregate cadence remains fresh": {
			lastAttempt: now.Add(-2*time.Minute - 15*time.Second),
			nextPoll:    timePointer(now.Add(-15 * time.Second)),
			interval:    "30s",
		},
		"aggregate cadence eventually becomes stale": {
			lastAttempt: now.Add(-7 * time.Minute),
			nextPoll:    timePointer(now.Add(-5 * time.Minute)),
			interval:    "30s",
			want:        true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := IsStale(test.lastAttempt, test.nextPoll, test.interval, now); got != test.want {
				t.Fatalf("IsStale=%t, want %t", got, test.want)
			}
		})
	}
}

func timePointer(value time.Time) *time.Time {
	return &value
}
