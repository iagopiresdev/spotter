package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	retailerhelper "github.com/iagopiresdev/spotter/internal/retailer"
)

func (s *Store) AddSKU(ctx context.Context, input AddSKUInput) (SKURecord, error) {
	input.Retailer = strings.TrimSpace(input.Retailer)
	input.ExternalSKU = strings.TrimSpace(input.ExternalSKU)
	input.Label = strings.TrimSpace(input.Label)
	if _, err := productURL(input.Retailer, input.ExternalSKU); err != nil {
		return SKURecord{}, err
	}
	if input.Label == "" || utf8.RuneCountInString(input.Label) > 160 ||
		strings.IndexFunc(input.Label, unicode.IsControl) >= 0 {
		return SKURecord{}, invalidInput("label must contain 1 to 160 printable characters on one line")
	}
	if math.IsNaN(input.PriceCeilingUSD) || math.IsInf(input.PriceCeilingUSD, 0) ||
		input.PriceCeilingUSD < 0.01 || input.PriceCeilingUSD > 9_999_999_999.99 {
		return SKURecord{}, invalidInput("maximum price must be between $0.01 and $9,999,999,999.99")
	}
	if math.Abs(input.PriceCeilingUSD*100-math.Round(input.PriceCeilingUSD*100)) > 0.001 {
		return SKURecord{}, invalidInput("maximum price must use no more than two decimal places")
	}
	if s.DB == nil {
		return SKURecord{}, errors.New("operator: nil database")
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SKURecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var retailerID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM retailers WHERE slug = $1`, input.Retailer).Scan(&retailerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SKURecord{}, &DomainError{Code: "retailer_not_configured", Message: "retailer is not present in the database"}
		}
		return SKURecord{}, err
	}

	skuID, wasEnabled, exists, err := lockSKUForUpdate(ctx, tx, retailerID, input.ExternalSKU)
	if err != nil {
		return SKURecord{}, err
	}
	if !exists {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO sku_allowlist (
			    retailer_id, external_sku, label, enabled, auto_checkout,
			    price_ceiling_usd, updated_at
			)
			VALUES ($1, $2, $3, true, false, $4, now())
			ON CONFLICT (retailer_id, external_sku) DO NOTHING
			RETURNING id
		`, retailerID, input.ExternalSKU, input.Label, input.PriceCeilingUSD).Scan(&skuID)
		if errors.Is(err, sql.ErrNoRows) {
			skuID, wasEnabled, exists, err = lockSKUForUpdate(ctx, tx, retailerID, input.ExternalSKU)
			if err != nil {
				return SKURecord{}, err
			}
			if !exists {
				return SKURecord{}, errors.New("operator: allowlisted SKU disappeared during upsert")
			}
		} else if err != nil {
			return SKURecord{}, err
		}
	}
	if exists {
		if _, err := tx.ExecContext(ctx, `
			UPDATE sku_allowlist
			   SET label = $2,
			       enabled = true,
			       auto_checkout = false,
			       price_ceiling_usd = $3,
			       updated_at = now()
			 WHERE id = $1
		`, skuID, input.Label, input.PriceCeilingUSD); err != nil {
			return SKURecord{}, err
		}
		if !wasEnabled {
			if err := resetMonitorLifecycle(ctx, tx, skuID); err != nil {
				return SKURecord{}, err
			}
		}
	}
	if err := insertAudit(ctx, tx, s.actor(), "sku.upsert", skuID, map[string]any{
		"retailer":          input.Retailer,
		"external_sku":      input.ExternalSKU,
		"enabled":           true,
		"price_ceiling_usd": input.PriceCeilingUSD,
	}); err != nil {
		return SKURecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return SKURecord{}, err
	}
	return s.GetSKU(ctx, input.Retailer, input.ExternalSKU)
}

