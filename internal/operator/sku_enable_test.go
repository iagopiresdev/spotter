package operator

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"
)

type monitorLifecycleSnapshot struct {
	Health              string
	LastAttemptAt       sql.NullTime
	LastSuccessAt       sql.NullTime
	LastObservationID   sql.NullInt64
	LastFailureCode     sql.NullString
	ConsecutiveFailures int
	NextPollAt          sql.NullTime
	LastTraceID         sql.NullString
	LastKnownPriceUSD   sql.NullFloat64
	LastKnownStatus     sql.NullString
	UpdatedAt           time.Time
}

func TestReenablingSKUResetsMonitorLifecycle(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store := &Store{DB: db, Actor: "test-operator"}
	externalSKU := "OPERATOR-TEST-REENABLE"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Re-enable lifecycle test",
		PriceCeilingUSD: 29.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	seeded := seedMonitorLifecycle(t, db, record.ID, "degraded", "reenable-reset")

	if _, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, false); err != nil {
		t.Fatalf("disable SKU: %v", err)
	}
	if _, err := db.Exec(`UPDATE sku_allowlist SET auto_checkout = true WHERE id = $1`, record.ID); err != nil {
		t.Fatalf("seed checkout flag: %v", err)
	}

	enabled, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, true)
	if err != nil {
		t.Fatalf("re-enable SKU: %v", err)
	}
	if !enabled.Enabled || enabled.Health != "pending" {
		t.Fatalf("re-enabled SKU = %+v", enabled)
	}
	if enabled.LastAttemptAt != nil || enabled.LastSuccessAt != nil ||
		enabled.MonitorObservationID != nil || enabled.LastFailureCode != nil ||
		enabled.ConsecutiveFailures != 0 || enabled.NextPollAt != nil ||
		enabled.LastTraceID != nil {
		t.Fatalf("re-enabled SKU retained monitor lifecycle = %+v", enabled)
	}

	after := readMonitorLifecycle(t, db, record.ID)
	if after.Health != "pending" || after.LastAttemptAt.Valid || after.LastSuccessAt.Valid ||
		after.LastObservationID.Valid || after.LastFailureCode.Valid ||
		after.ConsecutiveFailures != 0 || after.NextPollAt.Valid ||
		after.LastTraceID.Valid || after.LastKnownPriceUSD.Valid || after.LastKnownStatus.Valid {
		t.Fatalf("monitor lifecycle was not reset: %+v", after)
	}
	if !after.UpdatedAt.After(seeded.UpdatedAt) {
		t.Fatalf("monitor updated_at = %s, want after %s", after.UpdatedAt, seeded.UpdatedAt)
	}
	assertAutoCheckoutDisabled(t, db, record.ID)
}

func TestIdempotentSKUEnablePreservesHealthyMonitorLifecycle(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store := &Store{DB: db, Actor: "test-operator"}
	externalSKU := "OPERATOR-TEST-IDEMPOTENT-ENABLE"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Idempotent enable lifecycle test",
		PriceCeilingUSD: 39.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	before := seedMonitorLifecycle(t, db, record.ID, "healthy", "idempotent-enable")
	if _, err := db.Exec(`UPDATE sku_allowlist SET auto_checkout = true WHERE id = $1`, record.ID); err != nil {
		t.Fatalf("seed checkout flag: %v", err)
	}

	enabled, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, true)
	if err != nil {
		t.Fatalf("enable already-enabled SKU: %v", err)
	}
	if !enabled.Enabled || enabled.Health != "healthy" {
		t.Fatalf("idempotently enabled SKU = %+v", enabled)
	}
	after := readMonitorLifecycle(t, db, record.ID)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("idempotent enable changed monitor lifecycle:\nbefore: %+v\nafter:  %+v", before, after)
	}
	assertAutoCheckoutDisabled(t, db, record.ID)
}

