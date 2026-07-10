// Command tracker starts the Go poll mesh.
//
// It loads supported sku_allowlist rows, builds a DirectPool, and runs the
// Pokemon Center US primary monitor plus the Target secondary monitor until a
// signal stops the process.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/internal/tracker"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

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

	skus, err := loadTrackedSKUs(ctx, db)
	if err != nil {
		log.Error("load skus", "err", err)
		os.Exit(1)
	}
	if len(skus) == 0 {
		log.Warn("no skus in allowlist; sleeping until signal")
		<-ctx.Done()
		return
	}

	fetcher, err := buildRetailerFetcher(skus, os.Getenv, db)
	if err != nil {
		log.Error("configure retailer fetchers", "err", err)
		os.Exit(2)
	}

	pool := proxy.NewDirectPool(10 * time.Second)
	defer pool.Close()

	sched := &tracker.Scheduler{
		DB:         db,
		Pool:       pool,
		Fetcher:    fetcher,
		Interval:   30 * time.Second,
		Jitter:     3 * time.Second,
		MaxBackoff: 15 * time.Minute,
	}

	primaryRetailer := "target"
	if hasRetailer(skus, "pokemoncenter_us") {
		primaryRetailer = "pokemoncenter_us"
	}
	log.Info("tracker starting", "sku_count", len(skus), "primary_retailer", primaryRetailer)
	if err := sched.Run(ctx, skus); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("scheduler exited", "err", err)
		os.Exit(1)
	}
	log.Info("tracker stopped")
}

func loadTrackedSKUs(ctx context.Context, db *sql.DB) ([]tracker.SKU, error) {
	rows, err := db.QueryContext(ctx, `
			SELECT s.id, s.retailer_id, r.slug, s.external_sku, s.label,
			       COALESCE(r.rate_limit_hint, '')
			  FROM sku_allowlist s
			  JOIN retailers r ON r.id = s.retailer_id
				 WHERE r.slug IN ('pokemoncenter_us', 'target')
				   AND s.enabled
			 ORDER BY CASE r.slug WHEN 'pokemoncenter_us' THEN 0 ELSE 1 END, s.id
		`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tracker.SKU
	for rows.Next() {
		var s tracker.SKU
		var rateLimitHint string
		if err := rows.Scan(&s.ID, &s.RetailerID, &s.Retailer, &s.ExternalID, &s.Label, &rateLimitHint); err != nil {
			return nil, err
		}
		interval, err := pollInterval(s.Retailer, rateLimitHint)
		if err != nil {
			return nil, err
		}
		s.PollInterval = interval
		out = append(out, s)
	}
	return out, rows.Err()
}

func buildRetailerFetcher(skus []tracker.SKU, lookup func(string) string, db *sql.DB) (tracker.Fetcher, error) {
	fetchers := make(map[string]tracker.Fetcher, 2)
	if hasRetailer(skus, "pokemoncenter_us") {
		pokemonCenter := &tracker.PokemonCenterFetcher{
			UserAgent: getenvWith(lookup, "POKEMONCENTER_US_USER_AGENT", defaultUserAgent),
		}
		if db != nil {
			pokemonCenter.BeforeRequest = func(ctx context.Context, sku tracker.SKU) error {
				return tracker.CheckSKUActive(ctx, db, sku)
			}
		}
		fetchers["pokemoncenter_us"] = pokemonCenter
	}
	if hasRetailer(skus, "target") {
		apiKey := lookup("TARGET_REDSKY_KEY")
		if apiKey == "" {
			return nil, errors.New("TARGET_REDSKY_KEY is required when Target SKUs are allowlisted")
		}
		fetchers["target"] = &tracker.TargetFetcher{
			APIKey:    apiKey,
			StoreID:   getenvWith(lookup, "TARGET_STORE_ID", "2069"),
			UserAgent: getenvWith(lookup, "TARGET_USER_AGENT", defaultUserAgent),
		}
	}
	return tracker.NewRouterFetcher(fetchers)
}

func hasRetailer(skus []tracker.SKU, retailer string) bool {
	for _, sku := range skus {
		if sku.Retailer == retailer {
			return true
		}
	}
	return false
}

func pollInterval(retailer, hint string) (time.Duration, error) {
	if hint == "" {
		switch retailer {
		case "target":
			return 8 * time.Second, nil
		case "pokemoncenter_us":
			return 30 * time.Second, nil
		default:
			return 0, fmt.Errorf("tracker: no poll interval configured for retailer %q", retailer)
		}
	}
	interval, err := time.ParseDuration(hint)
	if err != nil {
		return 0, fmt.Errorf("tracker: invalid rate_limit_hint for %s: %w", retailer, err)
	}
	if interval < 5*time.Second {
		return 0, fmt.Errorf("tracker: rate_limit_hint for %s must be at least 5s", retailer)
	}
	return interval, nil
}

func getenvWith(lookup func(string) string, k, def string) string {
	if v := lookup(k); v != "" {
		return v
	}
	return def
}
