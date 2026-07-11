package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/pkg/events"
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
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestBuilderBuildsActionableAvailabilityAlertWithinCeiling(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Test booster bundle", floatPointer(49.99))
	price := 44.99
	observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
	row := stockTransitionRow(t, 101, observationID, "pokemoncenter_us", externalSKU, "out_of_stock", "in_stock", &price)

	message, err := (&Builder{DB: db}).Build(context.Background(), row)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if message == nil {
		t.Fatal("Build returned no message")
	}
	if !message.Actionable || message.PriceState != "within_ceiling" {
		t.Fatalf("message policy = %+v", message)
	}
	wantURL := "https://www.pokemoncenter.com/product/" + externalSKU + "/"
	if message.ProductURL != wantURL || !strings.Contains(message.Text(), wantURL) {
		t.Fatalf("message URL = %q, text = %q", message.ProductURL, message.Text())
	}
	if message.TransitionFrom == nil || *message.TransitionFrom != "out_of_stock" {
		t.Fatalf("transition source = %v", message.TransitionFrom)
	}
}

func TestBuilderSendsWatchAlertWithoutLinkAboveCeiling(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Test collection", floatPointer(49.99))
	price := 59.99
	observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
	row := priceDropRow(t, 102, observationID, "pokemoncenter_us", externalSKU, 99.99, price)

	message, err := (&Builder{DB: db}).Build(context.Background(), row)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if message == nil || message.Actionable || message.PriceState != "above_ceiling" {
		t.Fatalf("message policy = %+v", message)
	}
	if message.ProductURL != "" || strings.Contains(message.Text(), "https://") {
		t.Fatalf("above-ceiling alert exposed a product link: %+v", message)
	}
}

func TestBuilderBuildsPreorderPriceDropAlert(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Test preorder", floatPointer(49.99))
	price := 44.99
	observationID := seedAlertState(t, db, skuID, "preorder", &price, "healthy")
	row := priceDropRow(t, 113, observationID, "pokemoncenter_us", externalSKU, 54.99, price)

	message, err := (&Builder{DB: db}).Build(context.Background(), row)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if message == nil || !message.Actionable || message.PriceState != "within_ceiling" {
		t.Fatalf("message policy = %+v", message)
	}
	if message.Status != "preorder" || message.ObservationID != observationID {
		t.Fatalf("message current state = %+v", message)
	}
}

func TestBuilderKeepsUnknownPriceNonActionable(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Test deck", floatPointer(29.99))
	observationID := seedAlertState(t, db, skuID, "preorder", nil, "healthy")
	row := stockTransitionRow(t, 103, observationID, "pokemoncenter_us", externalSKU, "unknown", "preorder", nil)

	message, err := (&Builder{DB: db}).Build(context.Background(), row)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if message == nil || message.Actionable || message.PriceState != "price_unknown" {
		t.Fatalf("message policy = %+v", message)
	}
}

