package tracker

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

type targetRoundTripFunc func(*http.Request) (*http.Response, error)

func (f targetRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestTargetFetcherRejectsMissingProxyClient(t *testing.T) {
	tests := []struct {
		name      string
		proxy     *proxy.Proxy
		wantError string
	}{
		{name: "nil proxy", wantError: "requires a proxy reservation"},
		{name: "nil client", proxy: &proxy.Proxy{}, wantError: "has no HTTP client"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fetcher := &TargetFetcher{APIKey: "test-key", StoreID: "2069", UserAgent: "spotter-test"}
			_, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "95120834"}, tt.proxy)
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("expected error containing %q, got %v", tt.wantError, err)
			}
		})
	}
}

func TestTargetFetcherPreservesPreorderStatus(t *testing.T) {
	client := &http.Client{Transport: targetRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := `{"data":{"product":{"fulfillment":{"shipping_options":{"availability_status":"PRE_ORDER_SELLABLE"}}}}}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	})}
	fetcher := &TargetFetcher{APIKey: "test-key", StoreID: "2069", UserAgent: "spotter-test"}
	observation, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "95120834"}, &proxy.Proxy{HTTPClient: client})
	if err != nil {
		t.Fatalf("fetch preorder: %v", err)
	}
	if observation.Status != "preorder" {
		t.Fatalf("status = %q, want preorder", observation.Status)
	}
}

func TestTargetFetcherPreservesUnknownStatus(t *testing.T) {
	client := &http.Client{Transport: targetRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := `{"data":{"product":{"fulfillment":{"shipping_options":{"availability_status":"NEW_TARGET_STATUS"}}}}}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	})}
	fetcher := &TargetFetcher{APIKey: "test-key", StoreID: "2069", UserAgent: "spotter-test"}
	observation, err := fetcher.Fetch(context.Background(), SKU{ExternalID: "95120834"}, &proxy.Proxy{HTTPClient: client})
	if err != nil {
		t.Fatalf("fetch unknown status: %v", err)
	}
	if observation.Status != "unknown" {
		t.Fatalf("status = %q, want unknown", observation.Status)
	}
}
