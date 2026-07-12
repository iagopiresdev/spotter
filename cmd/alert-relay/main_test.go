package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/internal/processhealth"
	"github.com/iagopiresdev/spotter/pkg/events"
)

func TestConfigFromEnvDefaultsToStdout(t *testing.T) {
	values := map[string]string{"DATABASE_URL": " postgres:///spotter "}
	cfg := configFromEnv(func(key string) string { return values[key] })
	if cfg.DSN != "postgres:///spotter" || cfg.Driver != "stdout" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.ConsumerName != alertConsumerName {
		t.Fatalf("consumer name = %q", cfg.ConsumerName)
	}
	if alertConsumerName != "spotter.alert-relay.v1" {
		t.Fatalf("consumer name = %q", cfg.ConsumerName)
	}
	if cfg.RetryThreshold != eventbus.DefaultRetryThreshold ||
		cfg.RetryBase != eventbus.DefaultRetryBase ||
		cfg.RetryMax != eventbus.DefaultRetryMax {
		t.Fatalf("retry defaults = threshold %d, base %s, max %s", cfg.RetryThreshold, cfg.RetryBase, cfg.RetryMax)
	}
}

func TestBuildNotifierRequiresKnownConfiguredDriver(t *testing.T) {
	for name, cfg := range map[string]config{
		"stdout writer": {Driver: "stdout"},
		"known driver":  {Driver: "webhook", Stdout: io.Discard},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := buildNotifier(cfg)
			if err == nil {
				t.Fatal("buildNotifier returned no error")
			}
			if code := relayFailureCode(t, err); !strings.HasPrefix(code, "alert_") {
				t.Fatalf("failure code = %q", code)
			}
		})
	}
}

func TestReadTelegramTokenUsesBoundedFile(t *testing.T) {
	directory := t.TempDir()
	validPath := filepath.Join(directory, "valid-token")
	writeTestFile(t, validPath, []byte("  12345:TEST_TOKEN_VALUE\n"))
	token, err := readTelegramToken(validPath)
	if err != nil {
		t.Fatalf("readTelegramToken: %v", err)
	}
	if token != "12345:TEST_TOKEN_VALUE" {
		t.Fatalf("token = %q", token)
	}

	tests := map[string]struct {
		path string
		raw  []byte
		want string
	}{
		"missing path": {want: "alert_telegram_token_file_missing"},
		"unavailable": {
			path: filepath.Join(directory, "does-not-exist"),
			want: "alert_telegram_token_file_unavailable",
		},
		"empty": {
			path: filepath.Join(directory, "empty-token"),
			raw:  []byte(" \n"),
			want: "alert_telegram_token_file_empty",
		},
		"invalid": {
			path: filepath.Join(directory, "invalid-token"),
			raw:  []byte("123:TEST TOKEN"),
			want: "alert_telegram_token_invalid",
		},
		"oversized": {
			path: filepath.Join(directory, "large-token"),
			raw:  bytes.Repeat([]byte("x"), int(maxTelegramTokenFileBytes+1)),
			want: "alert_telegram_token_file_too_large",
		},
		"non-regular": {
			path: directory,
			want: "alert_telegram_token_file_not_regular",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if test.path != "" && test.raw != nil {
				writeTestFile(t, test.path, test.raw)
			}
			_, err := readTelegramToken(test.path)
			if err == nil || relayFailureCode(t, err) != test.want {
				t.Fatalf("error = %v, want code %q", err, test.want)
			}
			exposesRaw := len(test.raw) > 0 && strings.Contains(err.Error(), string(test.raw))
			exposesPath := test.path != "" && strings.Contains(err.Error(), test.path)
			if exposesRaw || exposesPath {
				t.Fatalf("error exposed token file data: %v", err)
			}
		})
	}
}

func TestReadTelegramTokenRejectsGroupOrOtherPermissions(t *testing.T) {
	const token = "12345:TEST_TOKEN_VALUE"
	path := filepath.Join(t.TempDir(), "telegram-token")
	writeTestFile(t, path, []byte(token))
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod token file: %v", err)
	}
	_, err := readTelegramToken(path)
	if err == nil || relayFailureCode(t, err) != "alert_telegram_token_file_permissions" {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), path) {
		t.Fatalf("permission error exposed token file data: %v", err)
	}
}

