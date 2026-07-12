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
	"strings"
	"syscall"
	"time"

	"github.com/iagopiresdev/spotter/internal/processhealth"
	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/internal/tracker"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

const processHealthStopTimeout = 3 * time.Second

func main() {
	os.Exit(runMain())
}

func runMain() int {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		log.Error("tracker startup failed", "failure_code", "database_url_missing")
		return 1
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Error("tracker startup failed", "failure_code", "database_configuration_invalid")
		return 1
	}
	defer db.Close()
	pingCtx, pingCancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = db.PingContext(pingCtx)
	pingCancel()
	if err != nil {
		log.Error("tracker startup failed", "failure_code", "database_unavailable")
		return 1
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	acquireCtx, acquireCancel := context.WithTimeout(ctx, 10*time.Second)
	ownership, err := acquireTrackerOwnership(acquireCtx, db)
	acquireCancel()
	if err != nil {
		failureCode := "tracker_ownership_unavailable"
		if errors.Is(err, errTrackerAlreadyRunning) {
			failureCode = "tracker_already_running"
		}
		log.Error("tracker startup failed", "failure_code", failureCode)
		return 1
	}
	healthCtx, healthCancel := context.WithTimeout(ctx, 10*time.Second)
	processRun, err := processhealth.Register(healthCtx, db, processhealth.ProcessTracker)
	healthCancel()
	if err != nil {
		log.Error("tracker startup failed", "failure_code", "tracker_process_health_unavailable")
		if releaseErr := ownership.Release(); releaseErr != nil {
			log.Error("tracker shutdown failed", "failure_code", "tracker_ownership_release_failed")
		}
		return 1
	}
	log.Info("tracker process registered",
		"process", processhealth.ProcessTracker,
		"instance_id", processRun.InstanceID(),
	)

	pool := proxy.NewDirectPool(10 * time.Second)
	defer pool.Close()
	runErr := processhealth.Supervise(ctx, processRun.Monitor, func(healthRunCtx context.Context) error {
		return runWithTrackerOwnership(healthRunCtx, ownership, func(runCtx context.Context) error {
			return runTracker(runCtx, db, pool, os.Getenv, log)
		})
	})
	releaseErr := ownership.Release()
	if releaseErr != nil {
		log.Error("tracker shutdown failed", "failure_code", "tracker_ownership_release_failed")
	}
	stopCode, exitCode := trackerProcessOutcome(runErr, releaseErr)
	stopCtx, stopCancel := context.WithTimeout(context.Background(), processHealthStopTimeout)
	stopErr := processRun.Stop(stopCtx, stopCode)
	stopCancel()
	if stopErr != nil && !errors.Is(stopErr, processhealth.ErrRunFenced) {
		log.Error("tracker shutdown failed", "failure_code", "tracker_process_health_stop_failed")
	}
	stopCode, exitCode = trackerShutdownOutcome(stopCode, exitCode, stopErr)
	if exitCode == 0 {
		log.Info("tracker stopped")
	} else {
		log.Error("tracker runtime stopped", "failure_code", stopCode)
	}
	return exitCode
}

func trackerShutdownOutcome(primaryCode string, primaryExit int, stopErr error) (string, int) {
	if primaryExit != 0 || stopErr == nil || errors.Is(stopErr, processhealth.ErrRunFenced) {
		return primaryCode, primaryExit
	}
	return "tracker_process_health_stop_failed", 1
}

func trackerProcessOutcome(runErr, releaseErr error) (string, int) {
	switch {
	case errors.Is(runErr, errTrackerOwnershipLost):
		return "tracker_ownership_lost", 1
	case errors.Is(runErr, processhealth.ErrHeartbeatUnavailable):
		return "tracker_process_health_unavailable", 1
	case runErr != nil && !errors.Is(runErr, context.Canceled):
		return "tracker_runtime_failed", 1
	case releaseErr != nil:
		return "tracker_ownership_release_failed", 1
	default:
		return "tracker_stopped", 0
	}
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
	return newRetailerFetcherFactory(lookup, db).build(skus)
}

// retailerFetcherFactory belongs to the long-lived runtime, not an individual
// scheduler. Its Pokemon Center adapter retains retailer-wide pacing, backoff,
// and cookie-session state when allowlist reconciliation restarts a scheduler.
type retailerFetcherFactory struct {
	lookup        func(string) string
	db            *sql.DB
	pokemonCenter tracker.Fetcher
}

func newRetailerFetcherFactory(lookup func(string) string, db *sql.DB) *retailerFetcherFactory {
	return &retailerFetcherFactory{lookup: lookup, db: db}
}

func (f *retailerFetcherFactory) build(skus []tracker.SKU) (tracker.Fetcher, error) {
	fetchers := make(map[string]tracker.Fetcher, 2)
	if hasRetailer(skus, "pokemoncenter_us") {
		if f.pokemonCenter == nil {
			pokemonCenter := &tracker.PokemonCenterFetcher{
				UserAgent: getenvWith(f.lookup, "POKEMONCENTER_US_USER_AGENT", defaultUserAgent),
			}
			if f.db != nil {
				pokemonCenter.RequestGate = &tracker.RetailerRequestGate{DB: f.db}
				pokemonCenter.BeforeRequest = func(ctx context.Context, sku tracker.SKU) error {
					return tracker.CheckSKUActive(ctx, f.db, sku)
				}
			}
			f.pokemonCenter = pokemonCenter
		}
		fetchers["pokemoncenter_us"] = f.pokemonCenter
	}
	if hasRetailer(skus, "target") {
		apiKey := f.lookup("TARGET_REDSKY_KEY")
		if apiKey == "" {
			return nil, errors.New("TARGET_REDSKY_KEY is required when Target SKUs are allowlisted")
		}
		fetchers["target"] = &tracker.TargetFetcher{
			APIKey:    apiKey,
			StoreID:   getenvWith(f.lookup, "TARGET_STORE_ID", "2069"),
			UserAgent: getenvWith(f.lookup, "TARGET_USER_AGENT", defaultUserAgent),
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
	minimum := 5 * time.Second
	if retailer == "pokemoncenter_us" {
		minimum = 30 * time.Second
	}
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
	if interval < minimum {
		return 0, fmt.Errorf("tracker: rate_limit_hint for %s must be at least %s", retailer, minimum)
	}
	return interval, nil
}

func getenvWith(lookup func(string) string, k, def string) string {
	if v := lookup(k); v != "" {
		return v
	}
	return def
}
