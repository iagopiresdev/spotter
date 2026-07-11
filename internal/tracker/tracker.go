// Package tracker is the Go polling mesh: one goroutine per SKU fetches stock,
// writes an observation, and publishes real state transitions to the durable
// outbox.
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
	// PollInterval comes from retailers.rate_limit_hint. Zero uses the
	// scheduler default for tests and legacy rows.
	PollInterval time.Duration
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

type inactiveSKUError struct{}

func (*inactiveSKUError) Error() string { return "tracker: sku is no longer allowlisted" }

// SafeTransportError allows retailer clients to preserve this sentinel while
// still stripping URL-bearing net/http wrappers from every other error.
func (*inactiveSKUError) SafeTransportError() bool { return true }

var (
	errSKUNotAllowlisted      = &inactiveSKUError{}
	errObservationStoreFailed = errors.New("tracker: observation store failed")
)

// Scheduler runs one goroutine per SKU with jittered pacing.
type Scheduler struct {
	DB         *sql.DB
	Pool       proxy.Pool
	Fetcher    Fetcher
	Interval   time.Duration
	Jitter     time.Duration
	MaxBackoff time.Duration
	Log        *slog.Logger
	publish    func(context.Context, *sql.Tx, eventbus.Envelope) (int64, error)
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
	maxBackoff := s.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 15 * time.Minute
	}

	var wg sync.WaitGroup
	for _, sku := range skus {
		skuInterval := interval
		if sku.PollInterval > 0 {
			skuInterval = sku.PollInterval
		}
		sku.PollInterval = skuInterval
		skuMaxBackoff := maxBackoff
		if skuMaxBackoff < skuInterval {
			skuMaxBackoff = skuInterval
		}
		wg.Add(1)
		go func(sku SKU) {
			defer wg.Done()
			s.runOne(ctx, sku, skuInterval, jitter, skuMaxBackoff, log)
		}(sku)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Scheduler) runOne(ctx context.Context, sku SKU, interval, jitter, maxBackoff time.Duration, log *slog.Logger) {
	var failures int
	var persistedNextPoll time.Time
	for {
		var err error
		failures, persistedNextPoll, err = s.loadMonitorSchedule(ctx, sku.ID)
		if err == nil {
			break
		}
		log.Warn("tracker: monitor schedule unavailable", "sku_id", sku.ID, "failure_code", "monitor_state_read_failed")
		retryDelay := interval
		if retryDelay > 5*time.Second {
			retryDelay = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryDelay):
		}
	}
	// Stagger initial ticks so N goroutines don't fire at t=0.
	initial := jitterDuration(0, interval)
	if persistedWait := time.Until(persistedNextPoll); persistedWait > initial {
		initial = persistedWait
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(initial):
	}

	for {
		waitBase := interval
		result := tickResult{}
		err := CheckSKUActive(ctx, s.DB, sku)
		if err == nil {
			result, err = s.tick(ctx, sku, log)
		}
		if errors.Is(err, errSKUNotAllowlisted) {
			log.Info("tracker: sku inactive; stopping poller", "sku_id", sku.ID, "retailer", sku.Retailer)
			return
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			waitBase = backoffDuration(interval, failures, maxBackoff)
		} else {
			failures = 0
		}
		wait := jitterDuration(waitBase, jitter)
		nextPoll := time.Now().Add(wait)
		if result.TraceID != "" {
			var stateErr error
			if err != nil {
				stateErr = s.recordMonitorFailure(ctx, sku.ID, result.TraceID, err, nextPoll)
			} else {
				stateErr = s.setMonitorNextPoll(ctx, sku.ID, nextPoll)
			}
			if stateErr != nil {
				log.Warn("tracker: monitor state update failed", "sku_id", sku.ID, "failure_code", "monitor_state_write_failed")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// CheckSKUActive verifies the persisted allowlist identity and enabled flag.
// Fetchers that queue internally use it immediately before outbound traffic.
func CheckSKUActive(ctx context.Context, db *sql.DB, sku SKU) error {
	if db == nil {
		return errors.New("tracker: cannot check sku allowlist with nil DB")
	}
	var active bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			  FROM sku_allowlist
			 WHERE id = $1
			   AND retailer_id = $2
			   AND external_sku = $3
			   AND enabled
		)
	`, sku.ID, sku.RetailerID, sku.ExternalID).Scan(&active)
	if err != nil {
		return fmt.Errorf("check sku allowlist: %w", err)
	}
	if !active {
		return errSKUNotAllowlisted
	}
	return nil
}

func (s *Scheduler) tick(ctx context.Context, sku SKU, log *slog.Logger) (tickResult, error) {
	traceID := uuid.NewString()
	result := tickResult{TraceID: traceID}
	log = log.With("trace_id", traceID, "sku_id", sku.ID, "retailer", sku.Retailer)

	pr, err := s.Pool.Pick(ctx, sku.Retailer)
	if err != nil {
		if pr != nil && pr.Release != nil {
			pr.Release(proxy.Result{})
		}
		log.Warn("tracker: proxy reservation failed", "failure_code", monitorFailureCode(err))
		return result, err
	}
	if pr == nil || pr.Release == nil {
		log.Error("tracker: proxy reservation invalid", "failure_code", "proxy_reservation_invalid")
		return result, errors.New("tracker: pool.Pick returned an invalid reservation")
	}
	proxyID := pr.ID

	obs, err := fetchAndRelease(ctx, s.Fetcher, sku, pr)
	if err != nil {
		log.Warn("tracker: fetch failed", "failure_code", monitorFailureCode(err))
		return result, err
	}

	obsID, err := s.recordObservation(ctx, traceID, sku, obs, proxyID)
	if err != nil {
		log.Error("tracker: observation write failed", "failure_code", "observation_store_failed")
		return result, errObservationStoreFailed
	}
	result.ObservationID = obsID
	return result, nil
}

// recordObservation serializes updates for one SKU and writes the observation
// and any derived event in one transaction.
func (s *Scheduler) recordObservation(ctx context.Context, traceID string, sku SKU, obs Observation, proxyID int64) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	var lockedSKUID int64
	if err := tx.QueryRowContext(ctx, `
			SELECT id
			  FROM sku_allowlist
			 WHERE id = $1
			   AND retailer_id = $2
			   AND external_sku = $3
			   AND enabled
			 FOR UPDATE
		`, sku.ID, sku.RetailerID, sku.ExternalID).Scan(&lockedSKUID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, errSKUNotAllowlisted
		}
		return 0, fmt.Errorf("lock sku: %w", err)
	}

	var prevStatus sql.NullString
	var prevPrice sql.NullFloat64
	err = tx.QueryRowContext(ctx, `
			SELECT status, price_usd
			  FROM observations
			 WHERE sku_id = $1
			   AND status <> 'unknown'
			 ORDER BY id DESC
		 LIMIT 1
	`, sku.ID).Scan(&prevStatus, &prevPrice)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("select prev: %w", err)
	}

	rawHash := sha256Hex(obs.Raw)
	var obsID int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO observations (sku_id, proxy_id, status, price_usd, raw_hash)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, sku.ID, proxyIDArg(proxyID), obs.Status, priceArg(obs.PriceUSD), rawHash).Scan(&obsID)
	if err != nil {
		return 0, fmt.Errorf("insert observation: %w", err)
	}

	prev, prevP := previousObservation(prevStatus, prevPrice)
	var env *eventbus.Envelope
	transitionFrom, shouldPublishTransition := stockTransition(prev, obs.Status)
	if shouldPublishTransition {
		built, err := stockTransitionEnvelope(traceID, sku, transitionFrom, obs.Status, obs.PriceUSD, proxyID, obsID)
		if err != nil {
			return 0, fmt.Errorf("build stock transition: %w", err)
		}
		env = &built
	} else if priceChanged(prevP, obs.PriceUSD) && actionableStockStatus(obs.Status) {
		built, err := priceDropEnvelope(traceID, sku, prevP, obs.PriceUSD, obsID)
		if err != nil {
			return 0, fmt.Errorf("build price drop: %w", err)
		}
		env = &built
	}
	if err := recordMonitorSuccess(ctx, tx, sku.ID, traceID, obsID); err != nil {
		return 0, fmt.Errorf("record monitor success: %w", err)
	}
	if env != nil {
		publish := s.publish
		if publish == nil {
			publish = eventbus.Publish
		}
		if _, err := publish(ctx, tx, *env); err != nil {
			return 0, fmt.Errorf("publish transition: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	tx = nil
	return obsID, nil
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

func proxyEventID(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}

func fetchAndRelease(ctx context.Context, fetcher Fetcher, sku SKU, reservation *proxy.Proxy) (obs Observation, err error) {
	result := proxy.Result{}
	defer func() { reservation.Release(result) }()

	obs, err = fetcher.Fetch(ctx, sku, reservation)
	if err != nil {
		result.Status = statusCode(err)
		result.Ban = isBan(err)
		return Observation{}, err
	}
	result.Success = true
	return obs, nil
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

func backoffDuration(base time.Duration, failures int, maximum time.Duration) time.Duration {
	if base <= 0 || failures <= 0 {
		return base
	}
	if maximum < base {
		maximum = base
	}
	delay := base
	for range failures {
		if delay >= maximum/2 {
			return maximum
		}
		delay *= 2
	}
	if delay > maximum {
		return maximum
	}
	return delay
}

// transitioned decides whether two known observations form a state change.
// The stockTransition helper owns actionable bootstrap behavior.
func transitioned(prev, next string) bool {
	if prev == "" || prev == "unknown" {
		return false
	}
	if next == "" || next == "unknown" {
		return false
	}
	return prev != next
}

// stockTransition makes an initially actionable SKU visible without treating a
// first out-of-stock observation as a drop. The event contract represents that
// bootstrap as unknown -> in_stock/preorder.
func stockTransition(prev, next string) (string, bool) {
	if prev == "" || prev == "unknown" {
		if next == "in_stock" || next == "preorder" {
			return "unknown", true
		}
		return "", false
	}
	return prev, transitioned(prev, next)
}

func priceChanged(prev, next *float64) bool {
	if prev == nil || next == nil {
		return false
	}
	return *next < *prev
}

func actionableStockStatus(status string) bool {
	return status == "in_stock" || status == "preorder"
}

// isBan classifies whether an error looks like a bot-defense response,
// as opposed to a legitimate 404 / transport error / parse failure. The
// heuristic is intentionally conservative: only errors that expose an HTTP
// status of 403/418/429 count.
func isBan(err error) bool {
	type banSignaler interface{ BanSignal() bool }
	var banErr banSignaler
	if errors.As(err, &banErr) && banErr.BanSignal() {
		return true
	}
	status := statusCode(err)
	return status == 403 || status == 418 || status == 429
}

func statusCode(err error) int {
	type statuser interface{ StatusCode() int }
	var statusErr statuser
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode()
	}
	return 0
}