func TestBuildTelegramNotifierDoesNotExposeToken(t *testing.T) {
	const token = "12345:TEST_TOKEN_VALUE"
	path := filepath.Join(t.TempDir(), "telegram-token")
	writeTestFile(t, path, []byte(token))
	_, err := buildNotifier(config{Driver: "telegram", TelegramTokenFile: path})
	if err == nil || relayFailureCode(t, err) != "alert_telegram_configuration_invalid" {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), path) {
		t.Fatalf("configuration error exposed token data: %v", err)
	}
}

func TestRunRequiresDatabaseURL(t *testing.T) {
	err := run(context.Background(), config{
		ConsumerName: alertConsumerName,
		Driver:       "stdout",
		Stdout:       io.Discard,
	}, slog.Default())
	if err == nil || relayFailureCode(t, err) != "alert_database_url_missing" {
		t.Fatalf("error = %v", err)
	}
}

func TestRunDurablyRetriesStockTransition(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping database: %v", err)
	}
	lockAlertProcessHealthTests(t, db)
	clearAlertProcessRuns(t, db)
	t.Cleanup(func() { clearAlertProcessRuns(t, db) })

	consumerName := "test.alert-relay." + uuid.NewString()
	externalSKU := "ALERT-RELAY-" + uuid.NewString()
	skuID := seedRelaySKU(t, db, externalSKU)
	var initialOffset int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM event_log`).Scan(&initialOffset); err != nil {
		t.Fatalf("read event head: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO consumer_offsets (consumer_name, last_event_id, last_event_id_fence)
		VALUES ($1, $2, $2)
	`, consumerName, initialOffset); err != nil {
		t.Fatalf("seed consumer offset: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM consumer_offsets WHERE consumer_name = $1`, consumerName)
	})

	var observationID int64
	if err := db.QueryRow(`
		INSERT INTO observations (sku_id, status, price_usd, raw_hash)
		VALUES ($1, 'in_stock', 39.99, $2)
		RETURNING id
	`, skuID, "alert-relay-"+uuid.NewString()).Scan(&observationID); err != nil {
		t.Fatalf("seed observation: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO monitor_state (
		    sku_id, health, last_attempt_at, last_success_at,
		    last_observation_id, consecutive_failures, last_trace_id
		)
		VALUES ($1, 'healthy', now(), now(), $2, 0, 'trace-alert-relay-test')
	`, skuID, observationID); err != nil {
		t.Fatalf("seed monitor state: %v", err)
	}
	var publishedID int64
	t.Cleanup(func() {
		if publishedID > 0 {
			_, _ = db.Exec(`DELETE FROM event_log WHERE id = $1`, publishedID)
		}
	})

	output := lockedBuffer{failuresRemaining: 1}
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, config{
			DSN:            dsn,
			ConsumerName:   consumerName,
			Driver:         "stdout",
			Stdout:         &output,
			Ready:          ready,
			RetryThreshold: 3,
			RetryBase:      50 * time.Millisecond,
			RetryMax:       50 * time.Millisecond,
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	var stopOnce sync.Once
	var stopErr error
	stopRelay := func() error {
		stopOnce.Do(func() {
			cancel()
			select {
			case stopErr = <-done:
			case <-time.After(3 * time.Second):
				stopErr = errors.New("relay did not stop")
			}
		})
		return stopErr
	}
	t.Cleanup(func() {
		if err := stopRelay(); err != nil {
			t.Errorf("relay cleanup: %v", err)
		}
	})
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not become ready")
	}
	var activeRuns int
	if err := db.QueryRow(`
		SELECT count(*)
		  FROM runtime_process_runs
		 WHERE process_name = $1
		   AND stopped_at IS NULL
	`, processhealth.ProcessAlertRelay).Scan(&activeRuns); err != nil {
		t.Fatalf("read ready process run: %v", err)
	}
	if activeRuns != 1 {
		t.Fatalf("active alert relay process runs = %d, want 1", activeRuns)
	}

	traceID := "trace-alert-relay-" + uuid.NewString()
	eventID := uuid.NewString()
	idempotencyKey := "alert-relay-test-" + eventID
	event := events.Event_StockTransition{
		EventId:        eventID,
		TsMs:           time.Now().UnixMilli(),
		TraceId:        traceID,
		IdempotencyKey: &idempotencyKey,
		Type:           "stock-transition",
		Retailer:       "pokemoncenter_us",
		ExternalSku:    externalSKU,
		From:           "out_of_stock",
		To:             "in_stock",
		PriceUsd:       floatPointer(39.99),
		ObservationId:  observationID,
	}
	raw, err := json.Marshal(event)
	if err != nil {
		cancel()
		t.Fatalf("marshal event: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		cancel()
		t.Fatalf("begin publish: %v", err)
	}
	publishedID, err = eventbus.Publish(context.Background(), tx, eventbus.Envelope{
		EventID:        event.EventId,
		Type:           event.Type,
		TsMs:           event.TsMs,
		TraceID:        event.TraceId,
		IdempotencyKey: event.IdempotencyKey,
		Payload:        raw,
	})
	if err != nil {
		_ = tx.Rollback()
		cancel()
		t.Fatalf("publish event: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit event: %v", err)
	}

	eventually(t, 5*time.Second, func() bool {
		var offset int64
		var processed bool
		err := db.QueryRow(`
			SELECT offsets.last_event_id, $1 = ANY(events.processed_by)
			  FROM consumer_offsets AS offsets
			  JOIN event_log AS events ON events.id = $2
			 WHERE offsets.consumer_name = $1
		`, consumerName, publishedID).Scan(&offset, &processed)
		return err == nil && offset == publishedID && processed &&
			strings.Contains(output.String(), externalSKU)
	})
	if output.WriteCount() < 2 {
		t.Fatalf("notifier writes = %d, want a failed attempt and retry", output.WriteCount())
	}

	if err := stopRelay(); err != nil {
		t.Fatalf("relay shutdown: %v", err)
	}
	var stopCode string
	if err := db.QueryRow(`
		SELECT stop_code
		  FROM runtime_process_runs
		 WHERE process_name = $1
		 ORDER BY id DESC
		 LIMIT 1
	`, processhealth.ProcessAlertRelay).Scan(&stopCode); err != nil {
		t.Fatalf("read stopped process run: %v", err)
	}
	if stopCode != "alert_relay_stopped" {
		t.Fatalf("alert relay stop code = %q", stopCode)
	}
}

func seedRelaySKU(t *testing.T, db *sql.DB, externalSKU string) int64 {
	t.Helper()
	var skuID int64
	if err := db.QueryRow(`
		INSERT INTO sku_allowlist (
		    retailer_id, external_sku, label, enabled, auto_checkout,
		    max_qty_per_drop, price_ceiling_usd
		)
		SELECT id, $1, 'Alert relay product', true, false, 1, 49.99
		  FROM retailers
		 WHERE slug = 'pokemoncenter_us'
		RETURNING id
	`, externalSKU).Scan(&skuID); err != nil {
		t.Fatalf("seed SKU: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM observations WHERE sku_id = $1`, skuID)
		_, _ = db.Exec(`DELETE FROM sku_allowlist WHERE id = $1`, skuID)
	})
	return skuID
}

func writeTestFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}
}

func relayFailureCode(t *testing.T, err error) string {
	t.Helper()
	var domainErr *relayDomainError
	if !errors.As(err, &domainErr) {
		t.Fatalf("error does not expose a stable failure code: %v", err)
	}
	return domainErr.FailureCode()
}

func eventually(t *testing.T, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition did not become true before timeout")
}

type lockedBuffer struct {
	mu                sync.Mutex
	buffer            bytes.Buffer
	failuresRemaining int
	writes            int
}

func (b *lockedBuffer) Write(raw []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writes++
	if b.failuresRemaining > 0 {
		b.failuresRemaining--
		return 0, errors.New("synthetic notifier failure")
	}
	return b.buffer.Write(raw)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func (b *lockedBuffer) WriteCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writes
}

func floatPointer(value float64) *float64 {
	return &value
}
