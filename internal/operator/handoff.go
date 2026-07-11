package operator

import (
	"context"
	"time"

	"github.com/iagopiresdev/spotter/internal/priceguard"
)

func (s *Store) BuildHandoff(ctx context.Context, retailer, externalSKU string) (Handoff, error) {
	record, err := s.GetSKU(ctx, retailer, externalSKU)
	if err != nil {
		return Handoff{}, err
	}
	handoff := Handoff{
		Retailer:        record.Retailer,
		ExternalSKU:     record.ExternalSKU,
		Label:           record.Label,
		Status:          record.LastStatus,
		ObservedPrice:   record.LastPriceUSD,
		PriceCeilingUSD: record.PriceCeilingUSD,
		Reason:          "not_ready",
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	priceState := priceguard.Compare(record.LastPriceUSD, record.PriceCeilingUSD)
	switch {
	case !record.Enabled:
		handoff.Reason = "sku_disabled"
	case record.Health == "degraded":
		handoff.Reason = "monitor_degraded"
	case record.Health != "healthy" || record.LastAttemptAt == nil:
		handoff.Reason = "monitor_not_ready"
	case record.LatestObservationID == nil || record.MonitorObservationID == nil ||
		*record.LatestObservationID != *record.MonitorObservationID:
		handoff.Reason = "monitor_observation_stale"
	case monitorIsStale(record, now):
		handoff.Reason = "observation_stale"
	case record.LastStatus == nil:
		handoff.Reason = "no_observation"
	case *record.LastStatus != "in_stock" && *record.LastStatus != "preorder":
		handoff.Reason = "not_available"
	case priceState == priceguard.CeilingMissing:
		handoff.Reason = "price_ceiling_missing"
	case priceState == priceguard.CeilingInvalid:
		handoff.Reason = "price_ceiling_invalid"
	case priceState == priceguard.PriceUnknown:
		handoff.Reason = "price_unknown"
	case priceState == priceguard.PriceInvalid:
		handoff.Reason = "price_invalid"
	case priceState == priceguard.AboveCeiling:
		handoff.Reason = "price_above_ceiling"
	default:
		handoff.ProductURL, err = productURL(record.Retailer, record.ExternalSKU)
		if err != nil {
			return Handoff{}, err
		}
		handoff.Ready = true
		handoff.Reason = "ready"
	}
	return handoff, nil
}
