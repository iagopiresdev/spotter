package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestStatusExposesPersistedRetailerRequestState(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	retailer := fmt.Sprintf("test_request_state_%d", now.UnixNano())
	nextRequestAt := now.Add(7 * time.Minute)

	var retailerID int64
	if err := db.QueryRow(`
		INSERT INTO retailers (slug, region)
		VALUES ($1, 'US')
		RETURNING id
	`, retailer).Scan(&retailerID); err != nil {
		t.Fatalf("insert retailer: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM retailers WHERE id = $1`, retailerID) })
	if _, err := db.Exec(`
		INSERT INTO retailer_request_state (
		    retailer_id, next_request_at, consecutive_challenge_failures,
		    last_failure_code, updated_at
		)
		VALUES ($1, $2, 3, 'retailer_403', $3)
	`, retailerID, nextRequestAt, now); err != nil {
		t.Fatalf("insert retailer request state: %v", err)
	}

	report, err := (&Store{DB: db, Now: func() time.Time { return now }}).Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	status := findRetailerRequestStatus(t, report.RetailerRequests, retailer)
	if status.NextRequestAt == nil || !status.NextRequestAt.Equal(nextRequestAt) {
		t.Fatalf("next request = %v, want %s", status.NextRequestAt, nextRequestAt)
	}
	if status.ConsecutiveChallengeFailures != 3 {
		t.Fatalf("challenge failures = %d, want 3", status.ConsecutiveChallengeFailures)
	}
	if status.LastFailureCode == nil || *status.LastFailureCode != "retailer_403" {
		t.Fatalf("last failure code = %v", status.LastFailureCode)
	}
	if !status.UpdatedAt.Equal(now) {
		t.Fatalf("updated at = %s, want %s", status.UpdatedAt, now)
	}

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal status report: %v", err)
	}
	var payload struct {
		RetailerRequests []map[string]any `json:"retailer_requests"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode status JSON: %v", err)
	}
	found := false
	for _, request := range payload.RetailerRequests {
		if request["retailer"] != retailer {
			continue
		}
		found = true
		for _, field := range []string{
			"retailer",
			"next_request_at",
			"consecutive_challenge_failures",
			"last_failure_code",
			"updated_at",
		} {
			if _, exists := request[field]; !exists {
				t.Fatalf("retailer request JSON omitted %q: %s", field, raw)
			}
		}
	}
	if !found {
		t.Fatalf("status JSON omitted retailer %q: %s", retailer, raw)
	}
}

func findRetailerRequestStatus(
	t *testing.T,
	statuses []RetailerRequestStatus,
	retailer string,
) RetailerRequestStatus {
	t.Helper()
	for _, status := range statuses {
		if status.Retailer == retailer {
			return status
		}
	}
	t.Fatalf("retailer request status %q not found", retailer)
	return RetailerRequestStatus{}
}
