package tracker

import (
	"context"
	"fmt"
	"testing"

	"github.com/iagopiresdev/spotter/internal/operator"
)

func TestOperatorReenableBootstrapsWhenHistoricalStateHasNoMonitorRow(t *testing.T) {
	db := openDB(t)
	sku := seedSKU(t, db, "REENABLE-BOOTSTRAP", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	t.Cleanup(func() {
		_, _ = db.Exec(`
			DELETE FROM audit_log
			 WHERE subject_type = 'sku_allowlist'
			   AND subject_id = $1
		`, fmt.Sprint(sku.ID))
	})

	price := 29.99
	if _, err := db.Exec(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash)
		VALUES ($1, 'in_stock', $2, 'historical-without-monitor-state')
	`, sku.ID, price); err != nil {
		t.Fatalf("insert historical observation: %v", err)
	}
	store := &operator.Store{DB: db, Actor: "tracker-reenable-test"}
	if _, err := store.SetSKUEnabled(context.Background(), sku.Retailer, sku.ExternalID, false); err != nil {
		t.Fatalf("disable SKU: %v", err)
	}
	if _, err := store.SetSKUEnabled(context.Background(), sku.Retailer, sku.ExternalID, true); err != nil {
		t.Fatalf("re-enable SKU: %v", err)
	}
	scheduler := &Scheduler{DB: db}
	if _, err := scheduler.recordObservation(context.Background(), "trace-after-reenable", sku, Observation{
		Status: "in_stock", PriceUSD: &price, Raw: []byte(`{"state":"AVAILABLE"}`),
	}, 0); err != nil {
		t.Fatalf("record post-enable observation: %v", err)
	}

	var eventType, from, to string
	if err := db.QueryRow(`
		SELECT type, payload_json->>'from', payload_json->>'to'
		  FROM event_log
		 WHERE trace_id = 'trace-after-reenable'
	`).Scan(&eventType, &from, &to); err != nil {
		t.Fatalf("read post-enable event: %v", err)
	}
	if eventType != "stock-transition" || from != "unknown" || to != "in_stock" {
		t.Fatalf("post-enable event = %q %s -> %s", eventType, from, to)
	}
}