func TestAddSKUReenableResetsMonitorLifecycle(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store := &Store{DB: db, Actor: "test-operator"}
	externalSKU := "OPERATOR-TEST-UPSERT-REENABLE"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Upsert re-enable lifecycle test",
		PriceCeilingUSD: 49.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	seedMonitorLifecycle(t, db, record.ID, "degraded", "upsert-reenable-reset")
	if _, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, false); err != nil {
		t.Fatalf("disable SKU: %v", err)
	}

	updated, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        record.Retailer,
		ExternalSKU:     record.ExternalSKU,
		Label:           "Updated upsert label",
		PriceCeilingUSD: 44.99,
	})
	if err != nil {
		t.Fatalf("upsert disabled SKU: %v", err)
	}
	if !updated.Enabled || updated.Health != "pending" || updated.Label != "Updated upsert label" {
		t.Fatalf("upserted SKU = %+v", updated)
	}
	after := readMonitorLifecycle(t, db, record.ID)
	if after.Health != "pending" || after.LastAttemptAt.Valid || after.LastSuccessAt.Valid ||
		after.LastObservationID.Valid || after.LastFailureCode.Valid ||
		after.ConsecutiveFailures != 0 || after.NextPollAt.Valid ||
		after.LastTraceID.Valid || after.LastKnownPriceUSD.Valid || after.LastKnownStatus.Valid {
		t.Fatalf("upsert re-enable did not reset monitor lifecycle: %+v", after)
	}
	assertAutoCheckoutDisabled(t, db, record.ID)
}

func TestAddSKUUpsertPreservesHealthyMonitorLifecycle(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store := &Store{DB: db, Actor: "test-operator"}
	externalSKU := "OPERATOR-TEST-IDEMPOTENT-UPSERT"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Idempotent upsert lifecycle test",
		PriceCeilingUSD: 59.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	before := seedMonitorLifecycle(t, db, record.ID, "healthy", "idempotent-upsert")
	if _, err := db.Exec(`UPDATE sku_allowlist SET auto_checkout = true WHERE id = $1`, record.ID); err != nil {
		t.Fatalf("seed checkout flag: %v", err)
	}

	updated, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        record.Retailer,
		ExternalSKU:     record.ExternalSKU,
		Label:           "Updated idempotent upsert label",
		PriceCeilingUSD: 54.99,
	})
	if err != nil {
		t.Fatalf("upsert enabled SKU: %v", err)
	}
	if !updated.Enabled || updated.Health != "healthy" || updated.Label != "Updated idempotent upsert label" {
		t.Fatalf("upserted SKU = %+v", updated)
	}
	after := readMonitorLifecycle(t, db, record.ID)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("idempotent upsert changed monitor lifecycle:\nbefore: %+v\nafter:  %+v", before, after)
	}
	assertAutoCheckoutDisabled(t, db, record.ID)
}

func seedMonitorLifecycle(t *testing.T, db *sql.DB, skuID int64, health, rawHash string) monitorLifecycleSnapshot {
	t.Helper()
	observedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'in_stock', 24.99, $2, $3)
		RETURNING id
	`, skuID, rawHash, observedAt).Scan(&observationID); err != nil {
		t.Fatalf("insert observation: %v", err)
	}

	var failureCode any
	failures := 0
	if health == "degraded" {
		failureCode = "retailer_403"
		failures = 3
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, last_failure_code, consecutive_failures,
		    next_poll_at, last_trace_id, last_known_price_usd,
		    last_known_status, updated_at
		)
		VALUES ($1, $2, $3, $3, $4, $5, $6, $7, $8, 24.99, 'in_stock', $3)
	`, skuID, health, observedAt, observationID, failureCode, failures,
		observedAt.Add(time.Minute), "operator-lifecycle-trace"); err != nil {
		t.Fatalf("insert monitor state: %v", err)
	}
	return readMonitorLifecycle(t, db, skuID)
}

func readMonitorLifecycle(t *testing.T, db *sql.DB, skuID int64) monitorLifecycleSnapshot {
	t.Helper()
	var state monitorLifecycleSnapshot
	if err := db.QueryRow(`
		SELECT health, last_attempt_at, last_success_at, last_observation_id,
		       last_failure_code, consecutive_failures, next_poll_at,
		       last_trace_id, last_known_price_usd, last_known_status, updated_at
		  FROM monitor_state
		 WHERE sku_id = $1
	`, skuID).Scan(
		&state.Health,
		&state.LastAttemptAt,
		&state.LastSuccessAt,
		&state.LastObservationID,
		&state.LastFailureCode,
		&state.ConsecutiveFailures,
		&state.NextPollAt,
		&state.LastTraceID,
		&state.LastKnownPriceUSD,
		&state.LastKnownStatus,
		&state.UpdatedAt,
	); err != nil {
		t.Fatalf("read monitor state: %v", err)
	}
	return state
}

func assertAutoCheckoutDisabled(t *testing.T, db *sql.DB, skuID int64) {
	t.Helper()
	var autoCheckout bool
	if err := db.QueryRow(`SELECT auto_checkout FROM sku_allowlist WHERE id = $1`, skuID).Scan(&autoCheckout); err != nil {
		t.Fatalf("read checkout flag: %v", err)
	}
	if autoCheckout {
		t.Fatal("SKU enable left auto_checkout set")
	}
}
