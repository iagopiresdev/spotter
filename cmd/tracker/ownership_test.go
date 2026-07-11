package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

func TestTrackerOwnershipRejectsSecondOwner(t *testing.T) {
	db := trackerOwnershipTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("acquire first ownership: %v", err)
	}
	t.Cleanup(func() { _ = first.Release() })

	second, err := acquireTrackerOwnership(ctx, db)
	if second != nil {
		_ = second.Release()
		t.Fatal("second acquisition returned ownership")
	}
	if !errors.Is(err, errTrackerAlreadyRunning) {
		t.Fatalf("second acquisition error = %v, want %v", err, errTrackerAlreadyRunning)
	}
	if err.Error() != "tracker_already_running" {
		t.Fatalf("second acquisition error = %q", err)
	}
}

func TestTrackerOwnershipCanBeReacquiredAfterRelease(t *testing.T) {
	db := trackerOwnershipTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("acquire first ownership: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release first ownership: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release first ownership again: %v", err)
	}

	second, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("reacquire ownership: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("release second ownership: %v", err)
	}
}

func TestTrackerOwnershipCheckUsesOwningSession(t *testing.T) {
	db := trackerOwnershipTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ownership, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("acquire ownership: %v", err)
	}
	if err := ownership.Check(ctx); err != nil {
		t.Fatalf("check healthy ownership: %v", err)
	}
	canceled, cancelCheck := context.WithCancel(context.Background())
	cancelCheck()
	if err := ownership.Check(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("check canceled context error = %v, want %v", err, context.Canceled)
	}
	if err := ownership.Check(ctx); err != nil {
		t.Fatalf("check ownership after canceled check: %v", err)
	}
	if err := ownership.Release(); err != nil {
		t.Fatalf("release ownership: %v", err)
	}
	if err := ownership.Check(ctx); !errors.Is(err, errTrackerOwnershipReleased) {
		t.Fatalf("check released ownership error = %v, want %v", err, errTrackerOwnershipReleased)
	}

	lost, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("acquire ownership for closed session: %v", err)
	}
	if err := discardTrackerOwnershipSession(lost.conn); err != nil {
		t.Fatalf("close owning session: %v", err)
	}
	if err := lost.Check(ctx); err == nil {
		t.Fatal("check closed ownership session returned nil")
	}
	if err := lost.Release(); err == nil {
		t.Fatal("release closed ownership session returned nil")
	}

	replacement, err := acquireTrackerOwnership(ctx, db)
	if err != nil {
		t.Fatalf("acquire ownership after session loss: %v", err)
	}
	if err := replacement.Release(); err != nil {
		t.Fatalf("release replacement ownership: %v", err)
	}
}

func TestTrackerOwnershipHandlesCanceledContextAndInvalidDatabases(t *testing.T) {
	db := trackerOwnershipTestDB(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if ownership, err := acquireTrackerOwnership(canceled, db); ownership != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled acquisition ownership=%v error=%v", ownership, err)
	}

	if ownership, err := acquireTrackerOwnership(context.Background(), nil); ownership != nil || err == nil {
		t.Fatalf("nil database acquisition ownership=%v error=%v", ownership, err)
	}

	closed, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatalf("open database for closed handle test: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close database handle: %v", err)
	}
	if ownership, err := acquireTrackerOwnership(context.Background(), closed); ownership != nil || err == nil {
		t.Fatalf("closed database acquisition ownership=%v error=%v", ownership, err)
	}

	var nilOwnership *trackerOwnership
	if err := nilOwnership.Check(context.Background()); !errors.Is(err, errTrackerOwnershipReleased) {
		t.Fatalf("check nil ownership error = %v, want %v", err, errTrackerOwnershipReleased)
	}
	if err := nilOwnership.Release(); err != nil {
		t.Fatalf("release nil ownership: %v", err)
	}
}

func trackerOwnershipTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required for Postgres-backed tests; run make verify")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping database: %v", err)
	}
	return db
}
