package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/processhealth"
	"github.com/iagopiresdev/spotter/internal/tracker"
)

func TestTrackerProcessOutcomeUsesStableStopCodes(t *testing.T) {
	for _, test := range []struct {
		name       string
		runErr     error
		releaseErr error
		wantCode   string
		wantExit   int
	}{
		{name: "clean", wantCode: "tracker_stopped"},
		{name: "canceled", runErr: context.Canceled, wantCode: "tracker_stopped"},
		{name: "runtime", runErr: errors.New("raw runtime detail"), wantCode: "tracker_runtime_failed", wantExit: 1},
		{name: "ownership", runErr: errTrackerOwnershipLost, wantCode: "tracker_ownership_lost", wantExit: 1},
		{name: "health", runErr: processhealth.ErrHeartbeatUnavailable, wantCode: "tracker_process_health_unavailable", wantExit: 1},
		{name: "release", releaseErr: errors.New("raw release detail"), wantCode: "tracker_ownership_release_failed", wantExit: 1},
		{name: "ownership and release", runErr: errTrackerOwnershipLost, releaseErr: errors.New("raw release detail"), wantCode: "tracker_ownership_lost", wantExit: 1},
		{name: "ownership and health", runErr: errors.Join(errTrackerOwnershipLost, processhealth.ErrHeartbeatUnavailable), wantCode: "tracker_ownership_lost", wantExit: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, exit := trackerProcessOutcome(test.runErr, test.releaseErr)
			if code != test.wantCode || exit != test.wantExit {
				t.Fatalf("outcome = (%q, %d), want (%q, %d)", code, exit, test.wantCode, test.wantExit)
			}
		})
	}
}

func TestTrackerShutdownPreservesPrimaryFailure(t *testing.T) {
	stopErr := errors.New("raw stop detail")
	code, exit := trackerShutdownOutcome("tracker_ownership_lost", 1, stopErr)
	if code != "tracker_ownership_lost" || exit != 1 {
		t.Fatalf("combined shutdown = (%q, %d)", code, exit)
	}
	code, exit = trackerShutdownOutcome("tracker_stopped", 0, stopErr)
	if code != "tracker_process_health_stop_failed" || exit != 1 {
		t.Fatalf("stop-only shutdown = (%q, %d)", code, exit)
	}
	code, exit = trackerShutdownOutcome("tracker_stopped", 0, processhealth.ErrRunFenced)
	if code != "tracker_stopped" || exit != 0 {
		t.Fatalf("fenced shutdown = (%q, %d)", code, exit)
	}
}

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

func TestRetailerFetcherFactoryPreservesPokemonCenterStateAcrossReconciliation(t *testing.T) {
	factory := newRetailerFetcherFactory(mapLookup(map[string]string{
		"TARGET_REDSKY_KEY": "test-key",
	}), nil)
	initial := []tracker.SKU{{ID: 1, Retailer: "pokemoncenter_us", ExternalID: "699-85363"}}
	if _, err := factory.build(initial); err != nil {
		t.Fatalf("build initial router: %v", err)
	}
	pokemonCenter := factory.pokemonCenter
	if _, ok := pokemonCenter.(*tracker.PokemonCenterFetcher); !ok {
		t.Fatalf("Pokemon Center adapter = %T, want *tracker.PokemonCenterFetcher", pokemonCenter)
	}

	withoutPokemonCenter := []tracker.SKU{{ID: 2, Retailer: "target", ExternalID: "95120834"}}
	if _, err := factory.build(withoutPokemonCenter); err != nil {
		t.Fatalf("build Target-only router: %v", err)
	}
	withChangedAllowlist := []tracker.SKU{
		initial[0],
		{ID: 3, Retailer: "pokemoncenter_us", ExternalID: "710-08956"},
	}
	if _, err := factory.build(withChangedAllowlist); err != nil {
		t.Fatalf("rebuild Pokemon Center router: %v", err)
	}
	if factory.pokemonCenter != pokemonCenter {
		t.Fatal("Pokemon Center adapter was rebuilt during allowlist reconciliation")
	}
}

