package operator

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/iagopiresdev/spotter/internal/alert"
	monitorstate "github.com/iagopiresdev/spotter/internal/monitor"
	"github.com/iagopiresdev/spotter/internal/processhealth"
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
	report.Processes, err = s.processStatuses(ctx, now)
	if err != nil {
		return StatusReport{}, err
	}

	switch {
	case report.EnabledSKUs == 0:
		report.Status = "idle"
	case report.DegradedSKUs > 0 || report.StaleSKUs > 0 || consumersDegraded(report.Consumers) || processesDegraded(report.Processes):
		report.Status = "degraded"
	case starting:
		report.Status = "starting"
	}
	return report, nil
}

func (s *Store) processStatuses(ctx context.Context, now time.Time) ([]ProcessStatus, error) {
	rows, err := s.DB.QueryContext(ctx, `
		WITH process_names (process_name, display_order) AS (
		    VALUES ($1::text, 0), ($2::text, 1)
		), summaries AS (
		    SELECT process_name,
		           count(*) AS start_count,
		           count(*) FILTER (WHERE unclean_restart) AS unclean_restart_count
		      FROM runtime_process_runs
		     GROUP BY process_name
		), latest AS (
		    SELECT DISTINCT ON (process_name)
		           process_name, instance_id, unclean_restart,
		           started_at, last_heartbeat_at, stopped_at, stop_code
		      FROM runtime_process_runs
		     ORDER BY process_name, id DESC
		)
		SELECT names.process_name,
		       COALESCE(summaries.start_count, 0),
		       GREATEST(COALESCE(summaries.start_count, 0) - 1, 0),
		       COALESCE(summaries.unclean_restart_count, 0),
		       latest.instance_id,
		       COALESCE(latest.unclean_restart, false),
		       latest.started_at,
		       latest.last_heartbeat_at,
		       latest.stopped_at,
		       latest.stop_code
		  FROM process_names AS names
		  LEFT JOIN summaries USING (process_name)
		  LEFT JOIN latest USING (process_name)
		 ORDER BY names.display_order
	`, processhealth.ProcessTracker, processhealth.ProcessAlertRelay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	statuses := make([]ProcessStatus, 0, 2)
	for rows.Next() {
		var status ProcessStatus
		var instanceID sql.NullString
		var startedAt sql.NullTime
		var lastHeartbeatAt sql.NullTime
		var stoppedAt sql.NullTime
		var stopCode sql.NullString
		if err := rows.Scan(
			&status.Name,
			&status.StartCount,
			&status.RestartCount,
			&status.UncleanRestartCount,
			&instanceID,
			&status.UncleanRestart,
			&startedAt,
			&lastHeartbeatAt,
			&stoppedAt,
			&stopCode,
		); err != nil {
			return nil, err
		}
		status.InstanceID = nullableString(instanceID)
		status.StartedAt = nullableTime(startedAt)
		status.LastHeartbeatAt = nullableTime(lastHeartbeatAt)
		status.StoppedAt = nullableTime(stoppedAt)
		status.StopCode = nullableString(stopCode)
		status.Missing = !startedAt.Valid || stoppedAt.Valid
		switch {
		case !startedAt.Valid:
			status.StopState = "never_started"
		case stoppedAt.Valid:
			status.StopState = "stopped"
		default:
			status.StopState = "running"
			status.Stale = !lastHeartbeatAt.Valid || now.Sub(lastHeartbeatAt.Time) > processhealth.StaleAfter
		}
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return statuses, nil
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

func processesDegraded(processes []ProcessStatus) bool {
	for _, process := range processes {
		if process.Missing || process.Stale {
			return true
		}
	}
	return false
}
