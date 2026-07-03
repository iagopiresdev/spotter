package tracker

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/iagopiresdev/spotter/internal/proxy"
)

func testDSN(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("DATABASE_URL"); v != "" {
		return v
	}
	return "postgres:///spotter_dev?host=/tmp"
}

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	return db
}

// seedSKU inserts (or reuses) a sku_allowlist row and returns its id.
// Also registers t.Cleanup to remove the row + all dependent observations
// and events, so parallel test runs never see stale rows.
func seedSKU(t *testing.T, db *sql.DB, extID string) SKU {
	t.Helper()
	ctx := context.Background()

	var retailerID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM retailers WHERE slug = 'target'`).Scan(&retailerID); err != nil {
		t.Fatalf("retailer lookup: %v", err)
	}

	var skuID int64
	err := db.QueryRowContext(ctx, `
		INSERT INTO sku_allowlist (retailer_id, external_sku, label)
		VALUES ($1, $2, $3)
		ON CONFLICT (retailer_id, external_sku)
		DO UPDATE SET updated_at = now()
		RETURNING id
	`, retailerID, extID, "test-"+extID).Scan(&skuID)
	if err != nil {
		t.Fatalf("seed sku: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = db.ExecContext(ctx, `
			DELETE FROM event_dead_letter
			 WHERE event_id IN (SELECT id FROM event_log WHERE payload_json->>'external_sku' = $1)
		`, extID)
		_, _ = db.ExecContext(ctx, `DELETE FROM event_log WHERE payload_json->>'external_sku' = $1`, extID)
		_, _ = db.ExecContext(ctx, `DELETE FROM observations WHERE sku_id = $1`, skuID)
		_, _ = db.ExecContext(ctx, `DELETE FROM sku_allowlist WHERE id = $1`, skuID)
	})
	return SKU{
		ID:         skuID,
		RetailerID: retailerID,
		Retailer:   "target",
		ExternalID: extID,
		Label:      "test-" + extID,
	}
}

// resetSKU clears its observation + event history so tests are deterministic
// and independent of prior test runs. Dead-letter rows referencing the
// events must go first because of the FK.
func resetSKU(t *testing.T, db *sql.DB, skuID int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `DELETE FROM observations WHERE sku_id = $1`, skuID); err != nil {
		t.Fatalf("reset observations: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		DELETE FROM event_dead_letter
		 WHERE event_id IN (
		   SELECT id FROM event_log
		    WHERE payload_json->>'external_sku' = (SELECT external_sku FROM sku_allowlist WHERE id = $1)
		 )
	`, skuID); err != nil {
		t.Fatalf("reset event_dead_letter: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM event_log WHERE payload_json->>'external_sku' = (SELECT external_sku FROM sku_allowlist WHERE id = $1)`, skuID); err != nil {
		t.Fatalf("reset event_log: %v", err)
	}
}

// scriptedFetcher yields a sequence of observations, one per tick, cycling
// after exhaustion.
type scriptedFetcher struct {
	obs   []Observation
	calls atomic.Int32
}

func (s *scriptedFetcher) Fetch(_ context.Context, _ SKU, _ *proxy.Proxy) (Observation, error) {
	i := int(s.calls.Add(1)) - 1
	if len(s.obs) == 0 {
		return Observation{}, errors.New("no scripted observations")
	}
	return s.obs[i%len(s.obs)], nil
}

func TestSchedulerRecordsAndEmitsTransition(t *testing.T) {
	db := openDB(t)
	defer db.Close()

	sku := seedSKU(t, db, "test-tcin-transition")
	resetSKU(t, db, sku.ID)

	price := 26.99
	fetcher := &scriptedFetcher{obs: []Observation{
		{Status: "out_of_stock", PriceUSD: &price, Raw: []byte(`{"first":true}`)},
		{Status: "in_stock", PriceUSD: &price, Raw: []byte(`{"second":true}`)},
	}}

	sched := &Scheduler{
		DB:       db,
		Pool:     proxy.NewDirectPool(2 * time.Second),
		Fetcher:  fetcher,
		Interval: 50 * time.Millisecond,
		Jitter:   10 * time.Millisecond,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = sched.Run(ctx, []SKU{sku})

	var obsCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM observations WHERE sku_id = $1`, sku.ID).Scan(&obsCount); err != nil {
		t.Fatalf("count observations: %v", err)
	}
	if obsCount < 2 {
		t.Fatalf("expected >=2 observations, got %d", obsCount)
	}

	var eventCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE type = 'stock-transition' AND payload_json->>'external_sku' = $1`, sku.ExternalID).Scan(&eventCount); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventCount < 1 {
		t.Fatalf("expected >=1 stock-transition event, got %d", eventCount)
	}

	// The emitted event should carry from=out_of_stock, to=in_stock.
	var from, to string
	if err := db.QueryRow(`
		SELECT payload_json->>'from', payload_json->>'to'
		  FROM event_log
		 WHERE type = 'stock-transition'
		   AND payload_json->>'external_sku' = $1
		 ORDER BY id ASC
		 LIMIT 1
	`, sku.ExternalID).Scan(&from, &to); err != nil {
		t.Fatalf("read event: %v", err)
	}
	if from != "out_of_stock" || to != "in_stock" {
		t.Fatalf("wrong transition: from=%s to=%s", from, to)
	}
}

