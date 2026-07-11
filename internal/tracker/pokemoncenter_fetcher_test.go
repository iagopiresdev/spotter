package tracker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/pkg/pokemoncenter"
)

type pokemonCenterRoundTripFunc func(*http.Request) (*http.Response, error)

func (f pokemonCenterRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type recordingRetailerRequestGate struct {
	reserveErr    error
	resultErr     error
	reserveCalls  int
	resultCalls   int
	retailerIDs   []int64
	intervals     []time.Duration
	lastResultErr error
}

func (g *recordingRetailerRequestGate) Reserve(_ context.Context, retailerID int64, interval time.Duration) error {
	g.reserveCalls++
	g.retailerIDs = append(g.retailerIDs, retailerID)
	g.intervals = append(g.intervals, interval)
	return g.reserveErr
}

func (g *recordingRetailerRequestGate) RecordResult(
	_ context.Context,
	retailerID int64,
	interval time.Duration,
	resultErr error,
) error {
	g.resultCalls++
	g.retailerIDs = append(g.retailerIDs, retailerID)
	g.intervals = append(g.intervals, interval)
	g.lastResultErr = resultErr
	return g.resultErr
}

func pokemonCenterResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func pokemonCenterClient(t *testing.T, transport http.RoundTripper) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create cookie jar: %v", err)
	}
	return &http.Client{Transport: transport, Jar: jar}
}

func TestPokemonCenterFetcherRejectsInvalidReservation(t *testing.T) {
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}
	tests := map[string]*proxy.Proxy{
		"nil reservation": nil,
		"nil client":      {},
		"nil cookie jar":  {HTTPClient: &http.Client{}},
	}
	for name, reservation := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "699-85363"}, reservation); err == nil {
				t.Fatal("invalid reservation was accepted")
			}
		})
	}
}

func TestPokemonCenterFetcherMapsStatusAndReusesSession(t *testing.T) {
	var authCalls atomic.Int32
	var productCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			authCalls.Add(1)
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/699-85363":
			productCalls.Add(1)
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"699-85363"}],
				"_availability":[{"state":"AVAILABLE_FOR_PRE_ORDER"}],
				"_price":[{"purchase-price":[{"amount":59.99,"currency":"USD"}]}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	}))
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}
	reservation := &proxy.Proxy{HTTPClient: client}

	for range 2 {
		observation, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "699-85363"}, reservation)
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		if observation.Status != "preorder" || observation.PriceUSD == nil || *observation.PriceUSD != 59.99 {
			t.Fatalf("observation = %+v", observation)
		}
	}
	if authCalls.Load() != 1 || productCalls.Load() != 2 {
		t.Fatalf("auth calls=%d product calls=%d, want 1 and 2", authCalls.Load(), productCalls.Load())
	}
}

func TestPokemonCenterFetcherRefreshesSessionOnceOnUnauthorized(t *testing.T) {
	var authCalls atomic.Int32
	var productCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			authCalls.Add(1)
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/705E10221":
			if productCalls.Add(1) == 1 {
				return pokemonCenterResponse(http.StatusUnauthorized, `{}`), nil
			}
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"705E10221"}],
				"_availability":[{"state":"AVAILABLE"}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	}))
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}
	observation, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "705E10221"}, &proxy.Proxy{HTTPClient: client})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if observation.Status != "in_stock" || authCalls.Load() != 2 || productCalls.Load() != 2 {
		t.Fatalf("observation=%+v auth=%d product=%d", observation, authCalls.Load(), productCalls.Load())
	}
}

func TestPokemonCenterFetcherPacesEveryRequestAcrossClients(t *testing.T) {
	var requestTimes []time.Time
	transport := pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		requestTimes = append(requestTimes, time.Now())
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/699-85363":
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"699-85363"}],
				"_availability":[{"state":"AVAILABLE"}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	})
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}
	sku := SKU{ExternalID: "699-85363", PollInterval: 40 * time.Millisecond}
	for _, client := range []*http.Client{
		pokemonCenterClient(t, transport),
		pokemonCenterClient(t, transport),
	} {
		reservation := &proxy.Proxy{HTTPClient: client}
		if _, err := fetcher.Fetch(context.Background(), sku, reservation); err != nil {
			t.Fatalf("Fetch: %v", err)
		}
	}
	if len(requestTimes) != 4 {
		t.Fatalf("request count = %d, want 4", len(requestTimes))
	}
	for i := 1; i < len(requestTimes); i++ {
		if gap := requestTimes[i].Sub(requestTimes[i-1]); gap < 30*time.Millisecond {
			t.Fatalf("request gap %d = %s, want at least 30ms", i, gap)
		}
	}
}

