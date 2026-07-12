// Package operator owns Spotter's single-operator control-plane behavior.
package operator

import (
	"database/sql"
	"fmt"
	"time"
)

// Store reads and mutates operator-visible state in Postgres.
type Store struct {
	DB                   *sql.DB
	Actor                string
	Now                  func() time.Time
	requiredConsumerName string
}

// DomainError gives CLI callers a stable, automation-friendly failure code.
type DomainError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *DomainError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// SKURecord is the operator view of one allowlisted product and its latest
// persisted monitoring state.
type SKURecord struct {
	ID                   int64      `json:"id"`
	Retailer             string     `json:"retailer"`
	ExternalSKU          string     `json:"external_sku"`
	Label                string     `json:"label"`
	Enabled              bool       `json:"enabled"`
	PriceCeilingUSD      *float64   `json:"price_ceiling_usd"`
	PollInterval         string     `json:"poll_interval"`
	Health               string     `json:"health"`
	LastStatus           *string    `json:"last_status"`
	LastPriceUSD         *float64   `json:"last_price_usd"`
	LastObservationAt    *time.Time `json:"last_observation_at"`
	LatestObservationID  *int64     `json:"latest_observation_id"`
	MonitorObservationID *int64     `json:"monitor_observation_id"`
	ObservationCertified bool       `json:"observation_certified"`
	LastAttemptAt        *time.Time `json:"last_attempt_at"`
	LastSuccessAt        *time.Time `json:"last_success_at"`
	LastFailureCode      *string    `json:"last_failure_code"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	NextPollAt           *time.Time `json:"next_poll_at"`
	LastTraceID          *string    `json:"last_trace_id"`
	Stale                bool       `json:"stale"`
}

type AddSKUInput struct {
	Retailer        string
	ExternalSKU     string
	Label           string
	PriceCeilingUSD float64
}

type Handoff struct {
	Retailer        string   `json:"retailer"`
	ExternalSKU     string   `json:"external_sku"`
	Label           string   `json:"label"`
	ProductURL      string   `json:"product_url,omitempty"`
	Status          *string  `json:"status"`
	ObservedPrice   *float64 `json:"observed_price_usd"`
	PriceCeilingUSD *float64 `json:"price_ceiling_usd"`
	Ready           bool     `json:"ready"`
	Reason          string   `json:"reason"`
}

type ConsumerStatus struct {
	Name             string     `json:"name"`
	LastEventID      int64      `json:"last_event_id"`
	EventLag         int64      `json:"event_lag"`
	UpdatedAt        *time.Time `json:"updated_at"`
	FailingEventID   *int64     `json:"failing_event_id"`
	FailureCount     int        `json:"failure_count"`
	LastFailureCode  *string    `json:"last_failure_code"`
	NextRetryAt      *time.Time `json:"next_retry_at"`
	DeadLetters      int64      `json:"dead_letters"`
	LastDeadLetterAt *time.Time `json:"last_dead_letter_at"`
	RecentDeadLetter bool       `json:"recent_dead_letter"`
	Required         bool       `json:"required"`
	Missing          bool       `json:"missing"`
	Stale            bool       `json:"stale"`
}

// RetailerRequestStatus is the persisted retailer-wide pacing and challenge
// state exposed to the operator.
type RetailerRequestStatus struct {
	Retailer                     string     `json:"retailer"`
	NextRequestAt                *time.Time `json:"next_request_at"`
	ConsecutiveChallengeFailures int        `json:"consecutive_challenge_failures"`
	LastFailureCode              *string    `json:"last_failure_code"`
	UpdatedAt                    time.Time  `json:"updated_at"`
}

// ProcessStatus summarizes durable start history and the latest health state
// for one required runtime process.
type ProcessStatus struct {
	Name                string     `json:"name"`
	InstanceID          *string    `json:"instance_id"`
	StartCount          int64      `json:"start_count"`
	RestartCount        int64      `json:"restart_count"`
	UncleanRestartCount int64      `json:"unclean_restart_count"`
	UncleanRestart      bool       `json:"unclean_restart"`
	StartedAt           *time.Time `json:"started_at"`
	LastHeartbeatAt     *time.Time `json:"last_heartbeat_at"`
	StopState           string     `json:"stop_state"`
	StoppedAt           *time.Time `json:"stopped_at"`
	StopCode            *string    `json:"stop_code"`
	Missing             bool       `json:"missing"`
	Stale               bool       `json:"stale"`
}

type StatusReport struct {
	Status           string                  `json:"status"`
	GeneratedAt      time.Time               `json:"generated_at"`
	EnabledSKUs      int                     `json:"enabled_skus"`
	EventHeadID      int64                   `json:"event_head_id"`
	SKUs             []SKURecord             `json:"skus"`
	RetailerRequests []RetailerRequestStatus `json:"retailer_requests"`
	Processes        []ProcessStatus         `json:"processes"`
	Consumers        []ConsumerStatus        `json:"consumers"`
	DegradedSKUs     int                     `json:"degraded_skus"`
	StaleSKUs        int                     `json:"stale_skus"`
}
