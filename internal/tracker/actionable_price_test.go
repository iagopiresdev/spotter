package tracker

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

func TestRecordObservationPublishesPriceAvailableAfterUnknownPrice(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-price-available")
	resetSKU(t, db, sku.ID)
	scheduler := &Scheduler{DB: db}

	if _, err := scheduler.recordObservation(context.Background(), "trace-price-missing", sku, Observation{
		Status: "in_stock",
		Raw:    []byte(`{"price":null}`),
	}, 0); err != nil {
		t.Fatalf("record missing price: %v", err)
	}
	price := 29.99
	observationID, err := scheduler.recordObservation(context.Background(), "trace-price-available", sku, Observation{
		Status:   "in_stock",
		PriceUSD: &price,
		Raw:      []byte(`{"price":29.99}`),
	}, 0)
	if err != nil {
		t.Fatalf("record available price: %v", err)
	}

	var eventType string
	var payload []byte
	var key string
	if err := db.QueryRow(`
		SELECT type, payload_json, idempotency_key
		  FROM event_log
		 WHERE trace_id = 'trace-price-available'
	`).Scan(&eventType, &payload, &key); err != nil {
		t.Fatalf("read price-available event: %v", err)
	}
	var event struct {
		PriceUSD      float64 `json:"price_usd"`
		ObservationID int64   `json:"observation_id"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatalf("decode price-available event: %v", err)
	}
	if eventType != "price-available" || event.PriceUSD != price || event.ObservationID != observationID {
		t.Fatalf("price-available payload = type=%q event=%+v", eventType, event)
	}
	wantKey := "tracker:price-available:observation:" + fmt.Sprint(observationID)
	if key != wantKey {
		t.Fatalf("idempotency key = %q, want %q", key, wantKey)
	}
}

func TestMissingPriceDoesNotEraseDropBaseline(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })
	sku := seedSKU(t, db, "test-price-baseline-survives")
	resetSKU(t, db, sku.ID)
	scheduler := &Scheduler{DB: db}
	baseline := 34.99
	if _, err := scheduler.recordObservation(context.Background(), "trace-price-known", sku, Observation{
		Status: "preorder", PriceUSD: &baseline, Raw: []byte(`{"price":34.99}`),
	}, 0); err != nil {
		t.Fatalf("record known price: %v", err)
	}
	if _, err := scheduler.recordObservation(context.Background(), "trace-price-temporarily-missing", sku, Observation{
		Status: "preorder", Raw: []byte(`{"price":null}`),
	}, 0); err != nil {
		t.Fatalf("record missing price: %v", err)
	}
	dropped := 29.99
	if _, err := scheduler.recordObservation(context.Background(), "trace-price-after-gap", sku, Observation{
		Status: "preorder", PriceUSD: &dropped, Raw: []byte(`{"price":29.99}`),
	}, 0); err != nil {
		t.Fatalf("record price after gap: %v", err)
	}

	var eventType string
	var fromPrice, toPrice float64
	if err := db.QueryRow(`
		SELECT type,
		       (payload_json->>'from_price_usd')::numeric,
		       (payload_json->>'to_price_usd')::numeric
		  FROM event_log
		 WHERE trace_id = 'trace-price-after-gap'
	`).Scan(&eventType, &fromPrice, &toPrice); err != nil {
		t.Fatalf("read price event: %v", err)
	}
	if eventType != "price-drop" || fromPrice != baseline || toPrice != dropped {
		t.Fatalf("event = %q %.2f -> %.2f, want price-drop %.2f -> %.2f", eventType, fromPrice, toPrice, baseline, dropped)
	}
}

func TestInvalidRetailerPricePersistsAsUnknownWithoutDarkeningMonitor(t *testing.T) {
	db := openDB(t)
	sku := seedSKU(t, db, "INVALID-PRICE", "target")
	resetSKU(t, db, sku.ID)
	invalidPrice := -1.0
	scheduler := &Scheduler{DB: db}
	observationID, err := scheduler.recordObservation(context.Background(), "trace-invalid-price", sku, Observation{
		Status: "in_stock", PriceUSD: &invalidPrice, Raw: []byte(`{"price":-1}`),
	}, 0)
	if err != nil {
		t.Fatalf("record invalid price observation: %v", err)
	}

	var observedPrice, baselinePrice sql.NullFloat64
	var health string
	if err := db.QueryRow(`
		SELECT observation.price_usd, state.health, state.last_known_price_usd
		  FROM observations AS observation
		  JOIN monitor_state AS state ON state.sku_id = observation.sku_id
		 WHERE observation.id = $1
	`, observationID).Scan(&observedPrice, &health, &baselinePrice); err != nil {
		t.Fatalf("read normalized observation: %v", err)
	}
	if observedPrice.Valid || baselinePrice.Valid || health != "healthy" {
		t.Fatalf("normalized state = observed %v, baseline %v, health %q", observedPrice, baselinePrice, health)
	}
}
