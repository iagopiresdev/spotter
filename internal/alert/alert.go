// Package alert builds and delivers operator-facing restock alerts.
package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	monitorstate "github.com/iagopiresdev/spotter/internal/monitor"
	"github.com/iagopiresdev/spotter/internal/priceguard"
	retailerhelper "github.com/iagopiresdev/spotter/internal/retailer"
	"github.com/iagopiresdev/spotter/pkg/events"
)

// ConsumerName is the durable event-bus identity for operator alerts.
const ConsumerName = "spotter.alert-relay.v1"

type Message struct {
	EventID        int64    `json:"event_id"`
	EventType      string   `json:"event_type"`
	Retailer       string   `json:"retailer"`
	ExternalSKU    string   `json:"external_sku"`
	Label          string   `json:"label"`
	Status         string   `json:"status"`
	ObservedPrice  *float64 `json:"observed_price_usd"`
	PriceCeiling   *float64 `json:"price_ceiling_usd"`
	PriceState     string   `json:"price_state"`
	ObservationID  int64    `json:"observation_id"`
	ProductURL     string   `json:"product_url,omitempty"`
	Actionable     bool     `json:"actionable"`
	TraceID        string   `json:"trace_id"`
	TransitionFrom *string  `json:"transition_from,omitempty"`
}

func (m Message) Text() string {
	lines := []string{
		alertTitle(m),
		alertTextLine(m.Label),
		fmt.Sprintf("SKU: %s", alertTextLine(m.ExternalSKU)),
		fmt.Sprintf("Status: %s", humanStatus(m.Status)),
		fmt.Sprintf("Price: %s", priceSummary(m)),
		fmt.Sprintf("Event: %d", m.EventID),
	}
	if m.Actionable {
		lines = append(lines, m.ProductURL)
	}
	return strings.Join(lines, "\n")
}

func alertTextLine(value string) string {
	return strings.TrimSpace(strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return ' '
		}
		return char
	}, value))
}

type Builder struct {
	DB  *sql.DB
	Now func() time.Time
}

func (b *Builder) Build(ctx context.Context, row eventbus.Row) (*Message, error) {
	if b.DB == nil {
		return nil, errors.New("alert: nil database")
	}
	message := Message{EventID: row.ID, EventType: row.Type, TraceID: row.TraceID}
	switch row.Type {
	case "stock-transition":
		var event events.Event_StockTransition
		if err := json.Unmarshal(row.Payload, &event); err != nil {
			return nil, codedError("alert_payload_invalid")
		}
		if event.To != "in_stock" && event.To != "preorder" {
			return nil, nil
		}
		message.Retailer = event.Retailer
		message.ExternalSKU = event.ExternalSku
		message.Status = event.To
		message.ObservedPrice = event.PriceUsd
		message.ObservationID = event.ObservationId
		message.TransitionFrom = &event.From
	case "price-drop":
		var event events.Event_PriceDrop
		if err := json.Unmarshal(row.Payload, &event); err != nil {
			return nil, codedError("alert_payload_invalid")
		}
		message.Retailer = event.Retailer
		message.ExternalSKU = event.ExternalSku
		message.ObservedPrice = &event.ToPriceUsd
		message.ObservationID = event.ObservationId
	case "price-available":
		var event events.Event_PriceAvailable
		if err := json.Unmarshal(row.Payload, &event); err != nil {
			return nil, codedError("alert_payload_invalid")
		}
		message.Retailer = event.Retailer
		message.ExternalSKU = event.ExternalSku
		message.ObservedPrice = &event.PriceUsd
		message.ObservationID = event.ObservationId
	default:
		return nil, nil
	}

	current, err := b.enrich(ctx, &message)
	if err != nil {
		return nil, err
	}
	if !current {
		return nil, nil
	}
	return &message, nil
}

