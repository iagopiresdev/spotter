package tracker

import (
	"context"
	"testing"
)

func TestHistoricalTransitionStateIgnoresMalformedObservations(t *testing.T) {
	db := openDB(t)
	sku := seedSKU(t, db, "HISTORICAL-STATE", "pokemoncenter_us")
	resetSKU(t, db, sku.ID)
	if _, err := db.Exec(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash)
		VALUES
		    ($1, 'out_of_stock', 30.00, 'valid-history'),
		    ($1, 'invalid_status', -5.00, 'invalid-history')
	`, sku.ID); err != nil {
		t.Fatalf("insert historical observations: %v", err)
	}

	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	state, err := loadHistoricalTransitionState(context.Background(), tx, sku.ID)
	if err != nil {
		t.Fatalf("load historical transition state: %v", err)
	}
	if state.status != "out_of_stock" || state.lastKnownPriceUSD == nil || *state.lastKnownPriceUSD != 30 {
		t.Fatalf("historical transition state = %+v", state)
	}
}
