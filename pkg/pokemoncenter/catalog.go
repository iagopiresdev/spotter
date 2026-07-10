// Package pokemoncenter implements the public Pokemon Center US catalog
// session and product response parser used by the tracker.
package pokemoncenter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const productPageBase = "https://www.pokemoncenter.com/product/"

var skuPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{1,63}$`)

// Status is the retailer-neutral availability represented by a catalog item.
type Status string

const (
	StatusInStock    Status = "in_stock"
	StatusOutOfStock Status = "out_of_stock"
	StatusPreorder   Status = "preorder"
	StatusUnknown    Status = "unknown"
)

// Product is the monitor-safe view of one Pokemon Center catalog response.
type Product struct {
	SKU      string          `json:"sku"`
	Name     string          `json:"name"`
	Status   Status          `json:"status"`
	PriceUSD *float64        `json:"price_usd"`
	URL      string          `json:"url"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

// ProductURL returns the stable, slug-free public page URL for a catalog SKU.
func ProductURL(sku string) (string, error) {
	if err := validateSKU(sku); err != nil {
		return "", err
	}
	return productPageBase + url.PathEscape(sku) + "/", nil
}

func looksLikeChallenge(body []byte) bool {
	lower := bytes.ToLower(body)
	for _, marker := range [][]byte{
		[]byte("incapsula"),
		[]byte("imperva"),
		[]byte("_incapsula_resource"),
		[]byte("captcha-delivery.com"),
		[]byte("pardon our interruption"),
		[]byte("request unsuccessful"),
		[]byte(`"incidentid"`),
	} {
		if bytes.Contains(lower, marker) {
			return true
		}
	}
	var payload struct {
		ErrorCode json.RawMessage `json:"errorCode"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.ErrorCode) == 0 {
		return false
	}
	var numericCode int
	if json.Unmarshal(payload.ErrorCode, &numericCode) == nil {
		return numericCode == 15
	}
	var stringCode string
	return json.Unmarshal(payload.ErrorCode, &stringCode) == nil && stringCode == "15"
}

type catalogProduct struct {
	Code         []catalogCode         `json:"_code"`
	Definition   []catalogDefinition   `json:"_definition"`
	Availability []catalogAvailability `json:"_availability"`
	Price        []catalogPrice        `json:"_price"`
	Items        []catalogItems        `json:"_items"`
}

type catalogCode struct {
	Code string `json:"code"`
}

type catalogDefinition struct {
	DisplayName string `json:"display-name"`
}

type catalogAvailability struct {
	State string `json:"state"`
}

type catalogPrice struct {
	ListPrice     []catalogMoney `json:"list-price"`
	PurchasePrice []catalogMoney `json:"purchase-price"`
}

type catalogMoney struct {
	Amount   flexibleFloat `json:"amount"`
	Currency string        `json:"currency"`
}

type catalogItems struct {
	Element []catalogProduct `json:"_element"`
}

type flexibleFloat struct {
	Value float64
	Valid bool
}

func (f *flexibleFloat) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	value := strings.TrimSpace(strings.Trim(string(raw), `"`))
	if value == "" {
		return nil
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
		return errors.New("invalid money amount")
	}
	f.Value = parsed
	f.Valid = true
	return nil
}

// ParseProduct validates and maps an Elastic Path-style catalog response.
func ParseProduct(expectedSKU string, body []byte) (Product, error) {
	if err := validateSKU(expectedSKU); err != nil {
		return Product{}, err
	}
	if int64(len(body)) > maxResponseBytes {
		return Product{}, errors.New("pokemoncenter: product response exceeds size limit")
	}
	if looksLikeChallenge(body) {
		return Product{}, &ChallengeError{Operation: "product", SKU: expectedSKU}
	}

	var payload catalogProduct
	if err := json.Unmarshal(body, &payload); err != nil {
		return Product{}, fmt.Errorf("pokemoncenter: parse product response: %w", err)
	}
	variants := productVariants(payload)
	candidates, allowRootFallback := availabilityCandidates(expectedSKU, payload, variants)
	if candidates == nil {
		return Product{}, fmt.Errorf("pokemoncenter: product response does not match sku=%s", expectedSKU)
	}

	status, price, found := resolveAvailability(candidates)
	if !found && allowRootFallback {
		status, price, found = resolveAvailability([]catalogProduct{payload})
	}
	if !found {
		return Product{}, errors.New("pokemoncenter: product response has no availability state")
	}
	if price == nil && allowRootFallback {
		price = firstPriceUSD([]catalogProduct{payload})
	}
	productURL, err := ProductURL(expectedSKU)
	if err != nil {
		return Product{}, err
	}
	return Product{
		SKU:      expectedSKU,
		Name:     firstName(payload),
		Status:   status,
		PriceUSD: price,
		URL:      productURL,
		Raw:      append(json.RawMessage(nil), body...),
	}, nil
}

func productVariants(product catalogProduct) []catalogProduct {
	var variants []catalogProduct
	for _, items := range product.Items {
		variants = append(variants, items.Element...)
	}
	return variants
}

func availabilityCandidates(expected string, root catalogProduct, variants []catalogProduct) ([]catalogProduct, bool) {
	var exactVariants []catalogProduct
	for _, variant := range variants {
		if firstCode(variant) == expected {
			exactVariants = append(exactVariants, variant)
		}
	}
	if len(exactVariants) > 0 {
		return exactVariants, false
	}
	if firstCode(root) != expected {
		return nil, false
	}
	if len(variants) > 0 {
		return variants, true
	}
	return []catalogProduct{root}, false
}

func firstCode(product catalogProduct) string {
	if len(product.Code) == 0 {
		return ""
	}
	return product.Code[0].Code
}

func firstName(product catalogProduct) string {
	if len(product.Definition) == 0 {
		return ""
	}
	return product.Definition[0].DisplayName
}

func resolveAvailability(products []catalogProduct) (Status, *float64, bool) {
	bestRank := 0
	var bestStatus Status
	var bestPrice *float64
	found := false
	for _, product := range products {
		if len(product.Availability) == 0 || strings.TrimSpace(product.Availability[0].State) == "" {
			continue
		}
		found = true
		status := mapAvailability(product.Availability[0].State)
		rank := statusRank(status)
		if rank > bestRank {
			bestRank = rank
			bestStatus = status
			bestPrice = firstPriceUSD([]catalogProduct{product})
		}
	}
	return bestStatus, bestPrice, found
}

func mapAvailability(raw string) Status {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "AVAILABLE":
		return StatusInStock
	case "AVAILABLE_FOR_PRE_ORDER":
		return StatusPreorder
	case "OUT_OF_STOCK", "NOT_AVAILABLE":
		return StatusOutOfStock
	case "AVAILABLE_FOR_BACK_ORDER":
		return StatusUnknown
	default:
		return StatusUnknown
	}
}

func statusRank(status Status) int {
	switch status {
	case StatusInStock:
		return 4
	case StatusPreorder:
		return 3
	case StatusOutOfStock:
		return 2
	case StatusUnknown:
		return 1
	default:
		return 0
	}
}

func firstPriceUSD(products []catalogProduct) *float64 {
	for _, product := range products {
		for _, price := range product.Price {
			if amount := firstMoneyUSD(price.PurchasePrice); amount != nil {
				return amount
			}
			if amount := firstMoneyUSD(price.ListPrice); amount != nil {
				return amount
			}
		}
	}
	return nil
}

func firstMoneyUSD(values []catalogMoney) *float64 {
	for _, money := range values {
		if !money.Amount.Valid || money.Amount.Value < 0 {
			continue
		}
		if money.Currency != "" && !strings.EqualFold(money.Currency, "USD") {
			continue
		}
		value := money.Amount.Value
		return &value
	}
	return nil
}

func validateSKU(sku string) error {
	if !skuPattern.MatchString(sku) {
		return fmt.Errorf("pokemoncenter: invalid sku %q", sku)
	}
	return nil
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
