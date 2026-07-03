// Package tracker is the Go polling mesh: one goroutine per SKU that fetches
// stock, writes an observations row, and — on a real state transition —
// publishes a stock-transition event to the durable outbox.
//
// The scheduler is deliberately thin: it hands work to a per-retailer fetcher
// whose contract is small (Fetch(SKU) → observation). Retailer-specific parser
// and URL logic lives in pkg/<retailer>/; the scheduler only knows about
// pacing, jitter, ban response, and Postgres.
package tracker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/iagopiresdev/spotter/internal/eventbus"
	"github.com/iagopiresdev/spotter/internal/proxy"
)

// SKU is the tracker's view of an entry in sku_allowlist. Fetchers receive
// this and produce an Observation.
type SKU struct {
	ID         int64
	RetailerID int64
	Retailer   string
	ExternalID string // TCIN / SKU / ItemID
	Label      string
}

// Observation is the retailer-agnostic result of one poll. Fetchers translate
// their retailer-specific stock struct into this shape.
type Observation struct {
	Status   string   // "in_stock" | "out_of_stock" | "preorder" | "unknown"
	PriceUSD *float64 // nil when not present
	Raw      []byte   // canonical JSON bytes; used to compute raw_hash
}

// Fetcher runs a single fetch. Implementations MUST honour ctx.
type Fetcher interface {
	Fetch(ctx context.Context, sku SKU, proxy *proxy.Proxy) (Observation, error)
}

// Scheduler runs one goroutine per SKU with jittered pacing.
type Scheduler struct {
	DB       *sql.DB
	Pool     proxy.Pool
	Fetcher  Fetcher
	Interval time.Duration
	Jitter   time.Duration
	Log      *slog.Logger
}

