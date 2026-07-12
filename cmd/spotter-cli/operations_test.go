package main

import (
	"bytes"
	"encoding/json"
	"errors"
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

func TestRequireHealthyProcessRejectsMissingStaleAndStopped(t *testing.T) {
	tests := []struct {
		name    string
		process operatorstate.ProcessStatus
	}{
		{name: "missing", process: operatorstate.ProcessStatus{Name: "tracker", Missing: true, StopState: "never_started"}},
		{name: "stale", process: operatorstate.ProcessStatus{Name: "tracker", Stale: true, StopState: "running"}},
		{name: "stopped", process: operatorstate.ProcessStatus{Name: "tracker", StopState: "stopped"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := requireHealthyProcess([]operatorstate.ProcessStatus{tt.process}, "tracker", ""); !errors.Is(err, errRequiredProcessUnhealthy) {
				t.Fatalf("requireHealthyProcess error = %v", err)
			}
		})
	}
}

func TestRequireHealthyProcessIgnoresUnrelatedMissingProcess(t *testing.T) {
	instanceID := "11111111-1111-4111-8111-111111111111"
	processes := []operatorstate.ProcessStatus{
		{Name: "alert_relay", Missing: true, StopState: "never_started"},
		{Name: "tracker", InstanceID: &instanceID, StopState: "running"},
	}
	if err := requireHealthyProcess(processes, "tracker", ""); err != nil {
		t.Fatalf("requireHealthyProcess: %v", err)
	}
}

func TestRequireHealthyProcessRejectsAbsentSelection(t *testing.T) {
	if err := requireHealthyProcess(nil, "tracker", ""); !errors.Is(err, errRequiredProcessUnhealthy) {
		t.Fatalf("requireHealthyProcess error = %v", err)
	}
}

func TestRequireHealthyProcessRejectsPriorInstance(t *testing.T) {
	priorInstance := "11111111-1111-4111-8111-111111111111"
	newInstance := "22222222-2222-4222-8222-222222222222"
	process := operatorstate.ProcessStatus{Name: "tracker", InstanceID: &priorInstance, StopState: "running"}
	if err := requireHealthyProcess([]operatorstate.ProcessStatus{process}, "tracker", priorInstance); !errors.Is(err, errRequiredProcessUnhealthy) {
		t.Fatalf("prior process error = %v", err)
	}
	process.InstanceID = &newInstance
	if err := requireHealthyProcess([]operatorstate.ProcessStatus{process}, "tracker", priorInstance); err != nil {
		t.Fatalf("new process: %v", err)
	}
}

func TestSelectedProcessInstanceReturnsLatestIdentityOrNone(t *testing.T) {
	instanceID := "11111111-1111-4111-8111-111111111111"
	processes := []operatorstate.ProcessStatus{{Name: "tracker", InstanceID: &instanceID}}
	if actual := selectedProcessInstance(processes, "tracker"); actual != instanceID {
		t.Fatalf("selectedProcessInstance = %q", actual)
	}
	if actual := selectedProcessInstance(processes, "alert_relay"); actual != "none" {
		t.Fatalf("missing selectedProcessInstance = %q", actual)
	}
}

func TestRunStatusValidatesProcessInstanceFlags(t *testing.T) {
	tests := [][]string{
		{"--reject-process-instance", "11111111-1111-4111-8111-111111111111"},
		{"--require-process", "tracker", "--reject-process-instance", "not-a-uuid"},
		{"--process-instance", "tracker", "--json"},
		{"--process-instance", "unknown"},
	}
	for _, args := range tests {
		if err := runStatus(args); err == nil {
			t.Fatalf("runStatus(%v) succeeded", args)
		}
	}
}

func TestRunStatusRejectsUnknownRequiredProcessBeforeDatabaseAccess(t *testing.T) {
	if err := runStatus([]string{"--require-process", "unknown"}); err == nil || !strings.Contains(err.Error(), "tracker or alert_relay") {
		t.Fatalf("runStatus error = %v", err)
	}
}