func (s *Store) SetSKUEnabled(ctx context.Context, retailer, externalSKU string, enabled bool) (SKURecord, error) {
	retailer = strings.TrimSpace(retailer)
	externalSKU = strings.TrimSpace(externalSKU)
	validationSKU := retailerValidationSKU(retailer)
	if enabled {
		validationSKU = externalSKU
	}
	if _, err := productURL(retailer, validationSKU); err != nil {
		return SKURecord{}, err
	}
	if s.DB == nil {
		return SKURecord{}, errors.New("operator: nil database")
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SKURecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var skuID int64
	var wasEnabled bool
	err = tx.QueryRowContext(ctx, `
		SELECT sku.id, sku.enabled
		  FROM sku_allowlist AS sku
		  JOIN retailers AS retailer ON retailer.id = sku.retailer_id
		 WHERE retailer.slug = $1
		   AND sku.external_sku = $2
		 FOR UPDATE OF sku
	`, retailer, externalSKU).Scan(&skuID, &wasEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return SKURecord{}, &DomainError{Code: "sku_not_found", Message: "retailer and SKU are not allowlisted"}
	}
	if err != nil {
		return SKURecord{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE sku_allowlist
		   SET enabled = $2,
		       auto_checkout = false,
		       updated_at = now()
		 WHERE id = $1
	`, skuID, enabled); err != nil {
		return SKURecord{}, err
	}
	if enabled && !wasEnabled {
		if err := resetMonitorLifecycle(ctx, tx, skuID); err != nil {
			return SKURecord{}, err
		}
	}
	action := "sku.disable"
	if enabled {
		action = "sku.enable"
	}
	if err := insertAudit(ctx, tx, s.actor(), action, skuID, map[string]any{
		"retailer":     retailer,
		"external_sku": externalSKU,
		"enabled":      enabled,
	}); err != nil {
		return SKURecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return SKURecord{}, err
	}
	return s.GetSKU(ctx, retailer, externalSKU)
}

func lockSKUForUpdate(
	ctx context.Context,
	tx *sql.Tx,
	retailerID int64,
	externalSKU string,
) (skuID int64, enabled bool, exists bool, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT id, enabled
		  FROM sku_allowlist
		 WHERE retailer_id = $1
		   AND external_sku = $2
		 FOR UPDATE
	`, retailerID, externalSKU).Scan(&skuID, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, false, nil
	}
	if err != nil {
		return 0, false, false, err
	}
	return skuID, enabled, true, nil
}

func resetMonitorLifecycle(ctx context.Context, tx *sql.Tx, skuID int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO monitor_state (sku_id, health, consecutive_failures, updated_at)
		VALUES ($1, 'pending', 0, now())
		ON CONFLICT (sku_id) DO UPDATE
		   SET health = 'pending',
		       last_attempt_at = NULL,
		       last_success_at = NULL,
		       last_observation_id = NULL,
		       last_failure_code = NULL,
		       consecutive_failures = 0,
		       next_poll_at = NULL,
		       last_trace_id = NULL,
		       last_known_price_usd = NULL,
		       last_known_status = NULL,
		       updated_at = now()
	`, skuID)
	return err
}

func (s *Store) ListSKUs(ctx context.Context, retailer string) ([]SKURecord, error) {
	retailer = strings.TrimSpace(retailer)
	if retailer != "" {
		if _, err := productURL(retailer, retailerValidationSKU(retailer)); err != nil {
			return nil, err
		}
	}
	return s.listSKUs(ctx, retailer, "")
}

func (s *Store) GetSKU(ctx context.Context, retailer, externalSKU string) (SKURecord, error) {
	rows, err := s.listSKUs(ctx, strings.TrimSpace(retailer), strings.TrimSpace(externalSKU))
	if err != nil {
		return SKURecord{}, err
	}
	if len(rows) == 0 {
		return SKURecord{}, &DomainError{Code: "sku_not_found", Message: "retailer and SKU are not allowlisted"}
	}
	return rows[0], nil
}

func (s *Store) listSKUs(ctx context.Context, retailer, externalSKU string) ([]SKURecord, error) {
	if s.DB == nil {
		return nil, errors.New("operator: nil database")
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT sku.id,
		       retailer.slug,
		       sku.external_sku,
		       sku.label,
		       sku.enabled,
		       sku.price_ceiling_usd,
		       COALESCE(retailer.rate_limit_hint, ''),
		       COALESCE(state.health, 'pending'),
		       latest.status,
		       latest.price_usd,
		       latest.ts,
		       latest.id,
		       state.last_observation_id,
		       state.last_attempt_at,
		       state.last_success_at,
		       state.last_failure_code,
		       COALESCE(state.consecutive_failures, 0),
		       state.next_poll_at,
		       state.last_trace_id
		  FROM sku_allowlist AS sku
		  JOIN retailers AS retailer ON retailer.id = sku.retailer_id
		  LEFT JOIN monitor_state AS state ON state.sku_id = sku.id
		  LEFT JOIN LATERAL (
		      SELECT observation.id, observation.status, observation.price_usd, observation.ts
		        FROM observations AS observation
		       WHERE observation.sku_id = sku.id
		       ORDER BY observation.id DESC
		       LIMIT 1
		  ) AS latest ON true
		 WHERE ($1 = '' OR retailer.slug = $1)
		   AND ($2 = '' OR sku.external_sku = $2)
		 ORDER BY CASE retailer.slug WHEN 'pokemoncenter_us' THEN 0 ELSE 1 END,
		          sku.label,
		          sku.id
	`, retailer, externalSKU)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []SKURecord
	for rows.Next() {
		record, err := scanSKU(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

type rowScanner interface {
	Scan(...any) error
}

func scanSKU(row rowScanner) (SKURecord, error) {
	var record SKURecord
	var ceiling, lastPrice sql.NullFloat64
	var lastStatus, failureCode, traceID sql.NullString
	var latestObservationID, monitorObservationID sql.NullInt64
	var observationAt, attemptAt, successAt, nextPollAt sql.NullTime
	err := row.Scan(
		&record.ID,
		&record.Retailer,
		&record.ExternalSKU,
		&record.Label,
		&record.Enabled,
		&ceiling,
		&record.PollInterval,
		&record.Health,
		&lastStatus,
		&lastPrice,
		&observationAt,
		&latestObservationID,
		&monitorObservationID,
		&attemptAt,
		&successAt,
		&failureCode,
		&record.ConsecutiveFailures,
		&nextPollAt,
		&traceID,
	)
	if err != nil {
		return SKURecord{}, err
	}
	record.PriceCeilingUSD = nullableFloat(ceiling)
	record.LastStatus = nullableString(lastStatus)
	record.LastPriceUSD = nullableFloat(lastPrice)
	record.LastObservationAt = nullableTime(observationAt)
	record.LatestObservationID = nullableInt64(latestObservationID)
	record.MonitorObservationID = nullableInt64(monitorObservationID)
	record.ObservationCertified = record.LatestObservationID != nil &&
		record.MonitorObservationID != nil &&
		*record.LatestObservationID == *record.MonitorObservationID
	record.LastAttemptAt = nullableTime(attemptAt)
	record.LastSuccessAt = nullableTime(successAt)
	record.LastFailureCode = nullableString(failureCode)
	record.NextPollAt = nullableTime(nextPollAt)
	record.LastTraceID = nullableString(traceID)
	return record, nil
}

func productURL(retailer, externalSKU string) (string, error) {
	url, err := retailerhelper.ProductURL(retailer, externalSKU)
	if err != nil {
		return "", invalidInput(err.Error())
	}
	return url, nil
}

func retailerValidationSKU(retailer string) string {
	if retailer == "target" {
		return "1"
	}
	return "AA"
}

func insertAudit(ctx context.Context, tx *sql.Tx, actor, action string, skuID int64, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO audit_log (
		    actor, action, subject_type, subject_id, redacted_payload_json
		)
		VALUES ($1, $2, 'sku_allowlist', $3, $4::jsonb)
	`, actor, action, fmt.Sprint(skuID), string(raw))
	return err
}

func (s *Store) actor() string {
	actor := strings.TrimSpace(strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return ' '
		}
		return char
	}, s.Actor))
	if actor == "" {
		return "operator"
	}
	runes := []rune(actor)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return actor
}

func invalidInput(message string) error {
	return &DomainError{Code: "invalid_input", Message: message}
}

func nullableString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func nullableFloat(value sql.NullFloat64) *float64 {
	if !value.Valid {
		return nil
	}
	return &value.Float64
}

func nullableTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	return &value.Time
}

func nullableInt64(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	return &value.Int64
}
