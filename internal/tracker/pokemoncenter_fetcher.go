package tracker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/pkg/pokemoncenter"
)

const defaultPokemonCenterSessionTTL = 15 * time.Minute

// RetailerRequestGateStore persists request reservations and shared result
// cooldowns for one retailer.
type RetailerRequestGateStore interface {
	Reserve(context.Context, int64, time.Duration) error
	RecordResult(context.Context, int64, time.Duration, error) error
}

// PokemonCenterFetcher adapts the cookie-backed Pokemon Center US public
// catalog to the retailer-neutral tracker contract.
type PokemonCenterFetcher struct {
	UserAgent     string
	SessionTTL    time.Duration
	BeforeRequest func(context.Context, SKU) error
	RequestGate   RetailerRequestGateStore

	gateOnce      sync.Once
	turn          chan struct{}
	nextRequestAt time.Time
	banFailures   int
	sessions      map[*http.Client]*pokemonCenterSession
}

type pokemonCenterSession struct {
	authenticatedAt time.Time
	lastUsedAt      time.Time
}

type pokemonCenterRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip pokemonCenterRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body *cancelOnCloseBody) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()
	return err
}

// Fetch serializes all Pokemon Center requests, refreshes the cookie-backed
// session for the selected client when needed, and retries once after a 401.
func (f *PokemonCenterFetcher) Fetch(ctx context.Context, sku SKU, reservation *proxy.Proxy) (observation Observation, fetchErr error) {
	if reservation == nil {
		return Observation{}, errors.New("tracker: pokemon center fetch requires a proxy reservation")
	}
	if reservation.HTTPClient == nil {
		return Observation{}, errors.New("tracker: pokemon center proxy reservation has no HTTP client")
	}
	if reservation.HTTPClient.Jar == nil {
		return Observation{}, errors.New("tracker: pokemon center proxy reservation has no cookie jar")
	}

	if err := f.acquireTurn(ctx); err != nil {
		return Observation{}, err
	}
	defer f.releaseTurn()
	if err := f.checkActive(ctx, sku, reservation.HTTPClient.Timeout); err != nil {
		return Observation{}, err
	}
	client := f.pacedClient(reservation.HTTPClient, sku)
	defer func() {
		resultCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := f.recordFetchResult(resultCtx, sku, fetchErr); err != nil {
			observation = Observation{}
			fetchErr = retailerRequestGateFailure(err)
		}
	}()

	session := f.sessionFor(reservation.HTTPClient)
	if session.expired(f.sessionTTL()) {
		if err := pokemoncenter.AuthenticateCatalog(ctx, client, f.UserAgent); err != nil {
			return Observation{}, err
		}
		session.authenticatedAt = time.Now()
	}

	product, fetchErr := pokemoncenter.FetchProduct(ctx, client, sku.ExternalID, f.UserAgent)
	if isUnauthorized(fetchErr) {
		session.authenticatedAt = time.Time{}
		if authErr := pokemoncenter.AuthenticateCatalog(ctx, client, f.UserAgent); authErr != nil {
			return Observation{}, authErr
		}
		session.authenticatedAt = time.Now()
		product, fetchErr = pokemoncenter.FetchProduct(ctx, client, sku.ExternalID, f.UserAgent)
	}
	if fetchErr != nil {
		return Observation{}, fetchErr
	}

	return Observation{
		Status:   string(product.Status),
		PriceUSD: product.PriceUSD,
		Raw:      product.Raw,
	}, nil
}

