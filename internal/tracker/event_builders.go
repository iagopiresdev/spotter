package tracker

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/pkg/events"
)

func previousObservation(status sql.NullString, price sql.NullFloat64) (string, *float64) {
	var previous string
	if status.Valid {
		previous = status.String
	}
	if !price.Valid {
		return previous, nil
	}
	value := price.Float64
	return previous, &value
}

func stockTransitionEnvelope(traceID string, sku SKU, from, to string, price *float64, proxyID, obsID int64) (eventbus.Envelope, error) {
	key := fmt.Sprintf("tracker:stock-transition:observation:%d", obsID)
	event := events.Event_StockTransition{
		EventId:        uuid.NewString(),
		TsMs:           time.Now().UnixMilli(),
		TraceId:        traceID,
		IdempotencyKey: &key,
		Type:           "stock-transition",
		Retailer:       sku.Retailer,
		ExternalSku:    sku.ExternalID,
		From:           from,
		To:             to,
		PriceUsd:       price,
		ProxyId:        proxyEventID(proxyID),
		ObservationId:  obsID,
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return eventbus.Envelope{}, err
	}
	return eventbus.Envelope{
		EventID:        event.EventId,
		Type:           event.Type,
		TsMs:           event.TsMs,
		TraceID:        event.TraceId,
		IdempotencyKey: event.IdempotencyKey,
		Payload:        raw,
	}, nil
}

func priceDropEnvelope(traceID string, sku SKU, from, to *float64, obsID int64) (eventbus.Envelope, error) {
	key := fmt.Sprintf("tracker:price-drop:observation:%d", obsID)
	event := events.Event_PriceDrop{
		EventId:        uuid.NewString(),
		TsMs:           time.Now().UnixMilli(),
		TraceId:        traceID,
		IdempotencyKey: &key,
		Type:           "price-drop",
		Retailer:       sku.Retailer,
		ExternalSku:    sku.ExternalID,
		FromPriceUsd:   *from,
		ToPriceUsd:     *to,
		ObservationId:  obsID,
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return eventbus.Envelope{}, err
	}
	return eventbus.Envelope{
		EventID:        event.EventId,
		Type:           event.Type,
		TsMs:           event.TsMs,
		TraceID:        event.TraceId,
		IdempotencyKey: event.IdempotencyKey,
		Payload:        raw,
	}, nil
}
