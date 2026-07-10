package main

import (
	"strings"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/tracker"
)

func mapLookup(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestBuildRetailerFetcherDoesNotRequireTargetKeyForPokemonCenter(t *testing.T) {
	skus := []tracker.SKU{{Retailer: "pokemoncenter_us", ExternalID: "699-85363"}}
	if _, err := buildRetailerFetcher(skus, mapLookup(nil), nil); err != nil {
		t.Fatalf("Pokemon Center-only fetcher: %v", err)
	}
}

func TestBuildRetailerFetcherRequiresTargetKeyOnlyWhenTargetIsActive(t *testing.T) {
	targetSKU := tracker.SKU{Retailer: "target", ExternalID: "95120834"}
	if _, err := buildRetailerFetcher([]tracker.SKU{targetSKU}, mapLookup(nil), nil); err == nil || !strings.Contains(err.Error(), "TARGET_REDSKY_KEY") {
		t.Fatalf("error = %v, want missing Target key", err)
	}

	mixed := []tracker.SKU{
		{Retailer: "pokemoncenter_us", ExternalID: "699-85363"},
		targetSKU,
	}
	if _, err := buildRetailerFetcher(mixed, mapLookup(map[string]string{"TARGET_REDSKY_KEY": "test-key"}), nil); err != nil {
		t.Fatalf("mixed retailer fetcher: %v", err)
	}
}

func TestPollIntervalUsesRetailerDefaultsAndBoundsConfiguration(t *testing.T) {
	for _, test := range []struct {
		retailer string
		hint     string
		want     time.Duration
	}{
		{retailer: "pokemoncenter_us", want: 30 * time.Second},
		{retailer: "target", want: 8 * time.Second},
		{retailer: "pokemoncenter_us", hint: "45s", want: 45 * time.Second},
	} {
		got, err := pollInterval(test.retailer, test.hint)
		if err != nil {
			t.Fatalf("pollInterval(%q, %q): %v", test.retailer, test.hint, err)
		}
		if got != test.want {
			t.Fatalf("pollInterval(%q, %q)=%s, want %s", test.retailer, test.hint, got, test.want)
		}
	}
	for _, hint := range []string{"invalid", "1s"} {
		if _, err := pollInterval("pokemoncenter_us", hint); err == nil {
			t.Fatalf("pollInterval accepted %q", hint)
		}
	}
}