// pacedClient clones the retailer-neutral client instead of mutating it because
// DirectPool shares the base client with Target. The clone keeps the cookie jar,
// redirect policy, underlying connection pool, and post-gate operation timeout.
func (f *PokemonCenterFetcher) pacedClient(base *http.Client, sku SKU) *http.Client {
	client := *base
	networkTimeout := base.Timeout
	// The base client timeout starts before RoundTrip. Apply it inside the paced
	// transport so retailer-gate waiting does not consume the network budget.
	client.Timeout = 0
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = pokemonCenterRoundTripper(func(request *http.Request) (*http.Response, error) {
		if err := f.checkActive(request.Context(), sku, networkTimeout); err != nil {
			return nil, err
		}
		if f.RequestGate != nil {
			if err := f.RequestGate.Reserve(request.Context(), sku.RetailerID, sku.PollInterval); err != nil {
				return nil, retailerRequestGateFailure(err)
			}
		} else {
			if err := f.waitForTurn(request.Context()); err != nil {
				return nil, err
			}
		}
		var operationCtx context.Context
		var cancel context.CancelFunc
		if networkTimeout > 0 {
			operationCtx, cancel = context.WithTimeout(request.Context(), networkTimeout)
		} else {
			operationCtx, cancel = context.WithCancel(request.Context())
		}
		pacedRequest := request.Clone(operationCtx)
		if err := f.checkActive(pacedRequest.Context(), sku, 0); err != nil {
			cancel()
			return nil, err
		}
		if f.RequestGate == nil {
			f.markAttempt(sku.PollInterval)
		}
		response, err := transport.RoundTrip(pacedRequest)
		if err != nil {
			cancel()
			return nil, err
		}
		if response.Body == nil {
			cancel()
			return response, nil
		}
		response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancel}
		return response, nil
	})
	return &client
}

func (f *PokemonCenterFetcher) checkActive(ctx context.Context, sku SKU, timeout time.Duration) error {
	if f.BeforeRequest == nil {
		return nil
	}
	if timeout <= 0 {
		return f.BeforeRequest(ctx, sku)
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return f.BeforeRequest(checkCtx, sku)
}

func (f *PokemonCenterFetcher) sessionFor(client *http.Client) *pokemonCenterSession {
	now := time.Now()
	ttl := f.sessionTTL()
	if f.sessions == nil {
		f.sessions = make(map[*http.Client]*pokemonCenterSession)
	}
	for knownClient, session := range f.sessions {
		if now.Sub(session.lastUsedAt) >= ttl {
			delete(f.sessions, knownClient)
		}
	}
	session := f.sessions[client]
	if session == nil {
		session = &pokemonCenterSession{}
		f.sessions[client] = session
	}
	session.lastUsedAt = now
	return session
}

func (f *PokemonCenterFetcher) sessionTTL() time.Duration {
	if f.SessionTTL <= 0 {
		return defaultPokemonCenterSessionTTL
	}
	return f.SessionTTL
}

func (s *pokemonCenterSession) expired(ttl time.Duration) bool {
	return s.authenticatedAt.IsZero() || time.Since(s.authenticatedAt) >= ttl
}

func (f *PokemonCenterFetcher) acquireTurn(ctx context.Context) error {
	f.gateOnce.Do(func() {
		f.turn = make(chan struct{}, 1)
		f.turn <- struct{}{}
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-f.turn:
		return nil
	}
}

func (f *PokemonCenterFetcher) releaseTurn() {
	f.turn <- struct{}{}
}

func (f *PokemonCenterFetcher) waitForTurn(ctx context.Context) error {
	wait := time.Until(f.nextRequestAt)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (f *PokemonCenterFetcher) markAttempt(interval time.Duration) {
	if interval > 0 {
		f.nextRequestAt = time.Now().Add(interval)
	}
}

func (f *PokemonCenterFetcher) recordResult(err error, interval time.Duration) {
	if err == nil {
		f.banFailures = 0
		return
	}
	if interval <= 0 {
		return
	}
	cooldown := time.Duration(0)
	if isBan(err) {
		f.banFailures++
		cooldown = backoffDuration(interval, f.banFailures, 15*time.Minute)
	}
	if retryAfter := retryAfterDelay(err); retryAfter > cooldown {
		cooldown = retryAfter
	}
	if cooldown <= 0 {
		return
	}
	next := time.Now().Add(cooldown)
	if next.After(f.nextRequestAt) {
		f.nextRequestAt = next
	}
}

func (f *PokemonCenterFetcher) recordFetchResult(ctx context.Context, sku SKU, resultErr error) error {
	if f.RequestGate != nil {
		return f.RequestGate.RecordResult(ctx, sku.RetailerID, sku.PollInterval, resultErr)
	}
	f.recordResult(resultErr, sku.PollInterval)
	return nil
}

func isUnauthorized(err error) bool {
	var statusErr interface{ StatusCode() int }
	return errors.As(err, &statusErr) && statusErr.StatusCode() == http.StatusUnauthorized
}
