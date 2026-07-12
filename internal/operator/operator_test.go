package operator

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		t.Fatalf("ping database: %v", err)
	}
	return db
}

func TestSKULifecycleIsAuditedAndKeepsCheckoutDisabled(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store := &Store{DB: db, Actor: "test-operator"}
	externalSKU := "OPERATOR-TEST-100"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Operator test product",
		PriceCeilingUSD: 59.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	if !record.Enabled || record.PriceCeilingUSD == nil || *record.PriceCeilingUSD != 59.99 {
		t.Fatalf("added record = %+v", record)
	}
	var autoCheckout bool
	if err := db.QueryRow(`SELECT auto_checkout FROM sku_allowlist WHERE id = $1`, record.ID).Scan(&autoCheckout); err != nil {
		t.Fatalf("read purchase flag: %v", err)
	}
	if autoCheckout {
		t.Fatal("operator SKU command enabled checkout")
	}

	disabled, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, false)
	if err != nil {
		t.Fatalf("disable SKU: %v", err)
	}
	if disabled.Enabled {
		t.Fatal("SKU remained enabled")
	}
	enabled, err := store.SetSKUEnabled(ctx, record.Retailer, record.ExternalSKU, true)
	if err != nil {
		t.Fatalf("enable SKU: %v", err)
	}
	if !enabled.Enabled {
		t.Fatal("SKU remained disabled")
	}

	var auditCount int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		  FROM audit_log
		 WHERE subject_type = 'sku_allowlist'
		   AND subject_id = $1
		   AND actor = 'test-operator'
		   AND action IN ('sku.upsert', 'sku.disable', 'sku.enable')
	`, fmt.Sprint(record.ID)).Scan(&auditCount); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if auditCount != 3 {
		t.Fatalf("audit rows = %d, want 3", auditCount)
	}
}

func TestHandoffAndStatusUsePersistedHealthAndPriceCeiling(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	store := &Store{DB: db, Actor: "test-operator", Now: func() time.Time { return now }}
	externalSKU := "OPERATOR-TEST-200"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Ready handoff product",
		PriceCeilingUSD: 49.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	price := 44.99
	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'in_stock', $2, 'operator-test-hash', $3)
		RETURNING id
	`, record.ID, price, now).Scan(&observationID); err != nil {
		t.Fatalf("insert observation: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, consecutive_failures, last_trace_id
		)
		VALUES ($1, 'healthy', $2, $2, $3, 0, 'operator-test-trace')
	`, record.ID, now, observationID); err != nil {
		t.Fatalf("insert monitor state: %v", err)
	}

	handoff, err := store.BuildHandoff(ctx, record.Retailer, record.ExternalSKU)
	if err != nil {
		t.Fatalf("BuildHandoff: %v", err)
	}
	if !handoff.Ready || handoff.Reason != "ready" {
		t.Fatalf("handoff = %+v", handoff)
	}
	if handoff.ProductURL != "https://www.pokemoncenter.com/product/OPERATOR-TEST-200/" {
		t.Fatalf("ready handoff product URL = %q", handoff.ProductURL)
	}

	report, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	found := false
	for _, sku := range report.SKUs {
		if sku.ID != record.ID {
			continue
		}
		found = true
		if sku.Health != "healthy" || sku.Stale || sku.LastPriceUSD == nil || *sku.LastPriceUSD != price {
			t.Fatalf("status SKU = %+v", sku)
		}
	}
	if !found {
		t.Fatal("status omitted operator SKU")
	}

	var highPriceObservationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'in_stock', 69.99, 'operator-test-high-price', $2)
		RETURNING id
	`, record.ID, now.Add(time.Second)).Scan(&highPriceObservationID); err != nil {
		t.Fatalf("insert high-price observation: %v", err)
	}
	if _, err := db.Exec(`
		UPDATE monitor_state
		   SET last_observation_id = $2,
		       last_attempt_at = $3,
		       last_success_at = $3
		 WHERE sku_id = $1
	`, record.ID, highPriceObservationID, now.Add(time.Second)); err != nil {
		t.Fatalf("certify high-price observation: %v", err)
	}
	handoff, err = store.BuildHandoff(ctx, record.Retailer, record.ExternalSKU)
	if err != nil {
		t.Fatalf("BuildHandoff above ceiling: %v", err)
	}
	if handoff.Ready || handoff.Reason != "price_above_ceiling" {
		t.Fatalf("above-ceiling handoff = %+v", handoff)
	}
	assertBlockedHandoffHasNoURL(t, handoff)

	var uncertifiedObservationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'in_stock', 39.99, 'operator-test-uncertified', $2)
		RETURNING id
	`, record.ID, now.Add(2*time.Second)).Scan(&uncertifiedObservationID); err != nil {
		t.Fatalf("insert uncertified observation: %v", err)
	}
	handoff, err = store.BuildHandoff(ctx, record.Retailer, record.ExternalSKU)
	if err != nil {
		t.Fatalf("BuildHandoff uncertified: %v", err)
	}
	if handoff.Ready || handoff.Reason != "monitor_observation_stale" {
		t.Fatalf("uncertified handoff = %+v", handoff)
	}
	assertBlockedHandoffHasNoURL(t, handoff)
	report, err = store.Status(ctx)
	if err != nil {
		t.Fatalf("Status uncertified: %v", err)
	}
	if report.DegradedSKUs == 0 {
		t.Fatalf("uncertified observation did not degrade status: %+v", report)
	}
	found = false
	for _, statusSKU := range report.SKUs {
		if statusSKU.ID == record.ID {
			found = true
			if statusSKU.ObservationCertified {
				t.Fatalf("uncertified observation reported as certified: %+v", statusSKU)
			}
		}
	}
	if !found {
		t.Fatal("status omitted SKU with uncertified observation")
	}

	if _, err := db.Exec(`
		UPDATE monitor_state
		   SET health = 'degraded',
		       last_failure_code = 'retailer_403',
		       consecutive_failures = 1
		 WHERE sku_id = $1
	`, record.ID); err != nil {
		t.Fatalf("degrade monitor: %v", err)
	}
	handoff, err = store.BuildHandoff(ctx, record.Retailer, record.ExternalSKU)
	if err != nil {
		t.Fatalf("BuildHandoff degraded: %v", err)
	}
	if handoff.Ready || handoff.Reason != "monitor_degraded" {
		t.Fatalf("degraded handoff = %+v", handoff)
	}
	assertBlockedHandoffHasNoURL(t, handoff)

	staleAt := now.Add(-3 * time.Minute)
	if _, err := db.Exec(`
		UPDATE monitor_state
		   SET health = 'healthy',
		       last_attempt_at = $2,
		       last_success_at = $2,
		       last_failure_code = NULL,
		       consecutive_failures = 0,
		       next_poll_at = NULL,
		       last_observation_id = $3
		 WHERE sku_id = $1
	`, record.ID, staleAt, uncertifiedObservationID); err != nil {
		t.Fatalf("make monitor stale: %v", err)
	}
	handoff, err = store.BuildHandoff(ctx, record.Retailer, record.ExternalSKU)
	if err != nil {
		t.Fatalf("BuildHandoff stale: %v", err)
	}
	if handoff.Ready || handoff.Reason != "observation_stale" {
		t.Fatalf("stale handoff = %+v", handoff)
	}
	assertBlockedHandoffHasNoURL(t, handoff)
}

func assertBlockedHandoffHasNoURL(t *testing.T, handoff Handoff) {
	t.Helper()
	if handoff.ProductURL != "" {
		t.Fatalf("blocked handoff exposed product URL %q", handoff.ProductURL)
	}
}

func TestAddSKURejectsUnsupportedOrUnboundedInput(t *testing.T) {
	store := &Store{}
	for name, input := range map[string]AddSKUInput{
		"unsupported retailer": {Retailer: "example", ExternalSKU: "ABC", Label: "x", PriceCeilingUSD: 1},
		"invalid target sku":   {Retailer: "target", ExternalSKU: "ABC", Label: "x", PriceCeilingUSD: 1},
		"missing price ceiling": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "x",
		},
		"sub-cent price ceiling": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "x", PriceCeilingUSD: 0.001,
		},
		"fractional-cent price ceiling": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "x", PriceCeilingUSD: 1.001,
		},
		"non-finite price ceiling": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "x", PriceCeilingUSD: math.NaN(),
		},
		"multiline label": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "line one\nline two", PriceCeilingUSD: 1,
		},
		"terminal control label": {
			Retailer: "pokemoncenter_us", ExternalSKU: "ABC", Label: "unsafe\x1b[31m", PriceCeilingUSD: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := store.AddSKU(context.Background(), input); err == nil {
				t.Fatal("invalid input was accepted")
			}
		})
	}
}

func TestInvalidPersistedProductReferenceDoesNotBreakOperatorRecovery(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	const externalSKU = "invalid/sku"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)

	if _, err := db.Exec(`
		INSERT INTO sku_allowlist (
		    retailer_id, external_sku, label, enabled, auto_checkout,
		    price_ceiling_usd
		)
		SELECT id, $1, 'Invalid persisted product', true, false, 19.99
		  FROM retailers
		 WHERE slug = 'pokemoncenter_us'
	`, externalSKU); err != nil {
		t.Fatalf("insert invalid persisted SKU: %v", err)
	}

	store := &Store{DB: db}
	records, err := store.ListSKUs(context.Background(), "pokemoncenter_us")
	if err != nil {
		t.Fatalf("ListSKUs: %v", err)
	}
	if len(records) != 1 || records[0].ExternalSKU != externalSKU {
		t.Fatalf("invalid persisted record was not visible for recovery: %+v", records)
	}
	disabled, err := store.SetSKUEnabled(context.Background(), "pokemoncenter_us", externalSKU, false)
	if err != nil {
		t.Fatalf("disable invalid persisted record: %v", err)
	}
	if disabled.Enabled {
		t.Fatalf("invalid persisted record remained enabled: %+v", disabled)
	}
}

func TestActorIsControlFreeAndUTF8Safe(t *testing.T) {
	store := &Store{Actor: strings.Repeat("é", 81) + "\nignored"}
	actor := store.actor()
	if !utf8.ValidString(actor) {
		t.Fatalf("actor is invalid UTF-8: %q", actor)
	}
	if utf8.RuneCountInString(actor) != 80 || strings.IndexFunc(actor, unicode.IsControl) >= 0 {
		t.Fatalf("actor was not safely bounded: %q", actor)
	}
	if actor := (&Store{Actor: "\n\t"}).actor(); actor != "operator" {
		t.Fatalf("control-only actor = %q", actor)
	}
}

func TestConsumersDegradeOnlyForActiveFailuresOrRecentDeadLetters(t *testing.T) {
	if consumersDegraded([]ConsumerStatus{{DeadLetters: 2}}) {
		t.Fatal("historical dead letters permanently degraded status")
	}
	if !consumersDegraded([]ConsumerStatus{{DeadLetters: 1, RecentDeadLetter: true}}) {
		t.Fatal("recent dead letter did not degrade status")
	}
	if !consumersDegraded([]ConsumerStatus{{FailureCount: 1}}) {
		t.Fatal("active delivery failure did not degrade status")
	}
}

func TestStatusRequiresFreshAlertConsumerHeartbeat(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	lockProcessHealthTests(t, db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	seedFreshProcessRuns(t, db, now)
	t.Cleanup(func() { clearOperatorProcessRuns(t, db) })
	consumerName := fmt.Sprintf("test.alert-status.%d", now.UnixNano())
	externalSKU := "OPERATOR-TEST-300"
	cleanupOperatorSKU(t, db, "pokemoncenter_us", externalSKU)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, consumerName)
	})
	store := &Store{
		DB:                   db,
		Now:                  func() time.Time { return now },
		requiredConsumerName: consumerName,
	}
	record, err := store.AddSKU(ctx, AddSKUInput{
		Retailer:        "pokemoncenter_us",
		ExternalSKU:     externalSKU,
		Label:           "Consumer status product",
		PriceCeilingUSD: 19.99,
	})
	if err != nil {
		t.Fatalf("AddSKU: %v", err)
	}
	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash, ts)
		VALUES ($1, 'out_of_stock', 19.99, 'operator-consumer-status', $2)
		RETURNING id
	`, record.ID, now).Scan(&observationID); err != nil {
		t.Fatalf("insert observation: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, consecutive_failures, last_trace_id
		)
		VALUES ($1, 'healthy', $2, $2, $3, 0, 'operator-consumer-status')
	`, record.ID, now, observationID); err != nil {
		t.Fatalf("insert monitor state: %v", err)
	}

	report, err := store.Status(ctx)
	if err != nil {
		t.Fatalf("Status missing relay: %v", err)
	}
	if report.Status != "degraded" || !findConsumer(t, report.Consumers, consumerName).Missing {
		t.Fatalf("missing relay status = %+v", report)
	}

	if _, err := db.Exec(`
		INSERT INTO consumer_offsets (
		    consumer_name, last_event_id, last_event_id_fence, updated_at
		)
		VALUES ($1, $2, $2, $3)
	`, consumerName, report.EventHeadID, now); err != nil {
		t.Fatalf("insert consumer heartbeat: %v", err)
	}
	report, err = store.Status(ctx)
	if err != nil {
		t.Fatalf("Status fresh relay: %v", err)
	}
	if report.Status != "healthy" {
		t.Fatalf("fresh relay status = %+v", report)
	}

	if _, err := db.Exec(`
		UPDATE consumer_offsets
		   SET updated_at = $2
		 WHERE consumer_name = $1
	`, consumerName, now.Add(-2*time.Minute)); err != nil {
		t.Fatalf("age consumer heartbeat: %v", err)
	}
	report, err = store.Status(ctx)
	if err != nil {
		t.Fatalf("Status stale relay: %v", err)
	}
	if report.Status != "degraded" || !findConsumer(t, report.Consumers, consumerName).Stale {
		t.Fatalf("stale relay status = %+v", report)
	}
}

func findConsumer(t *testing.T, consumers []ConsumerStatus, name string) ConsumerStatus {
	t.Helper()
	for _, consumer := range consumers {
		if consumer.Name == name {
			return consumer
		}
	}
	t.Fatalf("consumer %q not found in %+v", name, consumers)
	return ConsumerStatus{}
}

func cleanupOperatorSKU(t *testing.T, db *sql.DB, retailer, externalSKU string) {
	t.Helper()
	cleanup := func() {
		_, _ = db.Exec(`
			DELETE FROM audit_log
			 WHERE subject_type = 'sku_allowlist'
			   AND subject_id IN (
			       SELECT sku.id::TEXT
			         FROM sku_allowlist AS sku
			         JOIN retailers AS r ON r.id = sku.retailer_id
			        WHERE r.slug = $1 AND sku.external_sku = $2
			   )
		`, retailer, externalSKU)
		_, _ = db.Exec(`
			DELETE FROM observations
			 WHERE sku_id IN (
			       SELECT sku.id
			         FROM sku_allowlist AS sku
			         JOIN retailers AS r ON r.id = sku.retailer_id
			        WHERE r.slug = $1 AND sku.external_sku = $2
			 )
		`, retailer, externalSKU)
		_, _ = db.Exec(`
			DELETE FROM sku_allowlist AS sku
			 USING retailers AS r
			 WHERE sku.retailer_id = r.id
			   AND r.slug = $1
			   AND sku.external_sku = $2
		`, retailer, externalSKU)
	}
	cleanup()
	t.Cleanup(cleanup)
}