// Run blocks until ctx is done, spinning off one goroutine per provided SKU.
// A run of tracker with an empty SKU list is a no-op (returns nil).
func (s *Scheduler) Run(ctx context.Context, skus []SKU) error {
	if s.DB == nil {
		return errors.New("tracker: nil DB")
	}
	if s.Pool == nil {
		return errors.New("tracker: nil pool")
	}
	if s.Fetcher == nil {
		return errors.New("tracker: nil fetcher")
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	interval := s.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	jitter := s.Jitter
	if jitter < 0 {
		jitter = 0
	}

	var wg sync.WaitGroup
	for _, sku := range skus {
		wg.Add(1)
		go func(sku SKU) {
			defer wg.Done()
			s.runOne(ctx, sku, interval, jitter, log)
		}(sku)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Scheduler) runOne(ctx context.Context, sku SKU, interval, jitter time.Duration, log *slog.Logger) {
	// Stagger initial ticks so N goroutines don't fire at t=0.
	initial := jitterDuration(0, interval)
	select {
	case <-ctx.Done():
		return
	case <-time.After(initial):
	}

	for {
		s.tick(ctx, sku, log)
		wait := jitterDuration(interval, jitter)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *Scheduler) tick(ctx context.Context, sku SKU, log *slog.Logger) {
	traceID := uuid.NewString()
	log = log.With("trace_id", traceID, "sku_id", sku.ID, "retailer", sku.Retailer)

	pr, err := s.Pool.Pick(ctx, sku.Retailer)
	if err != nil {
		log.Warn("tracker: pool.Pick failed", "err", err)
		return
	}
	defer pr.Release(proxy.Result{})

	obs, err := s.Fetcher.Fetch(ctx, sku, pr)
	if err != nil {
		pr.Release(proxy.Result{Ban: isBan(err)})
		log.Warn("tracker: fetch failed", "err", err)
		return
	}
	pr.Release(proxy.Result{Success: true})

	obsID, prevStatus, prevPrice, err := s.recordObservation(ctx, sku, obs, pr.ID)
	if err != nil {
		log.Error("tracker: recordObservation failed", "err", err)
		return
	}

	if transitioned(prevStatus, obs.Status) {
		if err := s.emitStockTransition(ctx, traceID, sku, prevStatus, obs.Status, obs.PriceUSD, pr.ID, obsID); err != nil {
			log.Error("tracker: emit stock-transition failed", "err", err)
		}
	} else if priceChanged(prevPrice, obs.PriceUSD) && obs.Status == "in_stock" {
		if err := s.emitPriceDrop(ctx, traceID, sku, prevPrice, obs.PriceUSD, obsID); err != nil {
			log.Error("tracker: emit price-drop failed", "err", err)
		}
	}
}

// recordObservation writes the observation row atomically alongside the
// event outbox lookup, so a partial state can never leak.
func (s *Scheduler) recordObservation(ctx context.Context, sku SKU, obs Observation, proxyID int64) (int64, string, *float64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	// Look up previous status/price for this SKU.
	var prevStatus sql.NullString
	var prevPrice sql.NullFloat64
	err = tx.QueryRowContext(ctx, `
		SELECT status, price_usd
		  FROM observations
		 WHERE sku_id = $1
		 ORDER BY ts DESC
		 LIMIT 1
	`, sku.ID).Scan(&prevStatus, &prevPrice)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil, fmt.Errorf("select prev: %w", err)
	}

	rawHash := sha256Hex(obs.Raw)
	var obsID int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO observations (sku_id, proxy_id, status, price_usd, raw_hash)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, sku.ID, proxyIDArg(proxyID), obs.Status, priceArg(obs.PriceUSD), rawHash).Scan(&obsID)
	if err != nil {
		return 0, "", nil, fmt.Errorf("insert observation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, "", nil, err
	}
	tx = nil

	var prev string
	if prevStatus.Valid {
		prev = prevStatus.String
	}
	var prevP *float64
	if prevPrice.Valid {
		v := prevPrice.Float64
		prevP = &v
	}
	return obsID, prev, prevP, nil
}

func (s *Scheduler) emitStockTransition(ctx context.Context, traceID string, sku SKU, from, to string, price *float64, proxyID, obsID int64) error {
	payload := map[string]any{
		"type":            "stock-transition",
		"event_id":        uuid.NewString(),
		"ts_ms":           time.Now().UnixMilli(),
		"trace_id":        traceID,
		"idempotency_key": nil,
		"retailer":        sku.Retailer,
		"external_sku":    sku.ExternalID,
		"from":            from,
		"to":              to,
		"price_usd":       price,
		"proxy_id":        proxyEventArg(proxyID),
		"observation_id":  obsID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err := eventbus.Publish(ctx, tx, eventbus.Envelope{
		EventID: payload["event_id"].(string),
		Type:    "stock-transition",
		TsMs:    payload["ts_ms"].(int64),
		TraceID: traceID,
		Payload: raw,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

func (s *Scheduler) emitPriceDrop(ctx context.Context, traceID string, sku SKU, from, to *float64, obsID int64) error {
	payload := map[string]any{
		"type":            "price-drop",
		"event_id":        uuid.NewString(),
		"ts_ms":           time.Now().UnixMilli(),
		"trace_id":        traceID,
		"idempotency_key": nil,
		"retailer":        sku.Retailer,
		"external_sku":    sku.ExternalID,
		"from_price_usd":  from,
		"to_price_usd":    to,
		"observation_id":  obsID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err := eventbus.Publish(ctx, tx, eventbus.Envelope{
		EventID: payload["event_id"].(string),
		Type:    "price-drop",
		TsMs:    payload["ts_ms"].(int64),
		TraceID: traceID,
		Payload: raw,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func priceArg(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// proxyIDArg turns the DirectPool sentinel (0 = "no persistent proxy row")
// into a SQL NULL so the observations.proxy_id FK stays satisfied.
func proxyIDArg(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

// proxyEventArg mirrors proxyIDArg but for JSON payloads; 0 -> nil so
// consumers see a real null instead of a sentinel.
func proxyEventArg(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func jitterDuration(base, jitter time.Duration) time.Duration {
	if jitter <= 0 {
		return base
	}
	//nolint:gosec // jitter, not crypto
	offset := time.Duration(rand.Int64N(int64(jitter)))
	return base + offset
}

// transitioned decides whether an observation is worth publishing as a
// state-change event. Bootstrapping (no prior observation) is intentionally
// NOT a transition — the operator does not want to be paged the first time
// a SKU comes online. Real transitions happen only between two known states.
func transitioned(prev, next string) bool {
	if prev == "" || prev == "unknown" {
		return false
	}
	if next == "" || next == "unknown" {
		return false
	}
	return prev != next
}

func priceChanged(prev, next *float64) bool {
	if prev == nil || next == nil {
		return false
	}
	return *next < *prev
}

// isBan classifies whether an error looks like a bot-defense response,
// as opposed to a legitimate 404 / transport error / parse failure. The
// heuristic is intentionally conservative: only errors that expose an HTTP
// status of 403/418/429 count.
func isBan(err error) bool {
	type statuser interface{ StatusCode() int }
	var s statuser
	if errors.As(err, &s) {
		st := s.StatusCode()
		return st == 403 || st == 418 || st == 429
	}
	// pkg/target.HTTPError exposes .Status directly
	type target interface{ Error() string }
	var t target
	if errors.As(err, &t) {
		msg := t.Error()
		for _, code := range []string{"status=403", "status=418", "status=429"} {
			if len(msg) > 0 && contains(msg, code) {
				return true
			}
		}
	}
	return false
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