func TestBuilderRevalidatesDurableReplayBeforeAddingLink(t *testing.T) {
	t.Run("disabled SKU", func(t *testing.T) {
		db := openTestDB(t)
		externalSKU := "ALERT-" + uuid.NewString()
		skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Disabled product", floatPointer(40))
		price := 39.99
		observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
		if _, err := db.Exec(`UPDATE sku_allowlist SET enabled = false WHERE id = $1`, skuID); err != nil {
			t.Fatalf("disable SKU: %v", err)
		}

		message, err := (&Builder{DB: db}).Build(context.Background(), stockTransitionRow(
			t,
			109,
			observationID,
			"pokemoncenter_us",
			externalSKU,
			"out_of_stock",
			"in_stock",
			&price,
		))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if message == nil || message.Actionable || message.ProductURL != "" || message.PriceState != "sku_disabled" {
			t.Fatalf("disabled replay message = %+v", message)
		}
	})

	t.Run("degraded monitor", func(t *testing.T) {
		db := openTestDB(t)
		externalSKU := "ALERT-" + uuid.NewString()
		skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Degraded product", floatPointer(40))
		price := 39.99
		observationID := seedAlertState(t, db, skuID, "in_stock", &price, "degraded")

		message, err := (&Builder{DB: db}).Build(context.Background(), stockTransitionRow(
			t,
			110,
			observationID,
			"pokemoncenter_us",
			externalSKU,
			"out_of_stock",
			"in_stock",
			&price,
		))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if message == nil || message.Actionable || message.ProductURL != "" || message.PriceState != "monitor_degraded" {
			t.Fatalf("degraded replay message = %+v", message)
		}
	})

	t.Run("superseded by out of stock", func(t *testing.T) {
		db := openTestDB(t)
		externalSKU := "ALERT-" + uuid.NewString()
		skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Superseded product", floatPointer(40))
		price := 39.99
		stockObservationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
		outOfStockObservationID := insertAlertObservation(t, db, skuID, "out_of_stock", &price)
		if _, err := db.Exec(`
			UPDATE monitor_state
			   SET last_observation_id = $2,
			       updated_at = now()
			 WHERE sku_id = $1
		`, skuID, outOfStockObservationID); err != nil {
			t.Fatalf("advance monitor state: %v", err)
		}

		message, err := (&Builder{DB: db}).Build(context.Background(), stockTransitionRow(
			t,
			111,
			stockObservationID,
			"pokemoncenter_us",
			externalSKU,
			"out_of_stock",
			"in_stock",
			&price,
		))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if message != nil {
			t.Fatalf("superseded replay produced message: %+v", message)
		}
	})

	t.Run("newer available observation", func(t *testing.T) {
		db := openTestDB(t)
		externalSKU := "ALERT-" + uuid.NewString()
		skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Confirmed product", floatPointer(40))
		eventPrice := 39.99
		eventObservationID := seedAlertState(t, db, skuID, "in_stock", &eventPrice, "healthy")
		latestPrice := 38.99
		latestObservationID := insertAlertObservation(t, db, skuID, "in_stock", &latestPrice)
		if _, err := db.Exec(`
			UPDATE monitor_state
			   SET last_observation_id = $2,
			       last_attempt_at = now(),
			       updated_at = now()
			 WHERE sku_id = $1
		`, skuID, latestObservationID); err != nil {
			t.Fatalf("advance monitor state: %v", err)
		}

		message, err := (&Builder{DB: db}).Build(context.Background(), stockTransitionRow(
			t,
			114,
			eventObservationID,
			"pokemoncenter_us",
			externalSKU,
			"out_of_stock",
			"in_stock",
			&eventPrice,
		))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if message == nil || !message.Actionable || message.PriceState != "within_ceiling" {
			t.Fatalf("message policy = %+v", message)
		}
		if message.ObservationID != latestObservationID || message.Status != "in_stock" ||
			message.ObservedPrice == nil || *message.ObservedPrice != latestPrice {
			t.Fatalf("message current state = %+v", message)
		}
	})

	t.Run("stale healthy monitor", func(t *testing.T) {
		db := openTestDB(t)
		externalSKU := "ALERT-" + uuid.NewString()
		skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Stale product", floatPointer(40))
		price := 39.99
		observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
		now := time.Now().UTC()
		if _, err := db.Exec(`
			UPDATE monitor_state
			   SET last_attempt_at = $2,
			       next_poll_at = NULL,
			       updated_at = now()
			 WHERE sku_id = $1
		`, skuID, now.Add(-time.Hour)); err != nil {
			t.Fatalf("age monitor state: %v", err)
		}

		message, err := (&Builder{DB: db, Now: func() time.Time { return now }}).Build(
			context.Background(),
			stockTransitionRow(
				t,
				112,
				observationID,
				"pokemoncenter_us",
				externalSKU,
				"out_of_stock",
				"in_stock",
				&price,
			),
		)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if message == nil || message.Actionable || message.ProductURL != "" || message.PriceState != "monitor_stale" {
			t.Fatalf("stale replay message = %+v", message)
		}
	})
}

func TestBuilderIgnoresNonActionableEventTypes(t *testing.T) {
	builder := &Builder{DB: &sql.DB{}}
	for _, row := range []eventbus.Row{
		stockTransitionRow(t, 104, 1, "pokemoncenter_us", "SKU-1", "in_stock", "out_of_stock", floatPointer(10)),
		{ID: 105, Type: "drop-detected", Payload: []byte(`{}`)},
	} {
		message, err := builder.Build(context.Background(), row)
		if err != nil || message != nil {
			t.Fatalf("Build(%q) = message %+v, err %v", row.Type, message, err)
		}
	}
}

func TestBuilderReturnsStablePayloadAndStoreErrors(t *testing.T) {
	db := openTestDB(t)
	builder := &Builder{DB: db}
	for name, row := range map[string]eventbus.Row{
		"invalid payload": {ID: 106, Type: "stock-transition", Payload: []byte(`not-json`)},
		"missing sku": stockTransitionRow(
			t,
			107,
			1,
			"pokemoncenter_us",
			"MISSING-"+uuid.NewString(),
			"out_of_stock",
			"in_stock",
			floatPointer(10),
		),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := builder.Build(context.Background(), row)
			if err == nil {
				t.Fatal("Build returned no error")
			}
			code := failureCode(t, err)
			if code != "alert_payload_invalid" && code != "alert_sku_not_found" {
				t.Fatalf("failure code = %q", code)
			}
			if strings.Contains(err.Error(), string(row.Payload)) {
				t.Fatalf("error exposed event payload: %v", err)
			}
		})
	}
}

