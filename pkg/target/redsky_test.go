package target

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

const (
	testTCIN    = "95120834"
	testStore   = "2069"
	testAPIKey  = "test-key"
	testVisitor = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// stubFetcher lets tests drive Fetch without a network.
type stubFetcher struct {
	status int
	body   []byte
	err    error

	seenURL     string
	seenHeaders http.Header
}

func (s *stubFetcher) Fetch(_ context.Context, endpoint string, headers http.Header) (int, []byte, error) {
	s.seenURL = endpoint
	s.seenHeaders = headers.Clone()
	return s.status, s.body, s.err
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

func assertErrorRedactsEndpoint(t *testing.T, err error, secret string) {
	t.Helper()
	for current := err; current != nil; current = errors.Unwrap(current) {
		message := fmt.Sprintf("%+v", current)
		if strings.Contains(message, secret) || strings.Contains(message, "key=") {
			t.Fatalf("error exposed endpoint query: %s", message)
		}
	}
}

func TestBuildRedskyURLIsStable(t *testing.T) {
	url := BuildRedskyURL(testTCIN, testStore, testAPIKey, testVisitor)
	for _, want := range []string{
		"tcin=" + testTCIN,
		"store_id=" + testStore,
		"pricing_store_id=" + testStore,
		"key=" + testAPIKey,
		"visitor_id=" + testVisitor,
		"has_pricing_store_id=true",
	} {
		if !strings.Contains(url, want) {
			t.Fatalf("url missing %q, got %s", want, url)
		}
	}
}

func TestProductURLValidatesTCIN(t *testing.T) {
	got, err := ProductURL(testTCIN)
	if err != nil {
		t.Fatalf("ProductURL: %v", err)
	}
	if got != "https://www.target.com/p/-/A-"+testTCIN {
		t.Fatalf("ProductURL = %q", got)
	}
	for _, invalid := range []string{"", "abc", "12/34"} {
		if _, err := ProductURL(invalid); err == nil {
			t.Fatalf("ProductURL accepted %q", invalid)
		}
	}
}

func TestParseRedskyPayload_InStockShipping(t *testing.T) {
	body := []byte(`{
		"data": {
			"product": {
				"fulfillment": {
					"shipping_options": {"availability_status": "IN_STOCK"},
					"scheduled_delivery": {"availability_status": "OUT_OF_STOCK"},
					"store_options": []
				},
				"price": {"current_retail": 26.99}
			}
		}
	}`)
	got, err := ParseRedskyPayload(testTCIN, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !got.AvailableOnline {
		t.Fatalf("expected available_online=true")
	}
	if got.AvailableAtStore {
		t.Fatalf("expected available_at_store=false")
	}
	if got.PriceUSD == nil || *got.PriceUSD != 26.99 {
		t.Fatalf("expected price=26.99, got %+v", got.PriceUSD)
	}
}

func TestParseRedskyPayload_InStockPickup(t *testing.T) {
	body := []byte(`{
		"data": {
			"product": {
				"fulfillment": {
					"shipping_options": {"availability_status": "OUT_OF_STOCK"},
					"scheduled_delivery": {"availability_status": "OUT_OF_STOCK"},
					"store_options": [
						{"in_store_only": {"availability_status": "OUT_OF_STOCK"}, "order_pickup": {"availability_status": "IN_STOCK"}}
					]
				}
			}
		}
	}`)
	got, err := ParseRedskyPayload(testTCIN, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got.AvailableOnline {
		t.Fatalf("expected available_online=false")
	}
	if !got.AvailableAtStore {
		t.Fatalf("expected available_at_store=true")
	}
	if got.PriceUSD != nil {
		t.Fatalf("expected nil price, got %v", *got.PriceUSD)
	}
}

func TestParseRedskyPayload_OutOfStock(t *testing.T) {
	body := []byte(`{
		"data": {
			"product": {
				"fulfillment": {
					"shipping_options": {"availability_status": "OUT_OF_STOCK"},
					"scheduled_delivery": {"availability_status": "OUT_OF_STOCK"},
					"store_options": [
						{"in_store_only": {"availability_status": "OUT_OF_STOCK"}, "order_pickup": {"availability_status": "OUT_OF_STOCK"}}
					]
				},
				"price": {"current_retail": 26.99}
			}
		}
	}`)
	got, err := ParseRedskyPayload(testTCIN, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got.AvailableOnline || got.AvailableAtStore {
		t.Fatalf("expected both false, got %+v", got)
	}
}

func TestParseRedskyPayload_KnownNonBinaryAvailability(t *testing.T) {
	body := []byte(`{
		"data": {
			"product": {
				"fulfillment": {
					"shipping_options": {"availability_status": "UNAVAILABLE"},
					"scheduled_delivery": {"availability_status": "PRE_ORDER_SELLABLE"},
					"store_options": [
						{"in_store_only": {"availability_status": "NOT_SOLD_IN_STORE"}, "order_pickup": {"availability_status": "LIMITED_STOCK"}}
					]
				}
			}
		}
	}`)
	got, err := ParseRedskyPayload(testTCIN, body)
	if err != nil {
		t.Fatalf("parse known availability values: %v", err)
	}
	if got.AvailableOnline {
		t.Fatal("unavailable shipping should not be immediately available")
	}
	if !got.AvailableAtStore {
		t.Fatal("limited pickup stock should be available at store")
	}
	if !got.Preorder {
		t.Fatal("sellable preorder should be preserved")
	}
}

func TestParseRedskyPayload_UnknownAvailabilityDoesNotBecomeOutOfStock(t *testing.T) {
	body := []byte(`{"data":{"product":{"fulfillment":{"shipping_options":{"availability_status":"NEW_TARGET_STATUS"}}}}}`)
	got, err := ParseRedskyPayload(testTCIN, body)
	if err != nil {
		t.Fatalf("parse unknown availability: %v", err)
	}
	if !got.Unknown || got.AvailableOnline || got.AvailableAtStore || got.Preorder {
		t.Fatalf("unknown status was flattened into a known state: %+v", got)
	}
}

func TestParseRedskyPayload_SchemaShift(t *testing.T) {
	body := []byte(`{"data": {}}`)
	_, err := ParseRedskyPayload(testTCIN, body)
	if err == nil {
		t.Fatalf("expected parse error on missing product")
	}
}

func TestParseRedskyPayload_RejectsMissingOrMalformedFulfillment(t *testing.T) {
	tests := map[string]struct {
		body      string
		wantError string
	}{
		"missing":              {body: `{"data":{"product":{"price":{"current_retail":26.99}}}}`, wantError: "missing data.product.fulfillment"},
		"null":                 {body: `{"data":{"product":{"fulfillment":null}}}`, wantError: "fulfillment must be an object"},
		"not an object":        {body: `{"data":{"product":{"fulfillment":[]}}}`, wantError: "fulfillment must be an object"},
		"empty object":         {body: `{"data":{"product":{"fulfillment":{}}}}`, wantError: "fulfillment has no availability status"},
		"null shipping":        {body: `{"data":{"product":{"fulfillment":{"shipping_options":null}}}}`, wantError: "shipping_options must be an object"},
		"missing status":       {body: `{"data":{"product":{"fulfillment":{"shipping_options":{}}}}}`, wantError: "missing availability_status"},
		"null status":          {body: `{"data":{"product":{"fulfillment":{"shipping_options":{"availability_status":null}}}}}`, wantError: "availability_status must be a non-empty string"},
		"store options object": {body: `{"data":{"product":{"fulfillment":{"store_options":{}}}}}`, wantError: "store_options must be an array"},
		"null store option":    {body: `{"data":{"product":{"fulfillment":{"store_options":[null]}}}}`, wantError: "store_options[0] must be an object"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			stock, err := ParseRedskyPayload(testTCIN, []byte(test.body))
			if err == nil {
				t.Fatalf("expected fulfillment error, got stock %+v", stock)
			}
			if test.wantError != "" && !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %q, want branch error containing %q", err, test.wantError)
			}
		})
	}
}

func TestParseRedskyPayload_MalformedBody(t *testing.T) {
	_, err := ParseRedskyPayload(testTCIN, []byte(`{not json`))
	if err == nil {
		t.Fatalf("expected error on malformed body")
	}
}

func TestFetchStock_HappyPath(t *testing.T) {
	sf := &stubFetcher{
		status: 200,
		body: []byte(`{"data":{"product":{
			"fulfillment": {
				"shipping_options": {"availability_status": "IN_STOCK"},
				"scheduled_delivery": {"availability_status": "OUT_OF_STOCK"},
				"store_options": []
			},
			"price": {"current_retail": 59.99}
		}}}`),
	}
	got, err := FetchStock(context.Background(), sf, testTCIN, testStore, testAPIKey, "ua", testVisitor)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.Contains(got.URL, "/A-"+testTCIN) {
		t.Fatalf("wrong url: %s", got.URL)
	}
	if sf.seenHeaders.Get("User-Agent") != "ua" {
		t.Fatalf("headers not propagated")
	}
	if !strings.Contains(sf.seenURL, "tcin="+testTCIN) {
		t.Fatalf("endpoint missing tcin: %s", sf.seenURL)
	}
}

func TestFetchStock_Non2xxSurfaces(t *testing.T) {
	sf := &stubFetcher{status: 403, body: []byte(`{"error":"blocked"}`)}
	_, err := FetchStock(context.Background(), sf, testTCIN, testStore, testAPIKey, "ua", testVisitor)
	if err == nil {
		t.Fatalf("expected error on non-2xx")
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected *HTTPError, got %T", err)
	}
	if httpErr.Status != 403 {
		t.Fatalf("wrong status on error: %d", httpErr.Status)
	}
	var statusErr interface{ StatusCode() int }
	if !errors.As(err, &statusErr) {
		t.Fatalf("expected error with StatusCode, got %T", err)
	}
	if statusErr.StatusCode() != 403 {
		t.Fatalf("wrong status code: %d", statusErr.StatusCode())
	}
}

func TestFetchStock_InvalidTCIN(t *testing.T) {
	sf := &stubFetcher{}
	_, err := FetchStock(context.Background(), sf, "not-a-number", testStore, testAPIKey, "ua", testVisitor)
	if err == nil {
		t.Fatalf("expected error on non-decimal tcin")
	}
}

func TestDefaultFetcherCapsResponseBody(t *testing.T) {
	tests := []struct {
		name      string
		size      int64
		wantError bool
	}{
		{name: "at limit", size: maxRedskyResponseBytes},
		{name: "over limit", size: maxRedskyResponseBytes + 1, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(io.LimitReader(zeroReader{}, tt.size)),
					Header:     make(http.Header),
					Request:    request,
				}, nil
			})}
			status, body, err := (&DefaultFetcher{Client: client}).Fetch(
				context.Background(), "https://example.test/redsky?key=not-secret", nil,
			)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want %d", status, http.StatusOK)
			}
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "size limit") {
					t.Fatalf("expected size-limit error, got %v", err)
				}
				if body != nil {
					t.Fatalf("oversized body should not escape, got %d bytes", len(body))
				}
				return
			}
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if int64(len(body)) != tt.size {
				t.Fatalf("body length = %d, want %d", len(body), tt.size)
			}
		})
	}
}

