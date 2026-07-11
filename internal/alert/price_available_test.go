package alert

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/pkg/events"
)

func TestBuilderBuildsActionablePriceAvailableAlert(t *testing.T) {
	db := openTestDB(t)
	externalSKU := "ALERT-" + uuid.NewString()
	skuID := seedAlertSKU(t, db, "pokemoncenter_us", externalSKU, "Price now known", floatPointer(49.99))
	price := 44.99
	observationID := seedAlertState(t, db, skuID, "in_stock", &price, "healthy")
	event := events.Event_PriceAvailable{
		Retailer:      "pokemoncenter_us",
		ExternalSku:   externalSKU,
		PriceUsd:      price,
		ObservationId: observationID,
	}
	row := eventbus.Row{
		ID:      120,
		Type:    "price-available",
		Payload: marshalEvent(t, event),
		TraceID: "trace-price-available-alert",
	}

	message, err := (&Builder{DB: db}).Build(context.Background(), row)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if message == nil || !message.Actionable || message.EventType != "price-available" || message.PriceState != "within_ceiling" {
		t.Fatalf("message = %+v", message)
	}
}
