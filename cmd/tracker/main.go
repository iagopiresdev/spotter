// Command tracker starts the Go poll mesh.
//
// It loads sku_allowlist rows for the target retailer (v2 scope), builds a
// DirectPool (Milestone 1 default; provider adapters land in Milestone 5),
// and runs the scheduler until SIGINT.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/internal/tracker"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres:///spotter_dev?host=/tmp"
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Error("open db", "err", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		log.Error("ping db", "err", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	skus, err := loadTargetSKUs(ctx, db)
	if err != nil {
		log.Error("load skus", "err", err)
		os.Exit(1)
	}
	if len(skus) == 0 {
		log.Warn("no skus in allowlist; sleeping until signal")
		<-ctx.Done()
		return
	}

	apiKey := getenvOr("TARGET_REDSKY_KEY", "")
	if apiKey == "" {
		log.Error("TARGET_REDSKY_KEY not set — tracker cannot poll Redsky without a key")
		os.Exit(2)
	}
	storeID := getenvOr("TARGET_STORE_ID", "2069")
	userAgent := getenvOr("TARGET_USER_AGENT", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

	pool := proxy.NewDirectPool(10 * time.Second)
	defer pool.Close()

	sched := &tracker.Scheduler{
		DB:       db,
		Pool:     pool,
		Fetcher:  &tracker.TargetFetcher{APIKey: apiKey, StoreID: storeID, UserAgent: userAgent},
		Interval: 8 * time.Second,
		Jitter:   2 * time.Second,
	}

	log.Info("tracker starting", "sku_count", len(skus), "interval_s", 8, "jitter_s", 2)
	if err := sched.Run(ctx, skus); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("scheduler exited", "err", err)
		os.Exit(1)
	}
	log.Info("tracker stopped")
}

func loadTargetSKUs(ctx context.Context, db *sql.DB) ([]tracker.SKU, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT s.id, s.retailer_id, r.slug, s.external_sku, s.label
		  FROM sku_allowlist s
		  JOIN retailers r ON r.id = s.retailer_id
		 WHERE r.slug = 'target'
		 ORDER BY s.id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tracker.SKU
	for rows.Next() {
		var s tracker.SKU
		if err := rows.Scan(&s.ID, &s.RetailerID, &s.Retailer, &s.ExternalID, &s.Label); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func getenvOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