func TestDefaultFetcherRedactsEndpointFromErrors(t *testing.T) {
	const secret = "api-key-must-not-leak"
	endpoint := "https://example.test/redsky?key=" + secret
	tests := []struct {
		name     string
		endpoint string
		client   *http.Client
		wantKind string
	}{
		{
			name:     "request construction",
			endpoint: "http://[::1?key=" + secret,
			wantKind: "invalid_request",
		},
		{
			name:     "transport",
			endpoint: endpoint,
			client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("transport failed for %s", request.URL.String())
			})},
			wantKind: "transport",
		},
		{
			name:     "response body",
			endpoint: endpoint,
			client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(failingReader{err: fmt.Errorf("read failed for %s", request.URL.String())}),
					Header:     make(http.Header),
					Request:    request,
				}, nil
			})},
			wantKind: "response_io",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := (&DefaultFetcher{Client: tt.client}).Fetch(context.Background(), tt.endpoint, nil)
			if err == nil {
				t.Fatal("expected fetch error")
			}
			var diagnostic interface{ FailureKind() string }
			if !errors.As(err, &diagnostic) || diagnostic.FailureKind() != tt.wantKind {
				t.Fatalf("failure kind = %v, want %q", diagnostic, tt.wantKind)
			}
			assertErrorRedactsEndpoint(t, err, secret)
		})
	}
}

