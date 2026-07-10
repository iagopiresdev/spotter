package tracker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/internal/proxy"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func testDSN(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("DATABASE_URL"); v != "" {
		return v
	}
	t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	return ""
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
func seedSKU(t *testing.T, db *sql.DB, extID string, retailerSlugs ...string) SKU {
	t.Helper()
	ctx := context.Background()
	retailer := "target"
	if len(retailerSlugs) > 0 {
		retailer = retailerSlugs[0]
	}

	var retailerID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM retailers WHERE slug = $1`, retailer).Scan(&retailerID); err != nil {
		t.Fatalf("retailer lookup: %v", err)
	}

	var skuID int64
	err := db.QueryRowContext(ctx, `
		INSERT INTO sku_allowlist (retailer_id, external_sku, label)
		VALUES ($1, $2, $3)
			ON CONFLICT (retailer_id, external_sku)
			DO UPDATE SET enabled = true, updated_at = now()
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
		Retailer:   retailer,
		ExternalID: extID,
		Label:      "test-" + extID,
	}
}

func TestPokemonCenterTransitionCarriesRetailer(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-pokemoncenter-transition", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	price := 59.99
	scheduler := &Scheduler{DB: db}
	if _, err := scheduler.recordObservation(context.Background(), "trace-pokemoncenter-baseline", sku, Observation{
		Status: "out_of_stock", PriceUSD: &price, Raw: []byte(`{"state":"OUT_OF_STOCK"}`),
	}, 0); err != nil {
		t.Fatalf("record baseline: %v", err)
	}
	if _, err := scheduler.recordObservation(context.Background(), "trace-pokemoncenter-transition", sku, Observation{
		Status: "in_stock", PriceUSD: &price, Raw: []byte(`{"state":"AVAILABLE"}`),
	}, 0); err != nil {
		t.Fatalf("record transition: %v", err)
	}

	var retailer, externalSKU string
	if err := db.QueryRow(`
		SELECT payload_json->>'retailer', payload_json->>'external_sku'
		  FROM event_log
		 WHERE trace_id = 'trace-pokemoncenter-transition'
	`).Scan(&retailer, &externalSKU); err != nil {
		t.Fatalf("read transition: %v", err)
	}
	if retailer != "pokemoncenter_us" || externalSKU != sku.ExternalID {
		t.Fatalf("transition retailer=%q sku=%q", retailer, externalSKU)
	}
}

func TestTransitionUsesLastKnownStatusAcrossUnknownObservation(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-transition-across-unknown", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	scheduler := &Scheduler{DB: db}
	for _, sample := range []struct {
		trace  string
		status string
	}{
		{trace: "trace-known-out", status: "out_of_stock"},
		{trace: "trace-unknown", status: "unknown"},
		{trace: "trace-known-in", status: "in_stock"},
	} {
		if _, err := scheduler.recordObservation(context.Background(), sample.trace, sku, Observation{
			Status: sample.status,
			Raw:    []byte(`{"state":"test"}`),
		}, 0); err != nil {
			t.Fatalf("record %s: %v", sample.status, err)
		}
	}

	var from, to string
	if err := db.QueryRow(`
		SELECT payload_json->>'from', payload_json->>'to'
		  FROM event_log
		 WHERE trace_id = 'trace-known-in'
	`).Scan(&from, &to); err != nil {
		t.Fatalf("read transition after unknown: %v", err)
	}
	if from != "out_of_stock" || to != "in_stock" {
		t.Fatalf("transition after unknown = %s -> %s", from, to)
	}
}

