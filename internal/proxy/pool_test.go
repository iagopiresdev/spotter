package proxy

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDirectPoolPickHonorsCanceledContext(t *testing.T) {
	pool := NewDirectPool(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, err := pool.Pick(ctx, "target")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got != nil {
		t.Fatalf("expected no reservation, got %+v", got)
	}
	if pool.total != 0 {
		t.Fatalf("canceled pick changed total: %d", pool.total)
	}
	if !pool.lastPickAt.IsZero() {
		t.Fatalf("canceled pick changed last-pick timestamp: %v", pool.lastPickAt)
	}
}

func TestDirectPoolProvidesCookieBackedClient(t *testing.T) {
	pool := NewDirectPool(time.Second)
	reservation, err := pool.Pick(context.Background(), "pokemoncenter_us")
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	defer reservation.Release(Result{Success: true})
	if reservation.HTTPClient == nil || reservation.HTTPClient.Jar == nil {
		t.Fatal("direct reservation must preserve retailer session cookies")
	}
}
