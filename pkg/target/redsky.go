// Package target implements the Redsky stock endpoint parser + fetcher for
// target.com. Redsky is the public HTTP API that Target's own PDP frontend
// calls; the `key` parameter is the same public identifier the site loads on
// every request and is not a credential.
//
// Ported from the TypeScript reference (parseRedskyPayload). Behaviour and
// field semantics are preserved so shared golden fixtures work on both.
package target

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// RedskyBase is the versioned Redsky PDP endpoint. Kept as a var so
	// tests can point it at a stub without a build tag.
	RedskyBase = "https://redsky.target.com/redsky_aggregations/v1/web/pdp_client_v1"

	defaultTimeout = 10 * time.Second
)

// Stock is the parsed availability + price view of a Redsky payload.
type Stock struct {
	TCIN             string          `json:"tcin"`
	AvailableOnline  bool            `json:"available_online"`
	AvailableAtStore bool            `json:"available_at_store"`
	PriceUSD         *float64        `json:"price_usd"`
	URL              string          `json:"url"`
	Raw              json.RawMessage `json:"raw,omitempty"`
}

// Fetcher lets tests inject a stub. Every implementation must respect ctx.
type Fetcher interface {
	Fetch(ctx context.Context, endpoint string, headers http.Header) (status int, body []byte, err error)
}

// BuildRedskyURL is a pure helper. Kept public so tests can compare against
// golden URLs without exercising the fetcher.
func BuildRedskyURL(tcin, storeID, apiKey, visitorID string) string {
	q := url.Values{}
	q.Set("key", apiKey)
	q.Set("tcin", tcin)
	q.Set("store_id", storeID)
	q.Set("pricing_store_id", storeID)
	q.Set("has_pricing_store_id", "true")
	q.Set("has_financing_options", "true")
	q.Set("visitor_id", visitorID)
	q.Set("has_size_context", "true")
	return RedskyBase + "?" + q.Encode()
}

// ParseRedskyPayload turns a raw JSON body into a Stock, minus URL.
// The parser is intentionally forgiving: missing optional keys yield false /
// nil, not errors. Only "data.product is entirely absent" is fatal, since
// that indicates a schema shift rather than a stock question.
func ParseRedskyPayload(tcin string, body []byte) (Stock, error) {
	var envelope struct {
		Data struct {
			Product map[string]json.RawMessage `json:"product"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return Stock{}, fmt.Errorf("target: parse envelope: %w", err)
	}
	if len(envelope.Data.Product) == 0 {
		return Stock{}, errors.New("target: payload missing data.product")
	}
	prod := envelope.Data.Product

	var fulfillment struct {
		Shipping struct {
			AvailabilityStatus string `json:"availability_status"`
		} `json:"shipping_options"`
		Scheduled struct {
			AvailabilityStatus string `json:"availability_status"`
		} `json:"scheduled_delivery"`
		StoreOpts []struct {
			InStore struct {
				AvailabilityStatus string `json:"availability_status"`
			} `json:"in_store_only"`
			OrderPickup struct {
				AvailabilityStatus string `json:"availability_status"`
			} `json:"order_pickup"`
		} `json:"store_options"`
	}
	if raw, ok := prod["fulfillment"]; ok {
		_ = json.Unmarshal(raw, &fulfillment)
	}

	availableOnline := fulfillment.Shipping.AvailabilityStatus == "IN_STOCK" ||
		fulfillment.Scheduled.AvailabilityStatus == "IN_STOCK"

	availableAtStore := false
	for _, opt := range fulfillment.StoreOpts {
		if opt.InStore.AvailabilityStatus == "IN_STOCK" ||
			opt.OrderPickup.AvailabilityStatus == "IN_STOCK" {
			availableAtStore = true
			break
		}
	}

	var priceUSD *float64
	if raw, ok := prod["price"]; ok {
		var price struct {
			CurrentRetail *float64 `json:"current_retail"`
		}
		if err := json.Unmarshal(raw, &price); err == nil {
			priceUSD = price.CurrentRetail
		}
	}

	return Stock{
		TCIN:             tcin,
		AvailableOnline:  availableOnline,
		AvailableAtStore: availableAtStore,
		PriceUSD:         priceUSD,
		Raw:              body,
	}, nil
}

// FetchStock performs an end-to-end read against Redsky, then parses.
// It is the single call the tracker makes per SKU per tick.
func FetchStock(ctx context.Context, f Fetcher, tcin, storeID, apiKey, userAgent, visitorID string) (Stock, error) {
	if !isDecimal(tcin) {
		return Stock{}, fmt.Errorf("target: invalid tcin %q", tcin)
	}
	endpoint := BuildRedskyURL(tcin, storeID, apiKey, visitorID)

	headers := http.Header{}
	headers.Set("User-Agent", userAgent)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Language", "en-US,en;q=0.9")

	status, body, err := f.Fetch(ctx, endpoint, headers)
	if err != nil {
		return Stock{}, fmt.Errorf("target: fetch: %w", err)
	}
	if status < 200 || status >= 300 {
		return Stock{}, &HTTPError{Status: status, TCIN: tcin}
	}

	parsed, err := ParseRedskyPayload(tcin, body)
	if err != nil {
		return Stock{}, err
	}
	parsed.URL = fmt.Sprintf("https://www.target.com/p/-/A-%s", tcin)
	return parsed, nil
}

// HTTPError is returned when Redsky answers with a non-2xx status. Callers
// inspect Status to bucket the failure (403 → captcha_wall / retailer_403,
// 429 → retailer_429, etc.).
type HTTPError struct {
	Status int
	TCIN   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("target: redsky returned status=%d tcin=%s", e.Status, e.TCIN)
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// DefaultFetcher is a small net/http-backed fetcher. Production wires the
// tracker's proxied fetcher instead; this is here for canaries and tests.
type DefaultFetcher struct {
	Client  *http.Client
	Timeout time.Duration
}

// Fetch performs the request and returns status + body. It never returns
// a nil body; on transport errors the body is nil-length.
func (d *DefaultFetcher) Fetch(ctx context.Context, endpoint string, headers http.Header) (int, []byte, error) {
	client := d.Client
	if client == nil {
		timeout := d.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		client = &http.Client{Timeout: timeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
