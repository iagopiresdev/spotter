package tracker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

type intervalCaptureFetcher struct {
	seen chan time.Duration
}

func (f *intervalCaptureFetcher) Fetch(_ context.Context, sku SKU, _ *proxy.Proxy) (Observation, error) {
	select {
	case f.seen <- sku.PollInterval:
	default:
	}
	return Observation{Status: "out_of_stock", Raw: []byte(`{}`)}, nil
}

func TestSchedulerPropagatesDefaultIntervalToFetcher(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-default-poll-interval")
	resetSKU(t, db, sku.ID)

	fetcher := &intervalCaptureFetcher{seen: make(chan time.Duration, 1)}
	pool := proxy.NewDirectPool(time.Second)
	t.Cleanup(func() { _ = pool.Close() })
	scheduler := &Scheduler{
		DB:       db,
		Pool:     pool,
		Fetcher:  fetcher,
		Interval: 40 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx, []SKU{sku}) }()

	select {
	case got := <-fetcher.seen:
		if got != scheduler.Interval {
			t.Fatalf("fetcher poll interval = %s, want %s", got, scheduler.Interval)
		}
	case <-ctx.Done():
		t.Fatal("scheduler did not invoke fetcher")
	}
	cancel()
	<-done
}

func TestExpectedPerSKUCadenceOnlyAggregatesPokemonCenter(t *testing.T) {
	interval := 30 * time.Second
	if got := expectedPerSKUCadence(SKU{Retailer: "pokemoncenter_us"}, interval, 4); got != 2*time.Minute {
		t.Fatalf("Pokemon Center cadence = %s, want 2m", got)
	}
	if got := expectedPerSKUCadence(SKU{Retailer: "target"}, interval, 4); got != interval {
		t.Fatalf("Target cadence = %s, want %s", got, interval)
	}
}

func TestStartupScheduleWaitDoesNotTurnFreshnessCadenceIntoBlackout(t *testing.T) {
	interval := 30 * time.Second
	if got := startupScheduleWait(10*time.Minute, interval, 0); got != interval {
		t.Fatalf("healthy restart wait = %s, want %s", got, interval)
	}
	if got := startupScheduleWait(10*time.Minute, interval, 2); got != 10*time.Minute {
		t.Fatalf("failed restart wait = %s, want 10m", got)
	}
	if got := startupScheduleWait(2*time.Hour, interval, 2); got != 0 {
		t.Fatalf("implausible restart wait = %s, want 0", got)
	}
}

func TestSchedulerPersistsAggregatePokemonCenterCadence(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	const skuCount = 4
	interval := 40 * time.Millisecond
	skus := make([]SKU, 0, skuCount)
	for index := range skuCount {
		skus = append(skus, seedSKU(t, db, fmt.Sprintf("test-aggregate-cadence-%d", index), "pokemoncenter_us"))
	}

	fetcher := &intervalCaptureFetcher{seen: make(chan time.Duration, skuCount)}
	pool := proxy.NewDirectPool(time.Second)
	t.Cleanup(func() { _ = pool.Close() })
	scheduler := &Scheduler{DB: db, Pool: pool, Fetcher: fetcher, Interval: interval}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx, skus) }()

	type schedule struct {
		lastAttempt time.Time
		nextPoll    time.Time
	}
	schedules := make(map[int64]schedule, skuCount)
	deadline := time.Now().Add(time.Second)
	for len(schedules) < skuCount && time.Now().Before(deadline) {
		for _, sku := range skus {
			if _, exists := schedules[sku.ID]; exists {
				continue
			}
			var sample schedule
			err := db.QueryRow(`
				SELECT last_attempt_at, next_poll_at
				  FROM monitor_state
				 WHERE sku_id = $1
				   AND health = 'healthy'
				   AND next_poll_at IS NOT NULL
			`, sku.ID).Scan(&sample.lastAttempt, &sample.nextPoll)
			switch {
			case err == nil:
				schedules[sku.ID] = sample
			case errors.Is(err, sql.ErrNoRows):
			default:
				t.Fatalf("read monitor schedule: %v", err)
			}
		}
		if len(schedules) < skuCount {
			time.Sleep(10 * time.Millisecond)
		}
	}
	cancel()
	<-done

	if len(schedules) != skuCount {
		t.Fatalf("persisted schedules = %d, want %d", len(schedules), skuCount)
	}
	wantCadence := skuCount * interval
	for skuID, sample := range schedules {
		if got := sample.nextPoll.Sub(sample.lastAttempt); got < wantCadence-10*time.Millisecond {
			t.Fatalf("sku %d persisted cadence = %s, want at least %s", skuID, got, wantCadence)
		}
	}
}

func TestSchedulerDoesNotFetchWhenPersistedScheduleIsUnavailable(t *testing.T) {
	db := openDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	fetcher := &intervalCaptureFetcher{seen: make(chan time.Duration, 1)}
	pool := proxy.NewDirectPool(time.Second)
	t.Cleanup(func() { _ = pool.Close() })
	scheduler := &Scheduler{DB: db, Pool: pool, Fetcher: fetcher, Interval: 5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := scheduler.Run(ctx, []SKU{{ID: 1}}); err == nil {
		t.Fatal("scheduler returned without the canceled context")
	}
	select {
	case <-fetcher.seen:
		t.Fatal("scheduler fetched after monitor schedule read failed")
	default:
	}
}
