package operator

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/iagopiresdev/spotter/internal/alert"
	monitorstate "github.com/iagopiresdev/spotter/internal/monitor"
)

const (
	requiredConsumerStaleAfter = time.Minute
	deadLetterDegradedFor      = 15 * time.Minute
)

func (s *Store) Status(ctx context.Context) (StatusReport, error) {
	if s.DB == nil {
		return StatusReport{}, errors.New("operator: nil database")
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	skus, err := s.ListSKUs(ctx, "")
	if err != nil {
		return StatusReport{}, err
	}

	report := StatusReport{Status: "healthy", GeneratedAt: now, SKUs: skus}
	starting := false
	for i := range report.SKUs {
		sku := &report.SKUs[i]
		if !sku.Enabled {
			continue
		}
		report.EnabledSKUs++
		if sku.Health == "degraded" {
			report.DegradedSKUs++
			continue
		}
		if sku.Health == "pending" || sku.LastAttemptAt == nil {
			starting = true
			continue
		}
		if !sku.ObservationCertified {
			report.DegradedSKUs++
			continue
		}
		if monitorIsStale(*sku, now) {
			sku.Stale = true
			report.StaleSKUs++
		}
	}
	report.RetailerRequests, err = s.retailerRequestStatuses(ctx)
	if err != nil {
		return StatusReport{}, err
	}

	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM event_log`).Scan(&report.EventHeadID); err != nil {
		return StatusReport{}, err
	}
	requiredConsumerName := ""
	if report.EnabledSKUs > 0 {
		requiredConsumerName = s.requiredConsumer()
	}
	report.Consumers, err = s.consumerStatuses(ctx, report.EventHeadID, now, requiredConsumerName)
	if err != nil {
		return StatusReport{}, err
	}

	switch {
	case report.EnabledSKUs == 0:
		report.Status = "idle"
	case report.DegradedSKUs > 0 || report.StaleSKUs > 0 || consumersDegraded(report.Consumers):
		report.Status = "degraded"
	case starting:
		report.Status = "starting"
	}
	return report, nil
}

func (s *Store) retailerRequestStatuses(ctx context.Context) ([]RetailerRequestStatus, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT retailer.slug,
		       state.next_request_at,
		       state.consecutive_challenge_failures,
		       state.last_failure_code,
		       state.updated_at
		  FROM retailer_request_state AS state
		  JOIN retailers AS retailer ON retailer.id = state.retailer_id
		 ORDER BY CASE retailer.slug WHEN 'pokemoncenter_us' THEN 0 ELSE 1 END,
		          retailer.slug
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var statuses []RetailerRequestStatus
	for rows.Next() {
		var status RetailerRequestStatus
		var nextRequestAt sql.NullTime
		var failureCode sql.NullString
		if err := rows.Scan(
			&status.Retailer,
			&nextRequestAt,
			&status.ConsecutiveChallengeFailures,
			&failureCode,
			&status.UpdatedAt,
		); err != nil {
			return nil, err
		}
		status.NextRequestAt = nullableTime(nextRequestAt)
		status.LastFailureCode = nullableString(failureCode)
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return statuses, nil
}

func (s *Store) consumerStatuses(
	ctx context.Context,
	eventHead int64,
	now time.Time,
	requiredConsumerName string,
) ([]ConsumerStatus, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT consumer.consumer_name,
		       consumer.last_event_id,
		       GREATEST($1 - consumer.last_event_id, 0),
		       consumer.updated_at,
		       consumer.failing_event_id,
		       consumer.failure_count,
		       consumer.last_failure_code,
		       consumer.next_retry_at,
		       (SELECT COUNT(*)
		          FROM event_dead_letter AS dead
		         WHERE dead.consumer_name = consumer.consumer_name),
		       (SELECT MAX(dead.last_seen)
		          FROM event_dead_letter AS dead
		         WHERE dead.consumer_name = consumer.consumer_name)
		  FROM consumer_offsets AS consumer
		 ORDER BY consumer.consumer_name
	`, eventHead)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var consumers []ConsumerStatus
	requiredFound := false
	for rows.Next() {
		var status ConsumerStatus
		var failingEvent sql.NullInt64
		var failureCode sql.NullString
		var nextRetryAt sql.NullTime
		var lastDeadLetterAt sql.NullTime
		var updatedAt time.Time
		if err := rows.Scan(
			&status.Name,
			&status.LastEventID,
			&status.EventLag,
			&updatedAt,
			&failingEvent,
			&status.FailureCount,
			&failureCode,
			&nextRetryAt,
			&status.DeadLetters,
			&lastDeadLetterAt,
		); err != nil {
			return nil, err
		}
		if failingEvent.Valid {
			status.FailingEventID = &failingEvent.Int64
		}
		status.LastFailureCode = nullableString(failureCode)
		status.NextRetryAt = nullableTime(nextRetryAt)
		status.LastDeadLetterAt = nullableTime(lastDeadLetterAt)
		status.RecentDeadLetter = lastDeadLetterAt.Valid && now.Sub(lastDeadLetterAt.Time) <= deadLetterDegradedFor
		status.UpdatedAt = &updatedAt
		if requiredConsumerName != "" && status.Name == requiredConsumerName {
			status.Required = true
			status.Stale = now.Sub(updatedAt) > requiredConsumerStaleAfter
			requiredFound = true
		}
		consumers = append(consumers, status)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if requiredConsumerName != "" && !requiredFound {
		consumers = append(consumers, ConsumerStatus{
			Name:     requiredConsumerName,
			EventLag: eventHead,
			Required: true,
			Missing:  true,
		})
	}
	return consumers, nil
}

func (s *Store) requiredConsumer() string {
	if s.requiredConsumerName != "" {
		return s.requiredConsumerName
	}
	return alert.ConsumerName
}

func monitorIsStale(sku SKURecord, now time.Time) bool {
	if sku.LastAttemptAt == nil {
		return false
	}
	return monitorstate.IsStale(*sku.LastAttemptAt, sku.NextPollAt, sku.PollInterval, now)
}

func consumersDegraded(consumers []ConsumerStatus) bool {
	for _, consumer := range consumers {
		if consumer.Required && (consumer.Missing || consumer.Stale) {
			return true
		}
		if consumer.FailureCount > 0 || consumer.RecentDeadLetter {
			return true
		}
	}
	return false
}
