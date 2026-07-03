package target

import (
	"context"
	"errors"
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

func TestParseRedskyPayload_SchemaShift(t *testing.T) {
	body := []byte(`{"data": {}}`)
	_, err := ParseRedskyPayload(testTCIN, body)
	if err == nil {
		t.Fatalf("expected parse error on missing product")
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
}

func TestFetchStock_InvalidTCIN(t *testing.T) {
	sf := &stubFetcher{}
	_, err := FetchStock(context.Background(), sf, "not-a-number", testStore, testAPIKey, "ua", testVisitor)
	if err == nil {
		t.Fatalf("expected error on non-decimal tcin")
	}
}
