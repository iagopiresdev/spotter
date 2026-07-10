// Package proxy is the provider-agnostic proxy layer for the tracker.
//
// Design contract:
//
//   - A Pool.Pick returns a Proxy for a given retailer. The pool is
//     responsible for zone selection, sticky-session TTL, and skipping burned
//     proxies. Callers do not choose IPs; they hint intent (retailer + zone).
//
//   - Proxy.HTTPClient hands the tracker a live net/http.Client the tracker
//     can call once. Whatever transport is underneath (direct, Webshare,
//     Bright Data) is opaque.
//
//   - Report is called after every fetch. Positive samples raise health;
//     negative samples (429/403/418) raise the burn counter. This is how the
//     scheduler and the ban-rate telemetry find out a subnet is dying.
//
// This file ships one implementation, DirectPool, which does no proxying at
// all. It is here so the tracker can boot in Milestone 1 without a paid
// account. WebsharePool and BrightDataPool live in provider-specific files
// added later; they satisfy Pool without changing the tracker.
package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"sync"
	"sync/atomic"
	"time"
)

// Result is the tracker's after-the-fact assessment of a fetch, fed back
// so the pool can score and rotate. Success and Ban are mutually exclusive
// but neither is required: a benign non-2xx (e.g. 404) leaves both false.
type Result struct {
	Success bool
	Ban     bool // 403 / 418 / 429 / equivalent
	Status  int
}

// Proxy is a single reservation from a Pool. Release is required exactly
// once, even on error.
type Proxy struct {
	// ID is stable across the process lifetime so telemetry can join.
	ID int64
	// Provider is a short string like "direct", "webshare", "brightdata".
	Provider string
	// Zone is provider-specific ("us-static", "eu-resi", ...). Empty for direct.
	Zone string
	// HTTPClient is the transport the caller should use for this reservation.
	HTTPClient *http.Client
	// Release returns the reservation to the pool. It MUST be called with
	// a Result summarising how the fetch went.
	Release func(Result)
}

// Pool is the trait every proxy provider satisfies.
type Pool interface {
	// Pick reserves a proxy for the given retailer. Context deadline is
	// honoured; ErrPoolExhausted is returned if no proxy is available in time.
	Pick(ctx context.Context, retailer string) (*Proxy, error)
	// HealthReport returns a snapshot of the pool's health per zone,
	// suitable for metrics or the operator CLI.
	HealthReport() []ZoneHealth
	// Close releases all backing resources.
	Close() error
}

// ZoneHealth is a metrics-friendly per-zone summary.
type ZoneHealth struct {
	Provider   string
	Zone       string
	Total      int
	Healthy    int
	BanRatePct float64
	LastPickAt time.Time
}

// ErrPoolExhausted is returned by Pick when no proxy is available.
var ErrPoolExhausted = errors.New("proxy: pool exhausted")

// ---------------------------------------------------------------------------
// DirectPool provides no proxying and is used for canaries and local bring-up.
// ---------------------------------------------------------------------------

// DirectPool routes every request straight from the host's outbound IP.
// It exists so the tracker can boot without provider config; all Report
// calls still land, so ban telemetry is honest.
type DirectPool struct {
	client *http.Client
	next   atomic.Int64

	mu         sync.Mutex
	total      int64
	successes  int64
	bans       int64
	lastPickAt time.Time
}

// NewDirectPool builds a pool that shares a single http.Client. The client
// is safe for concurrent use. Timeout defaults to 10s.
func NewDirectPool(timeout time.Duration) *DirectPool {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	jar, _ := cookiejar.New(nil)
	return &DirectPool{
		client: &http.Client{Timeout: timeout, Jar: jar},
	}
}

func (p *DirectPool) Pick(ctx context.Context, _ string) (*Proxy, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_ = p.next.Add(1) // keeps a monotonic counter for future debugging
	p.mu.Lock()
	p.total++
	p.lastPickAt = time.Now()
	p.mu.Unlock()
	proxy := &Proxy{
		// ID 0 means "no persistent proxy row" so the tracker knows to
		// insert observations.proxy_id as NULL. Real pools return DB ids.
		ID:         0,
		Provider:   "direct",
		Zone:       "",
		HTTPClient: p.client,
	}
	proxy.Release = func(r Result) {
		p.mu.Lock()
		if r.Success {
			p.successes++
		}
		if r.Ban {
			p.bans++
		}
		p.mu.Unlock()
	}
	return proxy, nil
}

func (p *DirectPool) HealthReport() []ZoneHealth {
	p.mu.Lock()
	defer p.mu.Unlock()
	rate := 0.0
	if p.total > 0 {
		rate = 100.0 * float64(p.bans) / float64(p.total)
	}
	return []ZoneHealth{
		{
			Provider:   "direct",
			Zone:       "",
			Total:      1,
			Healthy:    1,
			BanRatePct: rate,
			LastPickAt: p.lastPickAt,
		},
	}
}

func (p *DirectPool) Close() error { return nil }