func TestPokemonCenterFetcherUsesPersistentGateForEveryRequest(t *testing.T) {
	gate := &recordingRetailerRequestGate{}
	var transportCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/699-85363":
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"699-85363"}],
				"_availability":[{"state":"AVAILABLE"}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	}))
	interval := 30 * time.Second
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent", RequestGate: gate}
	observation, err := fetcher.Fetch(context.Background(), SKU{
		RetailerID:   42,
		ExternalID:   "699-85363",
		PollInterval: interval,
	}, &proxy.Proxy{HTTPClient: client})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if observation.Status != "in_stock" {
		t.Fatalf("observation status = %q", observation.Status)
	}
	if gate.reserveCalls != 2 || gate.resultCalls != 1 || transportCalls.Load() != 2 {
		t.Fatalf("gate reserve=%d result=%d transport=%d, want 2, 1, 2", gate.reserveCalls, gate.resultCalls, transportCalls.Load())
	}
	for index, retailerID := range gate.retailerIDs {
		if retailerID != 42 || gate.intervals[index] != interval {
			t.Fatalf("gate call %d retailer=%d interval=%s", index, retailerID, gate.intervals[index])
		}
	}
	if gate.lastResultErr != nil {
		t.Fatalf("successful fetch recorded result error %v", gate.lastResultErr)
	}
}

func TestPokemonCenterFetcherFailsClosedWhenPersistentGateIsUnavailable(t *testing.T) {
	gateErr := errors.New("database secret.internal:5432 unavailable")
	gate := &recordingRetailerRequestGate{reserveErr: gateErr}
	var transportCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return nil, errors.New("unexpected transport call")
	}))
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent", RequestGate: gate}
	_, err := fetcher.Fetch(context.Background(), SKU{
		RetailerID:   42,
		ExternalID:   "699-85363",
		PollInterval: 30 * time.Second,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, gateErr) {
		t.Fatalf("Fetch error = %v, want gate failure", err)
	}
	if strings.Contains(err.Error(), "secret.internal") {
		t.Fatalf("Fetch error exposed gate details: %v", err)
	}
	if gate.reserveCalls != 1 || gate.resultCalls != 1 {
		t.Fatalf("gate reserve=%d result=%d, want 1, 1", gate.reserveCalls, gate.resultCalls)
	}
	if transportCalls.Load() != 0 {
		t.Fatalf("transport calls = %d, want 0", transportCalls.Load())
	}
}

func TestPokemonCenterFetcherSuppressesObservationWhenGateResultCannotPersist(t *testing.T) {
	gateErr := errors.New("request result unavailable")
	gate := &recordingRetailerRequestGate{resultErr: gateErr}
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/699-85363":
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"699-85363"}],
				"_availability":[{"state":"AVAILABLE"}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	}))
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent", RequestGate: gate}
	observation, err := fetcher.Fetch(context.Background(), SKU{
		RetailerID:   42,
		ExternalID:   "699-85363",
		PollInterval: 30 * time.Second,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, gateErr) {
		t.Fatalf("Fetch error = %v, want result persistence failure", err)
	}
	if observation.Status != "" || observation.PriceUSD != nil || len(observation.Raw) != 0 {
		t.Fatalf("gate result failure returned observation %+v", observation)
	}
}

func TestPokemonCenterFetcherKeepsNetworkTimeoutAfterGateWait(t *testing.T) {
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/tpci-ecommweb-api/auth/get-public-token":
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		case "/tpci-ecommweb-api/product/699-85363":
			return pokemonCenterResponse(http.StatusOK, `{
				"_code":[{"code":"699-85363"}],
				"_availability":[{"state":"AVAILABLE"}]
			}`), nil
		default:
			t.Fatalf("unexpected path %s", request.URL.Path)
			return nil, nil
		}
	}))
	client.Timeout = 15 * time.Millisecond
	pollInterval := 50 * time.Millisecond
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}

	started := time.Now()
	observation, err := fetcher.Fetch(context.Background(), SKU{
		ExternalID:   "699-85363",
		PollInterval: pollInterval,
	}, &proxy.Proxy{HTTPClient: client})
	if err != nil {
		t.Fatalf("Fetch after paced wait: %v", err)
	}
	if observation.Status != "in_stock" {
		t.Fatalf("observation status = %q, want in_stock", observation.Status)
	}
	if elapsed := time.Since(started); elapsed < pollInterval {
		t.Fatalf("fetch completed in %s, want at least the %s gate wait", elapsed, pollInterval)
	}
}