func TestRetailerFetcherFactoryConfiguresPersistentPokemonCenterGate(t *testing.T) {
	db := &sql.DB{}
	factory := newRetailerFetcherFactory(mapLookup(nil), db)
	if _, err := factory.build([]tracker.SKU{{Retailer: "pokemoncenter_us"}}); err != nil {
		t.Fatalf("build Pokemon Center router: %v", err)
	}
	fetcher, ok := factory.pokemonCenter.(*tracker.PokemonCenterFetcher)
	if !ok {
		t.Fatalf("Pokemon Center adapter = %T", factory.pokemonCenter)
	}
	gate, ok := fetcher.RequestGate.(*tracker.RetailerRequestGate)
	if !ok || gate.DB != db {
		t.Fatalf("Pokemon Center request gate = %#v", fetcher.RequestGate)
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
		{retailer: "pokemoncenter_us", hint: "2h", want: 2 * time.Hour},
	} {
		got, err := pollInterval(test.retailer, test.hint)
		if err != nil {
			t.Fatalf("pollInterval(%q, %q): %v", test.retailer, test.hint, err)
		}
		if got != test.want {
			t.Fatalf("pollInterval(%q, %q)=%s, want %s", test.retailer, test.hint, got, test.want)
		}
	}
	for _, hint := range []string{"invalid", "1s", "29s"} {
		if _, err := pollInterval("pokemoncenter_us", hint); err == nil {
			t.Fatalf("pollInterval accepted %q", hint)
		}
	}
	if got, err := pollInterval("target", "5s"); err != nil || got != 5*time.Second {
		t.Fatalf("target 5s floor: got=%s err=%v", got, err)
	}
}

func TestConfiguredSKUsKeepsPokemonCenterWhenTargetConfigurationIsMissing(t *testing.T) {
	pokemonCenterSKU := tracker.SKU{ID: 1, Retailer: "pokemoncenter_us", ExternalID: "699-85363"}
	targetSKU := tracker.SKU{ID: 2, Retailer: "target", ExternalID: "95120834"}
	active, unavailable := configuredSKUs([]tracker.SKU{targetSKU, pokemonCenterSKU}, mapLookup(nil))
	if len(active) != 1 || active[0].ID != pokemonCenterSKU.ID {
		t.Fatalf("active SKUs = %+v", active)
	}
	if len(unavailable) != 1 || unavailable[0].ID != targetSKU.ID {
		t.Fatalf("unavailable SKUs = %+v", unavailable)
	}

	active, unavailable = configuredSKUs(
		[]tracker.SKU{targetSKU, pokemonCenterSKU},
		mapLookup(map[string]string{"TARGET_REDSKY_KEY": "test-key"}),
	)
	if len(active) != 2 || len(unavailable) != 0 {
		t.Fatalf("configured active=%+v unavailable=%+v", active, unavailable)
	}
}

func TestSKUSignatureIsOrderIndependentAndIncludesPollInterval(t *testing.T) {
	first := tracker.SKU{ID: 1, RetailerID: 10, Retailer: "pokemoncenter_us", ExternalID: "699-85363", PollInterval: 30 * time.Second}
	second := tracker.SKU{ID: 2, RetailerID: 11, Retailer: "target", ExternalID: "95120834", PollInterval: 8 * time.Second}
	if skuSignature([]tracker.SKU{first, second}) != skuSignature([]tracker.SKU{second, first}) {
		t.Fatal("SKU signature changed with input order")
	}
	changed := first
	changed.PollInterval = 45 * time.Second
	if skuSignature([]tracker.SKU{first}) == skuSignature([]tracker.SKU{changed}) {
		t.Fatal("SKU signature ignored poll interval")
	}
}
