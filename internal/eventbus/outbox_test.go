package eventbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func testDSN(t *testing.T) string {
	t.Helper()
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn
	}
	t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	return ""
}

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testEvent(t *testing.T, traceID string, idempotencyKey *string) Envelope {
	t.Helper()
	return testEnvelope(t, "drop-detected", traceID, idempotencyKey, map[string]any{
		"retailer":          "target",
		"external_sku":      "test-sku",
		"url":               "https://example.com/product/test-sku",
		"price_usd":         24.99,
		"source":            "manual",
		"source_confidence": 1.0,
	})
}

type httpProductURLCases struct {
	Valid   []string `json:"valid"`
	Invalid []string `json:"invalid"`
}

func loadHTTPProductURLCases(t *testing.T) httpProductURLCases {
	t.Helper()
	raw, err := os.ReadFile("../../tests/events/http-product-url-cases.json")
	if err != nil {
		t.Fatalf("read HTTP product URL cases: %v", err)
	}
	var cases httpProductURLCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("decode HTTP product URL cases: %v", err)
	}
	return cases
}

func testEnvelope(t *testing.T, eventType, traceID string, idempotencyKey *string, domain map[string]any) Envelope {
	t.Helper()
	eventID := uuid.NewString()
	tsMs := time.Now().UnixMilli()
	payloadFields := map[string]any{
		"event_id":        eventID,
		"type":            eventType,
		"ts_ms":           tsMs,
		"trace_id":        traceID,
		"idempotency_key": idempotencyKey,
	}
	for key, value := range domain {
		payloadFields[key] = value
	}
	payload, err := json.Marshal(payloadFields)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return Envelope{
		EventID:        eventID,
		Type:           eventType,
		TsMs:           tsMs,
		TraceID:        traceID,
		IdempotencyKey: idempotencyKey,
		Payload:        payload,
	}
}

func publishEvent(t *testing.T, db *sql.DB, env Envelope) int64 {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin publish: %v", err)
	}
	id, err := Publish(context.Background(), tx, env)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("publish: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit publish: %v", err)
	}
	return id
}

func cleanupRows(t *testing.T, db *sql.DB, traceID string, consumerNames ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = db.ExecContext(ctx, `
			DELETE FROM event_dead_letter
			 WHERE event_id IN (SELECT id FROM event_log WHERE trace_id = $1)
		`, traceID)
		for _, name := range consumerNames {
			_, _ = db.ExecContext(ctx, `DELETE FROM consumer_offsets WHERE consumer_name = $1`, name)
		}
		_, _ = db.ExecContext(ctx, `DELETE FROM event_log WHERE trace_id = $1`, traceID)
	})
}