func TestSchedulerStopsTreatingDisabledSKUAsActive(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-disabled-allowlist-sku", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	scheduler := &Scheduler{DB: db}
	if _, err := scheduler.recordObservation(context.Background(), "trace-before-disable", sku, Observation{
		Status: "out_of_stock",
		Raw:    []byte(`{}`),
	}, 0); err != nil {
		t.Fatalf("record before disable: %v", err)
	}
	if err := CheckSKUActive(context.Background(), db, sku); err != nil {
		t.Fatalf("active sku rejected: %v", err)
	}
	if _, err := db.Exec(`UPDATE sku_allowlist SET enabled = false WHERE id = $1`, sku.ID); err != nil {
		t.Fatalf("disable sku: %v", err)
	}
	if err := CheckSKUActive(context.Background(), db, sku); !errors.Is(err, errSKUNotAllowlisted) {
		t.Fatalf("check disabled sku error = %v", err)
	}
	if _, err := scheduler.recordObservation(context.Background(), "trace-disabled", sku, Observation{
		Status: "in_stock",
		Raw:    []byte(`{}`),
	}, 0); !errors.Is(err, errSKUNotAllowlisted) {
		t.Fatalf("record disabled sku error = %v", err)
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
	t.Cleanup(func() { _ = db.Close() })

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
	t.Cleanup(func() { _ = db.Close() })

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
	t.Cleanup(func() { _ = db.Close() })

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

func TestRecordObservationRollsBackWhenPublishFails(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-tcin-atomic-rollback")
	resetSKU(t, db, sku.ID)
	price := 26.99
	sched := &Scheduler{DB: db}
	if _, err := sched.recordObservation(context.Background(), "trace-atomic-baseline", sku, Observation{
		Status:   "out_of_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"baseline":true}`),
	}, 0); err != nil {
		t.Fatalf("record baseline: %v", err)
	}

	publishErr := errors.New("injected publish failure")
	sched.publish = func(ctx context.Context, tx *sql.Tx, env eventbus.Envelope) (int64, error) {
		if _, err := eventbus.Publish(ctx, tx, env); err != nil {
			return 0, err
		}
		return 0, publishErr
	}
	_, err := sched.recordObservation(context.Background(), "trace-atomic-failure", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"transition":true}`),
	}, 0)
	if !errors.Is(err, publishErr) {
		t.Fatalf("record transition error = %v, want injected publish error", err)
	}

	var observations int
	if err := db.QueryRow(`SELECT COUNT(*) FROM observations WHERE sku_id = $1`, sku.ID).Scan(&observations); err != nil {
		t.Fatalf("count observations: %v", err)
	}
	if observations != 1 {
		t.Fatalf("observation committed without event: got %d rows, want 1", observations)
	}
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE trace_id = 'trace-atomic-failure'`).Scan(&events); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if events != 0 {
		t.Fatalf("event survived rolled-back observation: got %d rows", events)
	}
}

func TestRecordObservationPublishesTransitionInSameTransaction(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-tcin-atomic-success")
	resetSKU(t, db, sku.ID)
	price := 26.99
	sched := &Scheduler{DB: db}
	if _, err := sched.recordObservation(context.Background(), "trace-atomic-success-baseline", sku, Observation{
		Status:   "out_of_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"baseline":true}`),
	}, 0); err != nil {
		t.Fatalf("record baseline: %v", err)
	}

	obsID, err := sched.recordObservation(context.Background(), "trace-atomic-success", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"transition":true}`),
	}, 0)
	if err != nil {
		t.Fatalf("record transition: %v", err)
	}

	var payload []byte
	var idempotencyKey string
	if err := db.QueryRow(`
		SELECT payload_json, idempotency_key
		  FROM event_log
		 WHERE trace_id = 'trace-atomic-success'
	`).Scan(&payload, &idempotencyKey); err != nil {
		t.Fatalf("read event: %v", err)
	}
	var event struct {
		ObservationID int64  `json:"observation_id"`
		Type          string `json:"type"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatalf("decode event: %v", err)
	}
	if event.ObservationID != obsID {
		t.Fatalf("event observation_id = %d, want %d", event.ObservationID, obsID)
	}
	if event.Type != "stock-transition" {
		t.Fatalf("event type = %q, want stock-transition", event.Type)
	}
	wantKey := "tracker:stock-transition:observation:" + fmt.Sprint(obsID)
	if idempotencyKey != wantKey {
		t.Fatalf("idempotency key = %q, want %q", idempotencyKey, wantKey)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM event_log WHERE trace_id = 'trace-atomic-success'`).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if count != 1 {
		t.Fatalf("transition emitted %d events, want 1", count)
	}
}

func TestRecordObservationSerializesConcurrentTransitions(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-tcin-concurrent-transition")
	resetSKU(t, db, sku.ID)
	price := 26.99
	sched := &Scheduler{DB: db}
	if _, err := sched.recordObservation(context.Background(), "trace-concurrent-baseline", sku, Observation{
		Status:   "out_of_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"baseline":true}`),
	}, 0); err != nil {
		t.Fatalf("record baseline: %v", err)
	}

	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var publishCalls atomic.Int32
	sched.publish = func(ctx context.Context, tx *sql.Tx, env eventbus.Envelope) (int64, error) {
		switch publishCalls.Add(1) {
		case 1:
			close(firstEntered)
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-releaseFirst:
			}
		case 2:
			close(secondEntered)
		}
		return eventbus.Publish(ctx, tx, env)
	}

	errCh := make(chan error, 2)
	record := func(traceID string, raw []byte) {
		_, err := sched.recordObservation(context.Background(), traceID, sku, Observation{
			Status:   "in_stock",
			PriceUSD: &price,
			Raw:      raw,
		}, 0)
		errCh <- err
	}
	go record("trace-concurrent-first", []byte(`{"attempt":1}`))
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first transaction did not reach publisher")
	}
	go record("trace-concurrent-second", []byte(`{"attempt":2}`))

	unserialized := false
	select {
	case <-secondEntered:
		unserialized = true
	case <-time.After(300 * time.Millisecond):
	}
	close(releaseFirst)
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatalf("record concurrent transition: %v", err)
		}
	}
	if unserialized {
		t.Fatal("second transaction derived a transition before the first committed")
	}
	if calls := publishCalls.Load(); calls != 1 {
		t.Fatalf("publisher calls = %d, want 1", calls)
	}
	var count int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		  FROM event_log
		 WHERE type = 'stock-transition'
		   AND payload_json->>'external_sku' = $1
	`, sku.ExternalID).Scan(&count); err != nil {
		t.Fatalf("count transition events: %v", err)
	}
	if count != 1 {
		t.Fatalf("concurrent transition emitted %d events, want 1", count)
	}
}

func TestRecordObservationUsesInsertionOrderWhenTransactionTimestampsInvert(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-tcin-inverted-observation-time")
	resetSKU(t, db, sku.ID)
	price := 26.99
	if _, err := db.Exec(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES
		    ($1, 'out_of_stock', $2, 'older-id-newer-time', now()),
		    ($1, 'in_stock', $2, 'newer-id-older-time', now() - interval '1 hour')
	`, sku.ID, price); err != nil {
		t.Fatalf("seed inverted observation timestamps: %v", err)
	}

	sched := &Scheduler{DB: db}
	if _, err := sched.recordObservation(context.Background(), "trace-inverted-observation-time", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"latest":true}`),
	}, 0); err != nil {
		t.Fatalf("record observation: %v", err)
	}

	var eventCount int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		  FROM event_log
		 WHERE trace_id = 'trace-inverted-observation-time'
	`).Scan(&eventCount); err != nil {
		t.Fatalf("count transitions: %v", err)
	}
	if eventCount != 0 {
		t.Fatalf("transaction timestamp inversion emitted %d false transitions", eventCount)
	}
}

