package eventbus

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/iagopiresdev/spotter/pkg/events"
)

var (
	canonicalEventIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	httpProductURLPattern   = regexp.MustCompile(`^[Hh][Tt][Tt][Pp][Ss]?://((?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?::([0-9]{1,5}))?(?:[/?#](?:[\x21-\x24\x26-\x5b\x5d-\x7e]|%[0-9A-Fa-f]{2})*)?$`)
)

type jsonKind uint8

const (
	jsonString jsonKind = iota
	jsonNumber
	jsonBoolean
	jsonNullableString
	jsonNullableNumber
)

var commonFieldKinds = map[string]jsonKind{
	"event_id":        jsonString,
	"type":            jsonString,
	"ts_ms":           jsonNumber,
	"trace_id":        jsonString,
	"idempotency_key": jsonNullableString,
}

var domainFieldKindsByType = map[string]map[string]jsonKind{
	"drop-detected": {
		"retailer": jsonString, "external_sku": jsonNullableString, "url": jsonString,
		"price_usd": jsonNullableNumber, "source": jsonString, "source_confidence": jsonNumber,
	},
	"stock-transition": {
		"retailer": jsonString, "external_sku": jsonString, "from": jsonString, "to": jsonString,
		"price_usd": jsonNullableNumber, "proxy_id": jsonNullableNumber, "observation_id": jsonNumber,
	},
	"price-drop": {
		"retailer": jsonString, "external_sku": jsonString, "from_price_usd": jsonNumber,
		"to_price_usd": jsonNumber, "observation_id": jsonNumber,
	},
	"price-available": {
		"retailer": jsonString, "external_sku": jsonString, "price_usd": jsonNumber,
		"observation_id": jsonNumber,
	},
	"checkout-attempt-started": {
		"attempt_id": jsonNumber, "retailer": jsonString, "external_sku": jsonString,
		"profile_id": jsonNumber, "proxy_id": jsonNumber, "dry_run": jsonBoolean,
	},
	"checkout-attempt-succeeded": {
		"attempt_id": jsonNumber, "order_id": jsonNumber, "retailer": jsonString,
		"external_sku": jsonString, "qty": jsonNumber, "total_usd": jsonNumber, "payment_method": jsonString,
	},
	"checkout-attempt-failed": {
		"attempt_id": jsonNumber, "retailer": jsonString, "external_sku": jsonString,
		"bucket_slug": jsonString, "classifier_version": jsonString, "classifier_confidence": jsonNumber,
		"remediation_action": jsonNullableString,
	},
	"retailer-auto-disabled": {
		"retailer": jsonString, "reason": jsonString, "cooldown_s": jsonNumber,
	},
	"captcha-kill-switch-tripped": {
		"retailer": jsonString, "success_rate_pct": jsonNumber, "window_hours": jsonNumber,
	},
	"retry-scheduled": {
		"attempt_id": jsonNumber, "bucket_slug": jsonString, "next_attempt_at_ms": jsonNumber,
		"escalation_action": jsonNullableString,
	},
}