func TestSchedulerNoEventOnStable(t *testing.T) {
	db := openDB(t)
	defer db.Close()

	sku := seedSKU(t, db, "test-tcin-stable")
	resetSKU(t, db, sku.ID)

	price := 59.99
	fetcher := &scriptedFetcher{obs: []Observation{
		{Status: "out_of_stock", PriceUSD: &price, Raw: []byte(`{"first":true}`)},
		{Status: "out_of_stock", PriceUSD: &price, Raw: []byte(`{"second":true}`)},
	}}

	sched := &Scheduler{
		DB:       db,
		Pool:     proxy.NewDirectPool(2 * time.Second),
		Fetcher:  fetcher,
		Interval: 40 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = sched.Run(ctx, []SKU{sku})

	var eventCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE type = 'stock-transition' AND payload_json->>'external_sku' = $1`, sku.ExternalID).Scan(&eventCount); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventCount != 0 {
		t.Fatalf("expected 0 stock-transition events, got %d", eventCount)
	}
}

func TestSchedulerFetchFailureIsIsolated(t *testing.T) {
	db := openDB(t)
	defer db.Close()

	sku := seedSKU(t, db, "test-tcin-fail")
	resetSKU(t, db, sku.ID)

	pool := proxy.NewDirectPool(2 * time.Second)
	fetcher := failingFetcher{}
	sched := &Scheduler{
		DB:       db,
		Pool:     pool,
		Fetcher:  fetcher,
		Interval: 40 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = sched.Run(ctx, []SKU{sku})

	// No observations should be written when every fetch fails.
	var obsCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM observations WHERE sku_id = $1`, sku.ID).Scan(&obsCount); err != nil {
		t.Fatalf("count observations: %v", err)
	}
	if obsCount != 0 {
		t.Fatalf("expected 0 observations on fetch failure, got %d", obsCount)
	}

	// Pool should have picked at least once.
	report := pool.HealthReport()
	if len(report) == 0 {
		t.Fatalf("expected pool health entry")
	}
}

type failingFetcher struct{}

func (failingFetcher) Fetch(context.Context, SKU, *proxy.Proxy) (Observation, error) {
	return Observation{}, errors.New("fetch: boom")
}

func TestTransitionAndPriceHelpers(t *testing.T) {
	// unit-level sanity, no DB
	if !transitioned("out_of_stock", "in_stock") {
		t.Fatalf("expected transition")
	}
	if transitioned("in_stock", "in_stock") {
		t.Fatalf("expected no transition")
	}
	if transitioned("", "in_stock") {
		t.Fatalf("bootstrap is NOT a transition (first observation)")
	}
	if transitioned("unknown", "unknown") {
		t.Fatalf("unknown->unknown is not a transition")
	}
	if transitioned("in_stock", "unknown") {
		t.Fatalf("transition into unknown is not signal")
	}
	prev := 30.0
	next := 25.0
	if !priceChanged(&prev, &next) {
		t.Fatalf("expected price drop")
	}
	same := 30.0
	if priceChanged(&prev, &same) {
		t.Fatalf("same price is not a drop")
	}
	if priceChanged(nil, &next) {
		t.Fatalf("nil prev is not a drop")
	}
}

func TestIsBanClassification(t *testing.T) {
	// Deliberately does not hit HTTP; we care about the errors.As logic.
	if !isBan(errors.New("target: redsky returned status=403 tcin=1")) {
		t.Fatalf("expected 403 to classify as ban")
	}
	if isBan(errors.New("target: parse envelope: unexpected end of json input")) {
		t.Fatalf("parse errors should not classify as ban")
	}
	if !strings.Contains("status=418", "status=418") {
		t.Fatalf("guard sanity")
	}
}