func TestDefaultFetcherPreservesContextFailureClassification(t *testing.T) {
	const secret = "deadline-key-must-not-leak"
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})}
	_, _, err := (&DefaultFetcher{Client: client}).Fetch(
		context.Background(), "https://example.test/redsky?key="+secret, nil,
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline classification, got %v", err)
	}
	var netErr interface{ Timeout() bool }
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected timeout network classification, got %v", err)
	}
	var diagnostic interface{ FailureKind() string }
	if !errors.As(err, &diagnostic) || diagnostic.FailureKind() != "timeout" {
		t.Fatalf("failure kind = %v, want timeout", diagnostic)
	}
	assertErrorRedactsEndpoint(t, err, secret)
}

func TestDefaultFetcherReportsSafeTransportFailureKind(t *testing.T) {
	const secret = "dns-key-must-not-leak"
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "redsky.target.com", IsNotFound: true}
	})}
	_, _, err := (&DefaultFetcher{Client: client}).Fetch(
		context.Background(), "https://example.test/redsky?key="+secret, nil,
	)
	var diagnostic interface{ FailureKind() string }
	if !errors.As(err, &diagnostic) {
		t.Fatalf("expected safe failure diagnostic, got %v", err)
	}
	if diagnostic.FailureKind() != "dns" {
		t.Fatalf("failure kind = %q, want dns", diagnostic.FailureKind())
	}
	assertErrorRedactsEndpoint(t, err, secret)
}

type zeroReader struct{}

func (zeroReader) Read(buffer []byte) (int, error) {
	for index := range buffer {
		buffer[index] = 0
	}
	return len(buffer), nil
}