func validateDomainEvent(eventType string, raw []byte, fields map[string]json.RawMessage, idempotencyKey *string) error {
	domainFields, ok := domainFieldKindsByType[eventType]
	if !ok {
		return fmt.Errorf("eventbus.Publish: unsupported event type %q", eventType)
	}
	if err := validateFieldKinds(fields, commonFieldKinds); err != nil {
		return err
	}
	if err := validateFieldKinds(fields, domainFields); err != nil {
		return err
	}
	allowed := make(map[string]struct{}, len(commonFieldKinds)+len(domainFields))
	for field := range commonFieldKinds {
		allowed[field] = struct{}{}
	}
	for field := range domainFields {
		allowed[field] = struct{}{}
	}
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			return fmt.Errorf("eventbus.Publish: %s payload has undeclared field %s", eventType, field)
		}
	}

	if requiresIdempotency(eventType) && idempotencyKey == nil {
		return fmt.Errorf("eventbus.Publish: %s requires idempotency_key", eventType)
	}

	switch eventType {
	case "drop-detected":
		var event events.Event_DropDetected
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.ExternalSku != nil && *event.ExternalSku == "" {
			return errors.New("eventbus.Publish: drop-detected external_sku must be null or non-empty")
		}
		if err := validateHTTPProductURL(event.Url); err != nil {
			return err
		}
		if event.PriceUsd != nil && *event.PriceUsd < 0 {
			return errors.New("eventbus.Publish: drop-detected price_usd must be nonnegative")
		}
		if !oneOf(event.Source, "twitter", "discord", "reddit", "manual") {
			return errors.New("eventbus.Publish: drop-detected source is invalid")
		}
		if event.SourceConfidence < 0 || event.SourceConfidence > 1 {
			return errors.New("eventbus.Publish: drop-detected source_confidence must be between 0 and 1")
		}
	case "stock-transition":
		var event events.Event_StockTransition
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.ExternalSku == "" || !validStockStatus(event.From) || !validStockStatus(event.To) {
			return errors.New("eventbus.Publish: stock-transition has invalid SKU or status")
		}
		if event.PriceUsd != nil && *event.PriceUsd < 0 {
			return errors.New("eventbus.Publish: stock-transition price_usd must be nonnegative")
		}
		if event.ProxyId != nil && *event.ProxyId <= 0 {
			return errors.New("eventbus.Publish: stock-transition proxy_id must be null or positive")
		}
		if event.ObservationId <= 0 {
			return errors.New("eventbus.Publish: stock-transition observation_id must be positive")
		}
	case "price-drop":
		var event events.Event_PriceDrop
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.ExternalSku == "" || event.FromPriceUsd < 0 || event.ToPriceUsd < 0 || event.ObservationId <= 0 {
			return errors.New("eventbus.Publish: price-drop has invalid SKU, price, or observation_id")
		}
	case "price-available":
		var event events.Event_PriceAvailable
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.ExternalSku == "" || event.PriceUsd < 0 || event.ObservationId <= 0 {
			return errors.New("eventbus.Publish: price-available has invalid SKU, price, or observation_id")
		}
	case "checkout-attempt-started":
		var event events.Event_CheckoutAttemptStarted
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.AttemptId <= 0 || event.ExternalSku == "" || event.ProfileId <= 0 || event.ProxyId <= 0 {
			return errors.New("eventbus.Publish: checkout-attempt-started has invalid IDs or SKU")
		}
	case "checkout-attempt-succeeded":
		var event events.Event_CheckoutAttemptSucceeded
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.AttemptId <= 0 || event.OrderId <= 0 || event.ExternalSku == "" || event.Qty <= 0 || event.TotalUsd < 0 {
			return errors.New("eventbus.Publish: checkout-attempt-succeeded has invalid IDs, SKU, quantity, or total")
		}
		if !oneOf(event.PaymentMethod, "gift_card", "prepaid_debit", "real_card") {
			return errors.New("eventbus.Publish: checkout-attempt-succeeded payment_method is invalid")
		}
	case "checkout-attempt-failed":
		var event events.Event_CheckoutAttemptFailed
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.AttemptId <= 0 || event.ExternalSku == "" || event.BucketSlug == "" || event.ClassifierVersion == "" {
			return errors.New("eventbus.Publish: checkout-attempt-failed has invalid attempt, SKU, bucket, or classifier version")
		}
		if event.ClassifierConfidence < 0 || event.ClassifierConfidence > 1 {
			return errors.New("eventbus.Publish: checkout-attempt-failed classifier_confidence must be between 0 and 1")
		}
		if event.RemediationAction != nil && !validEscalation(*event.RemediationAction) {
			return errors.New("eventbus.Publish: checkout-attempt-failed remediation_action is invalid")
		}
	case "retailer-auto-disabled":
		var event events.Event_RetailerAutoDisabled
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.Reason == "" || event.CooldownS < 0 {
			return errors.New("eventbus.Publish: retailer-auto-disabled has invalid reason or cooldown")
		}
	case "captcha-kill-switch-tripped":
		var event events.Event_CaptchaKillSwitchTripped
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if err := validateRetailer(event.Retailer); err != nil {
			return err
		}
		if event.SuccessRatePct < 0 || event.SuccessRatePct > 100 || event.WindowHours <= 0 {
			return errors.New("eventbus.Publish: captcha-kill-switch-tripped has invalid rate or window")
		}
	case "retry-scheduled":
		var event events.Event_RetryScheduled
		if err := decodeDomainEvent(raw, &event); err != nil {
			return err
		}
		if event.AttemptId <= 0 || event.BucketSlug == "" || event.NextAttemptAtMs <= 0 {
			return errors.New("eventbus.Publish: retry-scheduled has invalid attempt_id, bucket_slug, or next_attempt_at_ms")
		}
		if event.EscalationAction != nil && !validEscalation(*event.EscalationAction) {
			return errors.New("eventbus.Publish: retry-scheduled escalation_action is invalid")
		}
	}
	return nil
}