func TestPokemonCenterFetcherAppliesNetworkTimeoutAfterGateWait(t *testing.T) {
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/tpci-ecommweb-api/auth/get-public-token" {
			return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
		}
		<-request.Context().Done()
		return nil, request.Context().Err()
	}))
	networkTimeout := 20 * time.Millisecond
	pollInterval := 50 * time.Millisecond
	client.Timeout = networkTimeout
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}

	started := time.Now()
	_, err := fetcher.Fetch(context.Background(), SKU{
		ExternalID:   "699-85363",
		PollInterval: pollInterval,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want deadline exceeded", err)
	}
	minimumElapsed := pollInterval + networkTimeout - 10*time.Millisecond
	if elapsed := time.Since(started); elapsed < minimumElapsed {
		t.Fatalf("fetch timed out after %s, want gate wait plus network budget of at least %s", elapsed, minimumElapsed)
	}
}

func TestPokemonCenterFetcherHonorsCallerContextAtPacingGate(t *testing.T) {
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("canceled gate waiter reached the transport")
		return nil, nil
	}))
	fetcher := &PokemonCenterFetcher{
		UserAgent:     "test-agent",
		nextRequestAt: time.Now().Add(time.Hour),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err := fetcher.Fetch(ctx, SKU{
		ExternalID:   "699-85363",
		PollInterval: 50 * time.Millisecond,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want caller deadline", err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("canceled gate waiter returned after %s", elapsed)
	}
}

func TestPokemonCenterFetcherBoundsAllowlistCheckAfterPacingGate(t *testing.T) {
	var transportCalls atomic.Int32
	var checkCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return nil, errors.New("unexpected transport call")
	}))
	client.Timeout = 20 * time.Millisecond
	fetcher := &PokemonCenterFetcher{
		UserAgent: "test-agent",
		BeforeRequest: func(ctx context.Context, _ SKU) error {
			if checkCalls.Add(1) == 1 {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}

	started := time.Now()
	_, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "699-85363"}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("allowlist check returned after %s", elapsed)
	}
	if transportCalls.Load() != 0 {
		t.Fatalf("transport calls = %d, want 0", transportCalls.Load())
	}
}

func TestPokemonCenterSessionAppliesRetailerWideBanBackoff(t *testing.T) {
	fetcher := &PokemonCenterFetcher{}
	interval := 30 * time.Second
	fetcher.recordResult(statusTestError{status: http.StatusForbidden}, interval)
	firstDelay := time.Until(fetcher.nextRequestAt)
	if firstDelay < 59*time.Second || firstDelay > 61*time.Second {
		t.Fatalf("first shared ban delay = %s, want about 1m", firstDelay)
	}
	fetcher.recordResult(statusTestError{status: http.StatusTooManyRequests}, interval)
	secondDelay := time.Until(fetcher.nextRequestAt)
	if secondDelay < 119*time.Second || secondDelay > 121*time.Second {
		t.Fatalf("second shared ban delay = %s, want about 2m", secondDelay)
	}
	fetcher.recordResult(&pokemoncenter.HTTPError{
		Status:     http.StatusTooManyRequests,
		RetryAfter: 5 * time.Minute,
	}, interval)
	retryAfterDelay := time.Until(fetcher.nextRequestAt)
	if retryAfterDelay < 299*time.Second || retryAfterDelay > 301*time.Second {
		t.Fatalf("server-directed shared delay = %s, want about 5m", retryAfterDelay)
	}
	fetcher.recordResult(&pokemoncenter.HTTPError{
		Status:     http.StatusTooManyRequests,
		RetryAfter: 2 * time.Hour,
	}, interval)
	cappedDelay := time.Until(fetcher.nextRequestAt)
	if cappedDelay < 59*time.Minute || cappedDelay > 61*time.Minute {
		t.Fatalf("capped server-directed delay = %s, want about 1h", cappedDelay)
	}
	fetcher.recordResult(nil, interval)
	if fetcher.banFailures != 0 {
		t.Fatalf("ban failures = %d, want reset after success", fetcher.banFailures)
	}
}