func TestCanonicalEnvelopeValidation(t *testing.T) {
	valid := testEvent(t, "trace-validation-"+uuid.NewString(), nil)
	if err := validateCanonicalEnvelope(valid); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(Envelope) Envelope
	}{
		{"invalid event id", func(env Envelope) Envelope { env.EventID = "not-a-uuid"; return env }},
		{"non-canonical event id", func(env Envelope) Envelope {
			env.EventID = "550e8400e29b41d4a716446655440000"
			return env
		}},
		{"mismatched type", func(env Envelope) Envelope { env.Type = "price-drop"; return env }},
		{"missing envelope field", func(env Envelope) Envelope {
			env.Payload = json.RawMessage(`{"event_id":"` + env.EventID + `"}`)
			return env
		}},
		{"non-object payload", func(env Envelope) Envelope { env.Payload = json.RawMessage(`[]`); return env }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateCanonicalEnvelope(test.mutate(valid)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestDomainValidationAcceptsEveryDeclaredEvent(t *testing.T) {
	key := "test-domain-" + uuid.NewString()
	tests := []struct {
		eventType string
		key       *string
		domain    map[string]any
	}{
		{"drop-detected", nil, map[string]any{"retailer": "target", "external_sku": nil, "url": "https://example.com/drop", "price_usd": nil, "source": "manual", "source_confidence": 1.0}},
		{"stock-transition", nil, map[string]any{"retailer": "target", "external_sku": "sku", "from": "out_of_stock", "to": "in_stock", "price_usd": 24.99, "proxy_id": nil, "observation_id": 1}},
		{"price-drop", nil, map[string]any{"retailer": "target", "external_sku": "sku", "from_price_usd": 29.99, "to_price_usd": 24.99, "observation_id": 1}},
		{"price-available", nil, map[string]any{"retailer": "target", "external_sku": "sku", "price_usd": 24.99, "observation_id": 1}},
		{"checkout-attempt-started", &key, map[string]any{"attempt_id": 1, "retailer": "target", "external_sku": "sku", "profile_id": 1, "proxy_id": 1, "dry_run": true}},
		{"checkout-attempt-succeeded", &key, map[string]any{"attempt_id": 1, "order_id": 1, "retailer": "target", "external_sku": "sku", "qty": 1, "total_usd": 24.99, "payment_method": "gift_card"}},
		{"checkout-attempt-failed", &key, map[string]any{"attempt_id": 1, "retailer": "target", "external_sku": "sku", "bucket_slug": "retailer_429", "classifier_version": "v1", "classifier_confidence": 1.0, "remediation_action": "rotate_proxy"}},
		{"retailer-auto-disabled", nil, map[string]any{"retailer": "target", "reason": "operator", "cooldown_s": 60}},
		{"captcha-kill-switch-tripped", nil, map[string]any{"retailer": "target", "success_rate_pct": 25.0, "window_hours": 1}},
		{"retry-scheduled", &key, map[string]any{"attempt_id": 1, "bucket_slug": "retailer_429", "next_attempt_at_ms": time.Now().Add(time.Minute).UnixMilli(), "escalation_action": "none"}},
	}
	for _, test := range tests {
		t.Run(test.eventType, func(t *testing.T) {
			env := testEnvelope(t, test.eventType, "trace-domain-"+uuid.NewString(), test.key, test.domain)
			if err := validateCanonicalEnvelope(env); err != nil {
				t.Fatalf("declared event rejected: %v", err)
			}
		})
	}
}

func TestDomainValidationAcceptsPokemonCenterUS(t *testing.T) {
	key := "test-pokemoncenter-" + uuid.NewString()
	env := testEnvelope(t, "stock-transition", "trace-pokemoncenter-"+uuid.NewString(), &key, map[string]any{
		"retailer":       "pokemoncenter_us",
		"external_sku":   "10-10377-109",
		"from":           "out_of_stock",
		"to":             "in_stock",
		"price_usd":      26.94,
		"proxy_id":       nil,
		"observation_id": 1,
	})
	if err := validateCanonicalEnvelope(env); err != nil {
		t.Fatalf("Pokemon Center event rejected: %v", err)
	}
}

func TestDomainValidationRejectsUndeclaredShapes(t *testing.T) {
	valid := testEvent(t, "trace-invalid-domain-"+uuid.NewString(), nil)
	tests := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"unsupported type", func(payload map[string]any) { payload["type"] = "unknown-event" }},
		{"missing domain field", func(payload map[string]any) { delete(payload, "url") }},
		{"undeclared field", func(payload map[string]any) { payload["secret"] = "must-not-pass" }},
		{"invalid confidence", func(payload map[string]any) { payload["source_confidence"] = 2.0 }},
		{"null required number", func(payload map[string]any) { payload["source_confidence"] = nil }},
		{"URL missing host", func(payload map[string]any) { payload["url"] = "https://:80" }},
		{"URL contains userinfo", func(payload map[string]any) { payload["url"] = "https://user@example.com/item" }},
		{"URL has unsupported scheme", func(payload map[string]any) { payload["url"] = "file:///tmp/item" }},
		{"URL has numeric terminal label", func(payload map[string]any) { payload["url"] = "https://example.999/item" }},
		{"URL has invalid dotted numeric host", func(payload map[string]any) { payload["url"] = "https://999.999.999.999/item" }},
		{"URL has invalid port", func(payload map[string]any) { payload["url"] = "https://example.com:99999/item" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var payload map[string]any
			if err := json.Unmarshal(valid.Payload, &payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			test.mutate(payload)
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			env := valid
			env.Payload = raw
			if payloadType, ok := payload["type"].(string); ok {
				env.Type = payloadType
			}
			if err := validateCanonicalEnvelope(env); err == nil {
				t.Fatal("invalid domain event was accepted")
			}
		})
	}
}

func TestDomainValidationRejectsNullRequiredBoolean(t *testing.T) {
	key := "test-null-boolean-" + uuid.NewString()
	env := testEnvelope(t, "checkout-attempt-started", "trace-null-boolean-"+uuid.NewString(), &key, map[string]any{
		"attempt_id":   1,
		"retailer":     "target",
		"external_sku": "sku",
		"profile_id":   1,
		"proxy_id":     1,
		"dry_run":      nil,
	})
	if err := validateCanonicalEnvelope(env); err == nil {
		t.Fatal("required boolean accepted JSON null")
	}
}

func TestHTTPProductURLContract(t *testing.T) {
	cases := loadHTTPProductURLCases(t)
	for _, validURL := range cases.Valid {
		t.Run("valid "+validURL, func(t *testing.T) {
			if err := validateHTTPProductURL(validURL); err != nil {
				t.Fatalf("valid URL rejected: %v", err)
			}
		})
	}

	for _, invalidURL := range cases.Invalid {
		t.Run("invalid "+invalidURL, func(t *testing.T) {
			if err := validateHTTPProductURL(invalidURL); err == nil {
				t.Fatal("invalid URL accepted")
			}
		})
	}
}

func TestPublishRequiresTransaction(t *testing.T) {
	if _, err := Publish(context.Background(), nil, testEvent(t, "trace-nil-tx", nil)); err == nil {
		t.Fatal("expected nil transaction to be rejected")
	}
}

func TestDatabaseRejectsUndeclaredEventShape(t *testing.T) {
	db := openDB(t)
	env := testEvent(t, "trace-db-shape-"+uuid.NewString(), nil)
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	payload["undeclared"] = true
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
	`, env.Type, string(raw), env.IdempotencyKey, env.TraceID); err == nil {
		t.Fatal("database accepted an undeclared event field")
	}
}

func TestDatabaseRejectsNullRequiredScalar(t *testing.T) {
	db := openDB(t)
	env := testEvent(t, "trace-db-null-"+uuid.NewString(), nil)
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	payload["source_confidence"] = nil
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
	`, env.Type, string(raw), env.IdempotencyKey, env.TraceID); err == nil {
		t.Fatal("database accepted JSON null for a required scalar")
	}
}

func TestDatabaseRejectsMalformedPriceAvailableEnvelope(t *testing.T) {
	db := openDB(t)
	traceID := "trace-db-price-available-" + uuid.NewString()
	env := testEnvelope(t, "price-available", traceID, nil, map[string]any{
		"retailer":       "pokemoncenter_us",
		"external_sku":   "PRICE-AVAILABLE-TEST",
		"price_usd":      19.99,
		"observation_id": 1,
	})
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	payload["event_id"] = "not-a-uuid"
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
		VALUES ($1, $2::jsonb, $3, $4)
	`, env.Type, string(raw), env.IdempotencyKey, env.TraceID); err == nil {
		t.Fatal("database accepted malformed price-available event UUID")
	}
}

func TestDatabaseRejectsInvalidEventURLs(t *testing.T) {
	db := openDB(t)
	cases := loadHTTPProductURLCases(t)
	for _, validURL := range cases.Valid {
		t.Run("valid "+validURL, func(t *testing.T) {
			var accepted bool
			if err := db.QueryRow(`SELECT spotter_jsonb_url_valid(to_jsonb($1::TEXT))`, validURL).Scan(&accepted); err != nil {
				t.Fatalf("validate URL in database: %v", err)
			}
			if !accepted {
				t.Fatal("database rejected valid event URL")
			}
		})
	}
	for _, invalidURL := range cases.Invalid {
		t.Run(invalidURL, func(t *testing.T) {
			var accepted bool
			err := db.QueryRow(`SELECT spotter_jsonb_url_valid(to_jsonb($1::TEXT))`, invalidURL).Scan(&accepted)
			if strings.ContainsRune(invalidURL, '\x00') {
				if err == nil {
					t.Fatal("PostgreSQL unexpectedly represented a NUL-containing text URL")
				}
			} else if err != nil {
				t.Fatalf("validate URL in database: %v", err)
			} else if accepted {
				t.Fatal("database URL validator accepted invalid event URL")
			}
			env := testEvent(t, "trace-db-url-"+uuid.NewString(), nil)
			var payload map[string]any
			if err := json.Unmarshal(env.Payload, &payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			payload["url"] = invalidURL
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			if _, err := db.Exec(`
				INSERT INTO event_log (type, payload_json, idempotency_key, trace_id)
				VALUES ($1, $2::jsonb, $3, $4)
			`, env.Type, string(raw), env.IdempotencyKey, env.TraceID); err == nil {
				t.Fatalf("database accepted invalid event URL %q", invalidURL)
			}
		})
	}
}

func TestPublishIdempotencyAndCollision(t *testing.T) {
	db := openDB(t)
	key := "test-idempotency-" + uuid.NewString()
	traceID := "trace-idempotency-" + uuid.NewString()
	env := testEvent(t, traceID, &key)
	cleanupRows(t, db, traceID)

	first := publishEvent(t, db, env)
	second := publishEvent(t, db, env)
	if first != second {
		t.Fatalf("idempotent publish returned different ids: %d and %d", first, second)
	}

	var changed map[string]any
	if err := json.Unmarshal(env.Payload, &changed); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	changed["price_usd"] = 19.99
	payload, err := json.Marshal(changed)
	if err != nil {
		t.Fatalf("marshal changed payload: %v", err)
	}
	colliding := env
	colliding.Payload = payload
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin collision publish: %v", err)
	}
	_, err = Publish(context.Background(), tx, colliding)
	_ = tx.Rollback()
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict, got %v", err)
	}
}

func TestPublishSerializesEventIDsUntilCommit(t *testing.T) {
	db := openDB(t)
	firstTrace := "trace-publish-order-first-" + uuid.NewString()
	secondTrace := "trace-publish-order-second-" + uuid.NewString()
	cleanupRows(t, db, firstTrace)
	cleanupRows(t, db, secondTrace)

	firstTx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin first publish: %v", err)
	}
	t.Cleanup(func() { _ = firstTx.Rollback() })
	firstID, err := Publish(context.Background(), firstTx, testEvent(t, firstTrace, nil))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}

	secondTx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin second publish: %v", err)
	}
	t.Cleanup(func() { _ = secondTx.Rollback() })
	type publishResult struct {
		id  int64
		err error
	}
	resultCh := make(chan publishResult, 1)
	secondEnv := testEvent(t, secondTrace, nil)
	go func() {
		id, err := Publish(context.Background(), secondTx, secondEnv)
		resultCh <- publishResult{id: id, err: err}
	}()

	select {
	case result := <-resultCh:
		_ = secondTx.Rollback()
		_ = firstTx.Rollback()
		t.Fatalf("second publish passed the commit-order lock early: id=%d err=%v", result.id, result.err)
	case <-time.After(200 * time.Millisecond):
	}
	var sequenceValue int64
	if err := db.QueryRow(`SELECT last_value FROM event_log_id_seq`).Scan(&sequenceValue); err != nil {
		t.Fatalf("read event sequence: %v", err)
	}
	if sequenceValue != firstID {
		t.Fatalf("second transaction allocated id %d before obtaining publish lock; want %d", sequenceValue, firstID)
	}
	if err := firstTx.Commit(); err != nil {
		t.Fatalf("commit first publish: %v", err)
	}

	var second publishResult
	select {
	case second = <-resultCh:
	case <-time.After(2 * time.Second):
		t.Fatal("second publish did not continue after first commit")
	}
	if second.err != nil {
		t.Fatalf("second publish: %v", second.err)
	}
	if err := secondTx.Commit(); err != nil {
		t.Fatalf("commit second publish: %v", err)
	}
	if second.id <= firstID {
		t.Fatalf("event IDs are not commit ordered: first=%d second=%d", firstID, second.id)
	}
}