func TestRecordObservationPublishesAtomicPriceDrop(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	sku := seedSKU(t, db, "test-tcin-price-drop")
	resetSKU(t, db, sku.ID)
	previousPrice := 34.99
	currentPrice := 29.99
	sched := &Scheduler{DB: db}
	if _, err := sched.recordObservation(context.Background(), "trace-price-baseline", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &previousPrice,
		Raw:      []byte(`{"price":34.99}`),
	}, 0); err != nil {
		t.Fatalf("record baseline: %v", err)
	}

	obsID, err := sched.recordObservation(context.Background(), "trace-price-drop", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &currentPrice,
		Raw:      []byte(`{"price":29.99}`),
	}, 0)
	if err != nil {
		t.Fatalf("record price drop: %v", err)
	}

	var payload []byte
	var key string
	if err := db.QueryRow(`
		SELECT payload_json, idempotency_key
		  FROM event_log
		 WHERE trace_id = 'trace-price-drop'
	`).Scan(&payload, &key); err != nil {
		t.Fatalf("read price-drop event: %v", err)
	}
	var event struct {
		ObservationID int64   `json:"observation_id"`
		FromPriceUSD  float64 `json:"from_price_usd"`
		ToPriceUSD    float64 `json:"to_price_usd"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatalf("decode price-drop event: %v", err)
	}
	if event.ObservationID != obsID || event.FromPriceUSD != previousPrice || event.ToPriceUSD != currentPrice {
		t.Fatalf("price-drop payload = %+v, want observation=%d from=%.2f to=%.2f", event, obsID, previousPrice, currentPrice)
	}
	wantKey := "tracker:price-drop:observation:" + fmt.Sprint(obsID)
	if key != wantKey {
		t.Fatalf("idempotency key = %q, want %q", key, wantKey)
	}
}

type recordingPool struct {
	results []proxy.Result
}

func (p *recordingPool) Pick(context.Context, string) (*proxy.Proxy, error) {
	return &proxy.Proxy{
		ID: 7,
		Release: func(result proxy.Result) {
			p.results = append(p.results, result)
		},
	}, nil
}

func (*recordingPool) HealthReport() []proxy.ZoneHealth { return nil }
func (*recordingPool) Close() error                     { return nil }

type partialErrorPool struct {
	results []proxy.Result
}

func (p *partialErrorPool) Pick(context.Context, string) (*proxy.Proxy, error) {
	return &proxy.Proxy{Release: func(result proxy.Result) {
		p.results = append(p.results, result)
	}}, errors.New("reservation failed after allocation")
}

func (*partialErrorPool) HealthReport() []proxy.ZoneHealth { return nil }
func (*partialErrorPool) Close() error                     { return nil }

func TestSchedulerReleasesPartialReservationOnPickError(t *testing.T) {
	pool := &partialErrorPool{}
	sched := &Scheduler{Pool: pool, Fetcher: staticFetcher{}}
	sched.tick(context.Background(), SKU{ID: 1, Retailer: "target"}, slog.Default())
	if len(pool.results) != 1 || pool.results[0] != (proxy.Result{}) {
		t.Fatalf("release results = %+v, want one neutral result", pool.results)
	}
}

type statusFailingFetcher struct{}

func (statusFailingFetcher) Fetch(context.Context, SKU, *proxy.Proxy) (Observation, error) {
	return Observation{}, statusTestError{status: 429}
}

type statusTestError struct{ status int }

func (e statusTestError) Error() string   { return "typed status failure" }
func (e statusTestError) StatusCode() int { return e.status }

type banSignalTestError struct{}

func (banSignalTestError) Error() string   { return "challenge response" }
func (banSignalTestError) BanSignal() bool { return true }

func TestSchedulerReleasesProxyExactlyOnce(t *testing.T) {
	pool := &recordingPool{}
	sched := &Scheduler{Pool: pool, Fetcher: statusFailingFetcher{}}
	sched.tick(context.Background(), SKU{ID: 1, Retailer: "target"}, slog.Default())

	if len(pool.results) != 1 {
		t.Fatalf("release calls = %d, want 1", len(pool.results))
	}
	want := proxy.Result{Ban: true, Status: 429}
	if pool.results[0] != want {
		t.Fatalf("release result = %+v, want %+v", pool.results[0], want)
	}
}

type staticFetcher struct {
	observation Observation
	panicValue  any
}

func (f staticFetcher) Fetch(context.Context, SKU, *proxy.Proxy) (Observation, error) {
	if f.panicValue != nil {
		panic(f.panicValue)
	}
	return f.observation, nil
}

func TestFetchAndReleaseReportsSuccess(t *testing.T) {
	var results []proxy.Result
	reservation := &proxy.Proxy{Release: func(result proxy.Result) {
		results = append(results, result)
	}}
	observation := Observation{Status: "in_stock"}
	got, err := fetchAndRelease(context.Background(), staticFetcher{observation: observation}, SKU{}, reservation)
	if err != nil {
		t.Fatalf("fetchAndRelease: %v", err)
	}
	if got.Status != observation.Status {
		t.Fatalf("observation status = %q, want %q", got.Status, observation.Status)
	}
	if len(results) != 1 || results[0] != (proxy.Result{Success: true}) {
		t.Fatalf("release results = %+v, want one success", results)
	}
}

func TestFetchAndReleaseReleasesOnPanic(t *testing.T) {
	var results []proxy.Result
	reservation := &proxy.Proxy{Release: func(result proxy.Result) {
		results = append(results, result)
	}}
	panicValue := "fetcher panic"
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = fetchAndRelease(context.Background(), staticFetcher{panicValue: panicValue}, SKU{}, reservation)
	}()
	if recovered != panicValue {
		t.Fatalf("recovered panic = %v, want %q", recovered, panicValue)
	}
	if len(results) != 1 || results[0] != (proxy.Result{}) {
		t.Fatalf("release results = %+v, want one neutral result", results)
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

func TestBackoffDurationDoublesAndCaps(t *testing.T) {
	base := 30 * time.Second
	maximum := 15 * time.Minute
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{failures: 0, want: base},
		{failures: 1, want: time.Minute},
		{failures: 2, want: 2 * time.Minute},
		{failures: 10, want: maximum},
	}
	for _, test := range tests {
		if got := backoffDuration(base, test.failures, maximum); got != test.want {
			t.Fatalf("backoffDuration(%d)=%s, want %s", test.failures, got, test.want)
		}
	}
}

func TestIsBanClassification(t *testing.T) {
	// Deliberately does not hit HTTP; we care about the errors.As logic.
	if !isBan(statusTestError{status: 403}) {
		t.Fatalf("expected 403 to classify as ban")
	}
	if !isBan(banSignalTestError{}) {
		t.Fatalf("expected explicit challenge signal to classify as ban")
	}
	if isBan(errors.New("target: parse envelope: unexpected end of json input")) {
		t.Fatalf("parse errors should not classify as ban")
	}
	if isBan(errors.New("upstream body contains status=429 but no typed status")) {
		t.Fatalf("untyped text should not classify as ban")
	}
}
