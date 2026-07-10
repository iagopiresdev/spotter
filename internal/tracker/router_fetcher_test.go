package tracker

import (
	"context"
	"strings"
	"testing"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

type retailerRecordingFetcher struct {
	status string
	seen   []SKU
}

func (f *retailerRecordingFetcher) Fetch(_ context.Context, sku SKU, _ *proxy.Proxy) (Observation, error) {
	f.seen = append(f.seen, sku)
	return Observation{Status: f.status}, nil
}

func TestRouterFetcherRoutesByRetailer(t *testing.T) {
	pokemonCenter := &retailerRecordingFetcher{status: "in_stock"}
	target := &retailerRecordingFetcher{status: "out_of_stock"}
	router, err := NewRouterFetcher(map[string]Fetcher{
		"pokemoncenter_us": pokemonCenter,
		"target":           target,
	})
	if err != nil {
		t.Fatalf("NewRouterFetcher: %v", err)
	}

	for _, test := range []struct {
		retailer string
		status   string
	}{
		{retailer: "pokemoncenter_us", status: "in_stock"},
		{retailer: "target", status: "out_of_stock"},
	} {
		observation, err := router.Fetch(context.Background(), SKU{Retailer: test.retailer}, &proxy.Proxy{})
		if err != nil {
			t.Fatalf("Fetch(%s): %v", test.retailer, err)
		}
		if observation.Status != test.status {
			t.Fatalf("Fetch(%s) status=%q, want %q", test.retailer, observation.Status, test.status)
		}
	}
	if len(pokemonCenter.seen) != 1 || len(target.seen) != 1 {
		t.Fatalf("route calls: pokemoncenter=%d target=%d", len(pokemonCenter.seen), len(target.seen))
	}
}

func TestRouterFetcherRejectsInvalidConfigurationAndRetailers(t *testing.T) {
	if _, err := NewRouterFetcher(nil); err == nil {
		t.Fatal("empty router configuration was accepted")
	}
	if _, err := NewRouterFetcher(map[string]Fetcher{"target": nil}); err == nil {
		t.Fatal("nil retailer fetcher was accepted")
	}
	router, err := NewRouterFetcher(map[string]Fetcher{"target": &retailerRecordingFetcher{}})
	if err != nil {
		t.Fatalf("NewRouterFetcher: %v", err)
	}
	_, err = router.Fetch(context.Background(), SKU{Retailer: "unsupported"}, &proxy.Proxy{})
	if err == nil || !strings.Contains(err.Error(), "unsupported retailer") {
		t.Fatalf("error = %v, want unsupported retailer", err)
	}
}
