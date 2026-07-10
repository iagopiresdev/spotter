// Command tracker-pokemoncenter-us performs a read-only public catalog probe.
// It never touches carts, checkout, accounts, or payment surfaces.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/internal/tracker"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

type result struct {
	SKU       string   `json:"sku"`
	Status    string   `json:"status,omitempty"`
	PriceUSD  *float64 `json:"price_usd,omitempty"`
	LatencyMs int64    `json:"latency_ms"`
	Error     string   `json:"error,omitempty"`
}

func main() {
	skus := loadAllowlist()
	if explicit := os.Getenv("POKEMONCENTER_US_SKU"); explicit != "" {
		skus = []string{explicit}
	}
	if len(skus) == 0 {
		fmt.Fprintln(os.Stderr, "canary/tracker-pokemoncenter-us: set POKEMONCENTER_US_SKU or add a Pokemon Center SKU to sku_allowlist")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool := proxy.NewDirectPool(15 * time.Second)
	defer pool.Close()
	fetcher := &tracker.PokemonCenterFetcher{UserAgent: envOr("POKEMONCENTER_US_USER_AGENT", defaultUserAgent)}

	okCount := 0
	for _, externalSKU := range skus {
		start := time.Now()
		entry := result{SKU: externalSKU}
		reservation, err := pool.Pick(ctx, "pokemoncenter_us")
		if err == nil {
			var observation tracker.Observation
			observation, err = fetcher.Fetch(ctx, tracker.SKU{
				Retailer:     "pokemoncenter_us",
				ExternalID:   externalSKU,
				PollInterval: 30 * time.Second,
			}, reservation)
			reservation.Release(resultFor(err))
			if err == nil {
				entry.Status = observation.Status
				entry.PriceUSD = observation.PriceUSD
				okCount++
			}
		}
		entry.LatencyMs = time.Since(start).Milliseconds()
		if err != nil {
			entry.Error = err.Error()
		}
		line, marshalErr := json.Marshal(entry)
		if marshalErr != nil {
			fmt.Fprintln(os.Stderr, "canary/tracker-pokemoncenter-us: encode result")
			os.Exit(1)
		}
		fmt.Println(string(line))
	}

	fmt.Fprintf(os.Stderr, "canary/tracker-pokemoncenter-us: ok=%d fail=%d total=%d\n", okCount, len(skus)-okCount, len(skus))
	if okCount == 0 {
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT s.external_sku
		  FROM sku_allowlist s
		  JOIN retailers r ON r.id = s.retailer_id
			 WHERE r.slug = 'pokemoncenter_us'
			   AND s.enabled
			 ORDER BY s.id
			 LIMIT 1
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var skus []string
	for rows.Next() {
		var sku string
		if err := rows.Scan(&sku); err == nil {
			skus = append(skus, sku)
		}
	}
	return skus
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func resultFor(err error) proxy.Result {
	if err == nil {
		return proxy.Result{Success: true}
	}
	result := proxy.Result{}
	var statusErr interface{ StatusCode() int }
	if errors.As(err, &statusErr) {
		result.Status = statusErr.StatusCode()
	}
	var banErr interface{ BanSignal() bool }
	result.Ban = errors.As(err, &banErr) && banErr.BanSignal()
	result.Ban = result.Ban || result.Status == http.StatusForbidden || result.Status == http.StatusTeapot || result.Status == http.StatusTooManyRequests
	return result
}
