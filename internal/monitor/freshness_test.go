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
			lastAttempt: now.Add(-time.Hour),
			nextPoll:    timePointer(now.Add(time.Minute)),
			interval:    "30s",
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