func validateHTTPProductURL(raw string) error {
	matches := httpProductURLPattern.FindStringSubmatch(raw)
	if matches == nil {
		return errors.New("eventbus.Publish: drop-detected url must be an HTTP product URL")
	}
	hostname := matches[1]
	if len(hostname) > 253 || (!strings.EqualFold(hostname, "localhost") && !strings.ContainsRune(hostname, '.')) {
		return errors.New("eventbus.Publish: drop-detected url must be an HTTP product URL")
	}
	terminalLabel := hostname[strings.LastIndexByte(hostname, '.')+1:]
	if !strings.ContainsAny(terminalLabel, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return errors.New("eventbus.Publish: drop-detected url must be an HTTP product URL")
	}
	if port := matches[2]; port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return errors.New("eventbus.Publish: drop-detected url has an invalid port")
		}
	}
	return nil
}

func validateFieldKinds(fields map[string]json.RawMessage, expected map[string]jsonKind) error {
	for field, kind := range expected {
		raw, ok := fields[field]
		if !ok {
			return fmt.Errorf("eventbus.Publish: payload missing %s", field)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("eventbus.Publish: invalid %s: %w", field, err)
		}
		valid := false
		switch kind {
		case jsonString:
			_, valid = value.(string)
		case jsonNumber:
			_, valid = value.(float64)
		case jsonBoolean:
			_, valid = value.(bool)
		case jsonNullableString:
			_, valid = value.(string)
			valid = valid || value == nil
		case jsonNullableNumber:
			_, valid = value.(float64)
			valid = valid || value == nil
		}
		if !valid {
			return fmt.Errorf("eventbus.Publish: field %s has invalid JSON type", field)
		}
	}
	return nil
}

func decodeDomainEvent(raw []byte, destination any) error {
	if err := json.Unmarshal(raw, destination); err != nil {
		return fmt.Errorf("eventbus.Publish: invalid domain event: %w", err)
	}
	return nil
}

func requiresIdempotency(eventType string) bool {
	return oneOf(eventType,
		"checkout-attempt-started",
		"checkout-attempt-succeeded",
		"checkout-attempt-failed",
		"retry-scheduled",
	)
}

func validateRetailer(retailer string) error {
	if !oneOf(retailer, "target", "walmart", "bestbuy", "gamestop", "samsclub", "amazon", "pokemoncenter_us", "pokemoncenter_jp", "rakuten", "yodobashi") {
		return fmt.Errorf("eventbus.Publish: unsupported retailer %q", retailer)
	}
	return nil
}

func validStockStatus(status string) bool {
	return oneOf(status, "in_stock", "out_of_stock", "preorder", "unknown")
}

func validEscalation(action string) bool {
	return oneOf(action, "rotate_proxy", "rotate_profile", "switch_provider_zone", "disable_sku_temp", "page_operator", "none")
}

func oneOf(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}
