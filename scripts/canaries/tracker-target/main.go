// canary: tracker-target
//
// Read-only probe against Redsky for the first N sku_allowlist entries.
// Prints one line per SKU with status + price + latency and exits.
//
// Usage:
//   TARGET_REDSKY_KEY=... go run ./scripts/canaries/tracker-target
//   TARGET_REDSKY_KEY=... TARGET_STORE_ID=2069 go run ./scripts/canaries/tracker-target
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/iagopiresdev/spotter/pkg/target"
)

const defaultTCIN = "95120834" // Booster Bundle, from earlier config

func main() {
	apiKey := os.Getenv("TARGET_REDSKY_KEY")
	if apiKey == "" {
		fmt.Fprintln(os.Stderr, "canary/tracker-target: TARGET_REDSKY_KEY not set; using demo key (may fail).")
		apiKey = "***REMOVED***"
	}
	storeID := envOr("TARGET_STORE_ID", "2069")
	userAgent := envOr("TARGET_USER_AGENT", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

	tcins := loadAllowlist()
	if len(tcins) == 0 {
		tcins = []string{defaultTCIN}
	}

	fetcher := &target.DefaultFetcher{Timeout: 12 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	type result struct {
		TCIN     string   `json:"tcin"`
		Online   bool     `json:"available_online"`
		Store    bool     `json:"available_at_store"`
		Price    *float64 `json:"price_usd,omitempty"`
		LatencMs int64    `json:"latency_ms"`
		Error    string   `json:"error,omitempty"`
	}

	visitorID := "canaryvisitor00000000000000000000"[:32]

	var okCount, failCount int
	for _, tcin := range tcins {
		start := time.Now()
		stock, err := target.FetchStock(ctx, fetcher, tcin, storeID, apiKey, userAgent, visitorID)
		latency := time.Since(start).Milliseconds()
		r := result{TCIN: tcin, LatencMs: latency}
		if err != nil {
			r.Error = err.Error()
			failCount++
		} else {
			r.Online = stock.AvailableOnline
			r.Store = stock.AvailableAtStore
			r.Price = stock.PriceUSD
			okCount++
		}
		line, _ := json.Marshal(r)
		fmt.Println(string(line))
	}

	fmt.Fprintf(os.Stderr, "canary/tracker-target: ok=%d fail=%d total=%d\n", okCount, failCount, okCount+failCount)
	if failCount > 0 && okCount == 0 {
		os.Exit(1)
	}
}

func loadAllowlist() []string {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres:///spotter_dev?host=/tmp"
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `
		SELECT external_sku FROM sku_allowlist s
		  JOIN retailers r ON r.id = s.retailer_id
		 WHERE r.slug = 'target'
		 ORDER BY s.id
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
