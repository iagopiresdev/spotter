package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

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

func TestRetailerRequestStatusJSONAndHumanOutput(t *testing.T) {
	nextRequestAt := time.Date(2026, time.July, 11, 20, 1, 2, 0, time.UTC)
	updatedAt := nextRequestAt.Add(-time.Minute)
	failureCode := "retailer_403"
	request := operatorstate.RetailerRequestStatus{
		Retailer:                     "pokemoncenter_us",
		NextRequestAt:                &nextRequestAt,
		ConsecutiveChallengeFailures: 2,
		LastFailureCode:              &failureCode,
		UpdatedAt:                    updatedAt,
	}

	var jsonOutput bytes.Buffer
	if err := writeJSONTo(&jsonOutput, operatorstate.StatusReport{
		RetailerRequests: []operatorstate.RetailerRequestStatus{request},
	}); err != nil {
		t.Fatalf("write status JSON: %v", err)
	}
	for _, field := range []string{
		`"retailer_requests"`,
		`"retailer"`,
		`"next_request_at"`,
		`"consecutive_challenge_failures"`,
		`"last_failure_code"`,
		`"updated_at"`,
	} {
		if !strings.Contains(jsonOutput.String(), field) {
			t.Fatalf("status JSON omitted %s: %s", field, jsonOutput.String())
		}
	}

	var humanOutput bytes.Buffer
	printRetailerRequestsTo(&humanOutput, []operatorstate.RetailerRequestStatus{request})
	for _, value := range []string{
		"retailer request state:",
		"pokemoncenter_us",
		"2026-07-11T20:01:02Z",
		"2",
		"retailer_403",
		"2026-07-11T20:00:02Z",
	} {
		if !strings.Contains(humanOutput.String(), value) {
			t.Fatalf("human status omitted %q: %s", value, humanOutput.String())
		}
	}
}

func TestProcessStatusJSONAndHumanOutput(t *testing.T) {
	startedAt := time.Date(2026, time.July, 12, 10, 0, 0, 0, time.UTC)
	heartbeatAt := startedAt.Add(15 * time.Second)
	instanceID := "0905af70-181b-4a2e-b5f4-6a7f75afe040"
	process := operatorstate.ProcessStatus{
		Name:                "tracker",
		InstanceID:          &instanceID,
		StartCount:          3,
		RestartCount:        2,
		UncleanRestartCount: 1,
		UncleanRestart:      true,
		StartedAt:           &startedAt,
		LastHeartbeatAt:     &heartbeatAt,
		StopState:           "running",
	}

	var jsonOutput bytes.Buffer
	if err := writeJSONTo(&jsonOutput, operatorstate.StatusReport{
		Processes: []operatorstate.ProcessStatus{process},
	}); err != nil {
		t.Fatalf("write status JSON: %v", err)
	}
	for _, field := range []string{
		`"processes"`,
		`"name"`,
		`"instance_id"`,
		`"start_count"`,
		`"restart_count"`,
		`"unclean_restart_count"`,
		`"unclean_restart"`,
		`"started_at"`,
		`"last_heartbeat_at"`,
		`"stop_state"`,
		`"stopped_at"`,
		`"stop_code"`,
		`"missing"`,
		`"stale"`,
	} {
		if !strings.Contains(jsonOutput.String(), field) {
			t.Fatalf("status JSON omitted %s: %s", field, jsonOutput.String())
		}
	}

	var humanOutput bytes.Buffer
	printProcessesTo(&humanOutput, []operatorstate.ProcessStatus{process})
	for _, value := range []string{
		"process health:",
		"tracker",
		"healthy",
		"running",
		"2026-07-12T10:00:00Z",
		"2026-07-12T10:00:15Z",
	} {
		if !strings.Contains(humanOutput.String(), value) {
			t.Fatalf("human status omitted %q: %s", value, humanOutput.String())
		}
	}
}