func (b *Builder) enrich(ctx context.Context, message *Message) (bool, error) {
	var ceiling sql.NullFloat64
	var enabled bool
	var health sql.NullString
	var pollInterval string
	var lastAttemptAt sql.NullTime
	var nextPollAt sql.NullTime
	var monitorObservationID sql.NullInt64
	var latestObservationID sql.NullInt64
	var latestStatus sql.NullString
	var latestPrice sql.NullFloat64
	err := b.DB.QueryRowContext(ctx, `
		SELECT sku.label,
		       sku.price_ceiling_usd,
		       sku.enabled,
		       COALESCE(retailer.rate_limit_hint, ''),
		       state.health,
		       state.last_attempt_at,
		       state.next_poll_at,
		       state.last_observation_id,
		       latest.id,
		       latest.status,
		       latest.price_usd
		  FROM sku_allowlist AS sku
		  JOIN retailers AS retailer ON retailer.id = sku.retailer_id
		  LEFT JOIN monitor_state AS state ON state.sku_id = sku.id
		  LEFT JOIN LATERAL (
		      SELECT observation.id, observation.status, observation.price_usd
		        FROM observations AS observation
		       WHERE observation.sku_id = sku.id
		       ORDER BY observation.id DESC
		       LIMIT 1
		  ) AS latest ON true
		 WHERE retailer.slug = $1
		   AND sku.external_sku = $2
	`, message.Retailer, message.ExternalSKU).Scan(
		&message.Label,
		&ceiling,
		&enabled,
		&pollInterval,
		&health,
		&lastAttemptAt,
		&nextPollAt,
		&monitorObservationID,
		&latestObservationID,
		&latestStatus,
		&latestPrice,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, codedError("alert_sku_not_found")
	}
	if err != nil {
		return false, retryableCodedError("alert_store_unavailable", 0)
	}
	if ceiling.Valid {
		message.PriceCeiling = &ceiling.Float64
	}
	if latestPrice.Valid {
		message.ObservedPrice = &latestPrice.Float64
	} else {
		message.ObservedPrice = nil
	}
	if !latestObservationID.Valid || latestObservationID.Int64 < message.ObservationID ||
		!latestStatus.Valid ||
		(latestStatus.String != "in_stock" && latestStatus.String != "preorder") {
		return false, nil
	}
	message.ObservationID = latestObservationID.Int64
	message.Status = latestStatus.String
	if !enabled {
		message.PriceState = "sku_disabled"
		return true, nil
	}
	if !health.Valid || health.String != "healthy" ||
		!monitorObservationID.Valid || monitorObservationID.Int64 != latestObservationID.Int64 {
		message.PriceState = monitorPriceState(health)
		return true, nil
	}
	now := time.Now().UTC()
	if b.Now != nil {
		now = b.Now().UTC()
	}
	if !lastAttemptAt.Valid {
		message.PriceState = "monitor_not_ready"
		return true, nil
	}
	var nextPoll *time.Time
	if nextPollAt.Valid {
		nextPoll = &nextPollAt.Time
	}
	if monitorstate.IsStale(lastAttemptAt.Time, nextPoll, pollInterval, now) {
		message.PriceState = "monitor_stale"
		return true, nil
	}
	message.PriceState = string(priceguard.Compare(message.ObservedPrice, message.PriceCeiling))
	if message.PriceState != "within_ceiling" {
		return true, nil
	}
	productURL, err := retailerhelper.ProductURL(message.Retailer, message.ExternalSKU)
	if err != nil {
		return false, codedError("alert_product_url_invalid")
	}
	message.Actionable = true
	message.ProductURL = productURL
	return true, nil
}

func monitorPriceState(health sql.NullString) string {
	if !health.Valid {
		return "monitor_not_ready"
	}
	if health.String == "healthy" {
		return "monitor_observation_stale"
	}
	return "monitor_" + health.String
}

func alertTitle(message Message) string {
	retailer := strings.ReplaceAll(message.Retailer, "_", " ")
	if message.Actionable {
		return "READY: " + strings.ToUpper(retailer)
	}
	return "WATCH: " + strings.ToUpper(retailer)
}

func humanStatus(status string) string {
	return strings.ReplaceAll(status, "_", " ")
}

func priceSummary(message Message) string {
	observed := "unknown"
	if message.ObservedPrice != nil {
		observed = fmt.Sprintf("$%.2f", *message.ObservedPrice)
	}
	if message.PriceCeiling == nil {
		return observed + " (no ceiling)"
	}
	return fmt.Sprintf("%s / max $%.2f (%s)", observed, *message.PriceCeiling, message.PriceState)
}

type deliveryError struct {
	code       string
	retryable  bool
	retryAfter time.Duration
}

func (e *deliveryError) Error() string       { return "alert delivery failed: " + e.code }
func (e *deliveryError) FailureCode() string { return e.code }
func (e *deliveryError) Retryable() bool     { return e.retryable }
func (e *deliveryError) RetryAfterDuration() time.Duration {
	return e.retryAfter
}

func codedError(code string) error {
	return &deliveryError{code: code}
}

func retryableCodedError(code string, retryAfter time.Duration) error {
	return &deliveryError{code: code, retryable: true, retryAfter: retryAfter}
}