func TestHandlerBuildsAndSendsOnce(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Handler product", floatPointer(20))
	price := 19.99
	observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
	var received []Message
	handler := &Handler{
		Builder: &Builder{DB: db},
		Notifier: notifierFunc(func(_ context.Context, message Message) error {
			received = append(received, message)
			return nil
		}),
	}
	if err := handler.Handle(context.Background(), stockTransitionRow(
		t,
		108,
		observationID,
		"pokemoncenter_us",
		externalSKU,
		"out_of_stock",
		"in_stock",
		&price,
	)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(received) != 1 || received[0].ExternalSKU != externalSKU {
		t.Fatalf("received messages = %+v", received)
	}
}

type notifierFunc func(context.Context, Message) error

func (f notifierFunc) Send(ctx context.Context, message Message) error {
	return f(ctx, message)
}

func seedAlertSKU(t *testing.T, db *sql.DB, retailer, externalSKU, label string, ceiling *float64) int64 {
	t.Helper()
	var skuID int64
	if err := db.QueryRow(`
		INSERT INTO sku_allowlist (
		    retailer_id, external_sku, label, enabled, auto_checkout,
		    max_qty_per_drop, price_ceiling_usd
		)
		SELECT id, $2, $3, true, false, 1, $4
		  FROM retailers
		 WHERE slug = $1
		RETURNING id
	`, retailer, externalSKU, label, ceiling).Scan(&skuID); err != nil {
		t.Fatalf("seed alert SKU: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM sku_allowlist WHERE id = $1`, skuID)
	})
	return skuID
}

func seedAlertState(t *testing.T, db *sql.DB, skuID int64, status string, price *float64, health string) int64 {
	t.Helper()
	observationID := insertAlertObservation(t, db, skuID, status, price)
	failureCode := any(nil)
	consecutiveFailures := 0
	if health == "degraded" {
		failureCode = "test_failure"
		consecutiveFailures = 1
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, last_failure_code, consecutive_failures,
		    last_trace_id
		)
		VALUES ($1, $2, now(), now(), $3, $4, $5, 'trace-alert-test')
	`, skuID, health, observationID, failureCode, consecutiveFailures); err != nil {
		t.Fatalf("seed monitor state: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM monitor_state WHERE sku_id = $1`, skuID)
	})
	return observationID
}

func insertAlertObservation(t *testing.T, db *sql.DB, skuID int64, status string, price *float64) int64 {
	t.Helper()
	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash)
		VALUES ($1, $2, $3, $4)
		RETURNING id
	`, skuID, status, price, "alert-"+uuid.NewString()).Scan(&observationID); err != nil {
		t.Fatalf("seed observation: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM observations WHERE id = $1`, observationID)
	})
	return observationID
}

func stockTransitionRow(
	t *testing.T,
	id int64,
	observationID int64,
	retailer string,
	externalSKU string,
	from string,
	to string,
	price *float64,
) eventbus.Row {
	t.Helper()
	event := events.Event_StockTransition{
		Retailer:      retailer,
		ExternalSku:   externalSKU,
		From:          from,
		To:            to,
		PriceUsd:      price,
		ObservationId: observationID,
	}
	return eventbus.Row{ID: id, Type: "stock-transition", Payload: marshalEvent(t, event), TraceID: "trace-alert"}
}

func priceDropRow(t *testing.T, id, observationID int64, retailer, externalSKU string, from, to float64) eventbus.Row {
	t.Helper()
	event := events.Event_PriceDrop{
		Retailer:      retailer,
		ExternalSku:   externalSKU,
		FromPriceUsd:  from,
		ToPriceUsd:    to,
		ObservationId: observationID,
	}
	return eventbus.Row{ID: id, Type: "price-drop", Payload: marshalEvent(t, event), TraceID: "trace-alert"}
}

func marshalEvent(t *testing.T, event any) []byte {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return raw
}

func floatPointer(value float64) *float64 {
	return &value
}

func failureCode(t *testing.T, err error) string {
	t.Helper()
	coder, ok := err.(eventbus.FailureCoder)
	if !ok {
		t.Fatalf("error does not expose a stable failure code: %v", err)
	}
	return coder.FailureCode()
}