func TestPokemonCenterFetcherHonorsContextWhileWaitingForTurn(t *testing.T) {
	fetcher := &PokemonCenterFetcher{UserAgent: "test-agent"}
	if err := fetcher.acquireTurn(context.Background()); err != nil {
		t.Fatalf("acquire first turn: %v", err)
	}
	defer fetcher.releaseTurn()

	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("canceled waiter reached the transport")
		return nil, nil
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := fetcher.Fetch(ctx, SKU{ExternalID: "699-85363"}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("canceled waiter returned after %s", elapsed)
	}
}

func TestPokemonCenterFetcherRechecksAllowlistAfterPacing(t *testing.T) {
	var transportCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return nil, errors.New("unexpected transport call")
	}))
	fetcher := &PokemonCenterFetcher{
		UserAgent: "test-agent",
		BeforeRequest: func(context.Context, SKU) error {
			return errSKUNotAllowlisted
		},
	}
	_, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "699-85363"}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, errSKUNotAllowlisted) {
		t.Fatalf("Fetch error = %v, want inactive SKU", err)
	}
	if transportCalls.Load() != 0 {
		t.Fatalf("transport calls = %d, want 0", transportCalls.Load())
	}
	if fetcher.banFailures != 0 || !fetcher.nextRequestAt.IsZero() {
		t.Fatalf("inactive SKU changed retailer backoff: failures=%d next=%s", fetcher.banFailures, fetcher.nextRequestAt)
	}
}

func TestPokemonCenterFetcherDoesNotReservePersistentSlotForInactiveSKU(t *testing.T) {
	gate := &recordingRetailerRequestGate{}
	var transportCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(*http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return nil, errors.New("unexpected transport call")
	}))
	fetcher := &PokemonCenterFetcher{
		UserAgent:     "test-agent",
		RequestGate:   gate,
		BeforeRequest: func(context.Context, SKU) error { return errSKUNotAllowlisted },
	}
	_, err := fetcher.Fetch(context.Background(), SKU{
		RetailerID:   42,
		ExternalID:   "699-85363",
		PollInterval: 30 * time.Second,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, errSKUNotAllowlisted) {
		t.Fatalf("Fetch error = %v, want inactive SKU", err)
	}
	if gate.reserveCalls != 0 || gate.resultCalls != 0 || transportCalls.Load() != 0 {
		t.Fatalf("inactive fetch gate reserve=%d result=%d transport=%d", gate.reserveCalls, gate.resultCalls, transportCalls.Load())
	}
}

func TestPokemonCenterFetcherRechecksBeforeEveryPersistentReservation(t *testing.T) {
	gate := &recordingRetailerRequestGate{}
	var checkCalls atomic.Int32
	var transportCalls atomic.Int32
	client := pokemonCenterClient(t, pokemonCenterRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		if request.URL.Path != "/tpci-ecommweb-api/auth/get-public-token" {
			t.Fatalf("inactive product request reached transport: %s", request.URL.Path)
		}
		return pokemonCenterResponse(http.StatusOK, `{"role":"CATALOG_BROWSER"}`), nil
	}))
	fetcher := &PokemonCenterFetcher{
		UserAgent:   "test-agent",
		RequestGate: gate,
		BeforeRequest: func(context.Context, SKU) error {
			if checkCalls.Add(1) >= 4 {
				return errSKUNotAllowlisted
			}
			return nil
		},
	}
	_, err := fetcher.Fetch(context.Background(), SKU{
		RetailerID:   42,
		ExternalID:   "699-85363",
		PollInterval: 30 * time.Second,
	}, &proxy.Proxy{HTTPClient: client})
	if !errors.Is(err, errSKUNotAllowlisted) {
		t.Fatalf("Fetch error = %v, want inactive SKU", err)
	}
	if checkCalls.Load() != 4 {
		t.Fatalf("allowlist checks = %d, want 4", checkCalls.Load())
	}
	if gate.reserveCalls != 1 || gate.resultCalls != 1 || transportCalls.Load() != 1 {
		t.Fatalf("gate reserve=%d result=%d transport=%d, want 1, 1, 1", gate.reserveCalls, gate.resultCalls, transportCalls.Load())
	}
}
