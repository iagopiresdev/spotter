package tracker

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func cleanupSeedSKUFixture(t *testing.T, db *sql.DB, skuID int64, externalSKU string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Errorf("begin SKU fixture cleanup: %v", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var lockedID int64
	err = tx.QueryRowContext(ctx, `
		SELECT id
		  FROM sku_allowlist
		 WHERE id = $1
		 FOR UPDATE
	`, skuID).Scan(&lockedID)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		t.Errorf("lock SKU fixture %d for cleanup: %v", skuID, err)
		return
	}

	steps := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name: "dead letters",
			query: `
				DELETE FROM event_dead_letter
				 WHERE event_id IN (
					SELECT id FROM event_log WHERE payload_json->>'external_sku' = $1
				 )
			`,
			args: []any{externalSKU},
		},
		{
			name:  "events",
			query: `DELETE FROM event_log WHERE payload_json->>'external_sku' = $1`,
			args:  []any{externalSKU},
		},
		{
			name:  "observations",
			query: `DELETE FROM observations WHERE sku_id = $1`,
			args:  []any{skuID},
		},
		{
			name:  "allowlist row",
			query: `DELETE FROM sku_allowlist WHERE id = $1`,
			args:  []any{skuID},
		},
	}
	for _, step := range steps {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			t.Errorf("delete SKU fixture %s for %d: %v", step.name, skuID, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		t.Errorf("commit SKU fixture cleanup for %d: %v", skuID, err)
	}
}

func TestSeedSKUFixtureCleanupSerializesConcurrentObservation(t *testing.T) {
	db := openDB(t)
	t.Cleanup(func() { _ = db.Close() })

	writerReady := make(chan struct{})
	writerDone := make(chan error, 1)
	var skuID int64
	t.Run("fixture", func(t *testing.T) {
		sku := seedSKU(t, db, "test-concurrent-fixture-cleanup", "pokemoncenter_us")
		skuID = sku.ID
		go func() {
			tx, err := db.BeginTx(context.Background(), nil)
			if err != nil {
				close(writerReady)
				writerDone <- err
				return
			}
			if _, err = tx.Exec(`
				INSERT INTO observations (sku_id, status, raw_hash)
				VALUES ($1, 'out_of_stock', 'concurrent-fixture-cleanup')
			`, sku.ID); err != nil {
				_ = tx.Rollback()
				close(writerReady)
				writerDone <- err
				return
			}
			close(writerReady)
			time.Sleep(50 * time.Millisecond)
			writerDone <- tx.Commit()
		}()
		<-writerReady
	})

	if err := <-writerDone; err != nil {
		t.Fatalf("concurrent fixture writer: %v", err)
	}
	var remaining int
	if err := db.QueryRow(`
		SELECT count(*)
		  FROM sku_allowlist
		 WHERE id = $1
	`, skuID).Scan(&remaining); err != nil {
		t.Fatalf("count cleaned fixture: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("remaining fixture rows = %d, want 0", remaining)
	}
}
