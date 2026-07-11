package main

import (
	"bytes"
	"encoding/json"
	"testing"

	operatorstate "github.com/iagopiresdev/spotter/internal/operator"
)

func TestWriteJSONOmitsBlockedHandoffProductURL(t *testing.T) {
	var output bytes.Buffer
	if err := writeJSONTo(&output, operatorstate.Handoff{
		Retailer:    "pokemoncenter_us",
		ExternalSKU: "TEST-100",
		Label:       "Test product",
		Ready:       false,
		Reason:      "monitor_not_ready",
	}); err != nil {
		t.Fatalf("write JSON: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(output.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if _, exists := payload["product_url"]; exists {
		t.Fatalf("blocked handoff JSON exposed product_url: %s", output.String())
	}
}

func TestWriteJSONIncludesReadyHandoffProductURL(t *testing.T) {
	const productURL = "https://www.pokemoncenter.com/product/TEST-100/"
	var output bytes.Buffer
	if err := writeJSONTo(&output, operatorstate.Handoff{
		Retailer:    "pokemoncenter_us",
		ExternalSKU: "TEST-100",
		Label:       "Test product",
		ProductURL:  productURL,
		Ready:       true,
		Reason:      "ready",
	}); err != nil {
		t.Fatalf("write JSON: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(output.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if payload["product_url"] != productURL {
		t.Fatalf("ready handoff product_url = %v", payload["product_url"])
	}
}

func TestWriteJSONOmitsProductURLFromSKURecord(t *testing.T) {
	var output bytes.Buffer
	if err := writeJSONTo(&output, operatorstate.SKURecord{
		Retailer:    "pokemoncenter_us",
		ExternalSKU: "TEST-100",
		Label:       "Test product",
		Enabled:     true,
	}); err != nil {
		t.Fatalf("write JSON: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(output.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if _, exists := payload["product_url"]; exists {
		t.Fatalf("SKU record JSON exposed product_url: %s", output.String())
	}
}
