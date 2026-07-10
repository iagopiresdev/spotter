package eventbus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func markProcessed(ctx context.Context, tx *sql.Tx, consumerName string, eventID int64) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE event_log
		   SET processed_by = CASE
		       WHEN $1 = ANY(processed_by) THEN processed_by
		       ELSE array_append(processed_by, $1)
		   END
		 WHERE id = $2
	`, consumerName, eventID)
	if err != nil {
		return err
	}
	return requireOneRow(result, "mark event processed")
}

func requireOneRow(result sql.Result, operation string) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("eventbus: %s: %w", operation, err)
	}
	if rows != 1 {
		return fmt.Errorf("eventbus: %s affected %d rows", operation, rows)
	}
	return nil
}

func safeFailureCode(err error) string {
	code := "handler_failed"
	var coded FailureCoder
	if errors.As(err, &coded) {
		code = coded.FailureCode()
	}
	if code == "" || len(code) > 80 {
		return "handler_failed"
	}
	for _, char := range code {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' && char != '.' && char != '-' {
			return "handler_failed"
		}
	}
	return code
}

func pgTextArray(raw string) []string {
	if raw == "" || raw == "{}" {
		return nil
	}
	inner := strings.TrimPrefix(strings.TrimSuffix(raw, "}"), "{")
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.Trim(strings.TrimSpace(part), `"`)
		if part != "" {
			values = append(values, part)
		}
	}
	return values
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func validConsumerName(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for _, char := range name {
		if (char < 'a' || char > 'z') &&
			(char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') &&
			char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return true
}
