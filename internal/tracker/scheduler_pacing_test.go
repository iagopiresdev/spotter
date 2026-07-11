package tracker

import (
	"context"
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
