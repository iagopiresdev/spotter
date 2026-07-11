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
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

const (
	// RedskyBase is the versioned Redsky PDP endpoint.
	RedskyBase = "https://redsky.target.com/redsky_aggregations/v1/web/pdp_client_v1"

	defaultTimeout         = 10 * time.Second
	maxRedskyResponseBytes = int64(2 << 20)
)

// Stock is the parsed availability + price view of a Redsky payload.
type Stock struct {
	TCIN             string          `json:"tcin"`
	AvailableOnline  bool            `json:"available_online"`
	AvailableAtStore bool            `json:"available_at_store"`
	Preorder         bool            `json:"preorder"`
	Unknown          bool            `json:"unknown"`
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

// ProductURL returns Target's stable public product page for a TCIN.
func ProductURL(tcin string) (string, error) {
	if !isDecimal(tcin) {
		return "", fmt.Errorf("target: invalid tcin %q", tcin)
	}
	return fmt.Sprintf("https://www.target.com/p/-/A-%s", tcin), nil
}

// ParseRedskyPayload turns a raw JSON body into a Stock, minus URL.
// Missing price data is allowed, but fulfillment must retain at least one
// recognizable availability field. Otherwise a schema shift could look like
// a legitimate out-of-stock response.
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

	rawFulfillment, ok := prod["fulfillment"]
	if !ok {
		return Stock{}, errors.New("target: payload missing data.product.fulfillment")
	}
	fulfillment, err := parseFulfillment(rawFulfillment)
	if err != nil {
		return Stock{}, err
	}

	availableOnline := fulfillment.shipping.available() ||
		fulfillment.scheduled.available()
	preorder := fulfillment.shipping.preorder() || fulfillment.scheduled.preorder()
	unknown := fulfillment.shipping.unknown() || fulfillment.scheduled.unknown()

	availableAtStore := false
	for _, option := range fulfillment.storeOptions {
		if option.inStore.available() || option.orderPickup.available() {
			availableAtStore = true
		}
		preorder = preorder || option.inStore.preorder() || option.orderPickup.preorder()
		unknown = unknown || option.inStore.unknown() || option.orderPickup.unknown()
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
		Preorder:         preorder,
		Unknown:          unknown,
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
	parsed.URL, err = ProductURL(tcin)
	if err != nil {
		return Stock{}, err
	}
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

// StatusCode exposes the response status without requiring error-text parsing.
func (e *HTTPError) StatusCode() int {
	return e.Status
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

// Fetch performs the request and returns status plus a size-bounded body.
// Failure paths return no response bytes.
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
		return 0, nil, sanitizedFetchError("build request", err)
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, sanitizedFetchError("send request", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRedskyResponseBytes+1))
	if err != nil {
		return resp.StatusCode, nil, sanitizedFetchError("read response", err)
	}
	if int64(len(body)) > maxRedskyResponseBytes {
		return resp.StatusCode, nil, errors.New("target: redsky response exceeds size limit")
	}
	return resp.StatusCode, body, nil
}

type availabilityOption struct {
	status string
}

func (o availabilityOption) available() bool {
	return o.status == "IN_STOCK" || o.status == "LIMITED_STOCK"
}

func (o availabilityOption) preorder() bool {
	return o.status == "PRE_ORDER_SELLABLE"
}

func (o availabilityOption) unknown() bool {
	switch o.status {
	case "", "IN_STOCK", "LIMITED_STOCK", "PRE_ORDER_SELLABLE",
		"OUT_OF_STOCK", "UNAVAILABLE", "NOT_SOLD_IN_STORE",
		"PRE_ORDER_UNSELLABLE", "DISCONTINUED":
		return false
	default:
		return true
	}
}

type storeOption struct {
	inStore     availabilityOption
	orderPickup availabilityOption
}

type fulfillmentPayload struct {
	shipping     availabilityOption
	scheduled    availabilityOption
	storeOptions []storeOption
}

func parseFulfillment(raw json.RawMessage) (fulfillmentPayload, error) {
	const path = "data.product.fulfillment"
	fields, err := decodeJSONObject(raw, path)
	if err != nil {
		return fulfillmentPayload{}, err
	}

	var fulfillment fulfillmentPayload
	shipping, hasShipping, err := parseAvailabilityField(fields, "shipping_options", path)
	if err != nil {
		return fulfillmentPayload{}, err
	}
	fulfillment.shipping = shipping
	scheduled, hasScheduled, err := parseAvailabilityField(fields, "scheduled_delivery", path)
	if err != nil {
		return fulfillmentPayload{}, err
	}
	fulfillment.scheduled = scheduled

	hasStoreStatus := false
	if rawStoreOptions, ok := fields["store_options"]; ok {
		fulfillment.storeOptions, hasStoreStatus, err = parseStoreOptions(rawStoreOptions)
		if err != nil {
			return fulfillmentPayload{}, err
		}
	}
	if !hasShipping && !hasScheduled && !hasStoreStatus {
		return fulfillmentPayload{}, errors.New("target: payload fulfillment has no availability status")
	}
	return fulfillment, nil
}

func parseStoreOptions(raw json.RawMessage) ([]storeOption, bool, error) {
	var rawOptions []json.RawMessage
	if err := json.Unmarshal(raw, &rawOptions); err != nil || rawOptions == nil {
		return nil, false, errors.New("target: payload data.product.fulfillment.store_options must be an array")
	}

	options := make([]storeOption, 0, len(rawOptions))
	hasStatus := false
	for index, rawOption := range rawOptions {
		path := fmt.Sprintf("data.product.fulfillment.store_options[%d]", index)
		fields, err := decodeJSONObject(rawOption, path)
		if err != nil {
			return nil, false, err
		}
		var option storeOption
		inStore, hasInStore, err := parseAvailabilityField(fields, "in_store_only", path)
		if err != nil {
			return nil, false, err
		}
		option.inStore = inStore
		orderPickup, hasOrderPickup, err := parseAvailabilityField(fields, "order_pickup", path)
		if err != nil {
			return nil, false, err
		}
		option.orderPickup = orderPickup
		hasStatus = hasStatus || hasInStore || hasOrderPickup
		options = append(options, option)
	}
	return options, hasStatus, nil
}

func parseAvailabilityField(fields map[string]json.RawMessage, name, parentPath string) (availabilityOption, bool, error) {
	raw, ok := fields[name]
	if !ok {
		return availabilityOption{}, false, nil
	}
	path := parentPath + "." + name
	optionFields, err := decodeJSONObject(raw, path)
	if err != nil {
		return availabilityOption{}, false, err
	}
	rawStatus, ok := optionFields["availability_status"]
	if !ok {
		return availabilityOption{}, false, fmt.Errorf("target: payload %s missing availability_status", path)
	}
	var status string
	if err := json.Unmarshal(rawStatus, &status); err != nil || status == "" {
		return availabilityOption{}, false, fmt.Errorf("target: payload %s.availability_status must be a non-empty string", path)
	}
	return availabilityOption{status: status}, true, nil
}

func decodeJSONObject(raw json.RawMessage, path string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("target: payload %s must be an object", path)
	}
	return fields, nil
}

type requestError struct {
	operation string
	kind      string
	cause     error
	timeout   bool
}

func (e *requestError) Error() string {
	return fmt.Sprintf("target: redsky %s failed (%s)", e.operation, e.kind)
}

func (e *requestError) Unwrap() error {
	return e.cause
}

func (e *requestError) FailureKind() string {
	return e.kind
}

func (e *requestError) Timeout() bool {
	return e.timeout
}

func (e *requestError) Temporary() bool {
	return e.timeout
}

func sanitizedFetchError(operation string, err error) error {
	requestErr := &requestError{operation: operation, kind: "io"}
	safeInput := err
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		safeInput = urlErr.Err
	}
	switch {
	case errors.Is(err, context.Canceled):
		requestErr.kind = "canceled"
		requestErr.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		requestErr.kind = "timeout"
		requestErr.cause = context.DeadlineExceeded
		requestErr.timeout = true
	case operation == "build request":
		requestErr.kind = "invalid_request"
	case errors.Is(safeInput, io.ErrUnexpectedEOF):
		requestErr.kind = "unexpected_eof"
		requestErr.cause = io.ErrUnexpectedEOF
	case errors.Is(safeInput, io.EOF):
		requestErr.kind = "eof"
		requestErr.cause = io.EOF
	default:
		var dnsErr *net.DNSError
		var netErr net.Error
		var errno syscall.Errno
		switch {
		case errors.As(safeInput, &dnsErr):
			requestErr.kind = "dns"
			requestErr.timeout = dnsErr.Timeout()
		case errors.As(safeInput, &errno):
			requestErr.kind = "network"
			requestErr.cause = errno
		case errors.As(safeInput, &netErr):
			requestErr.kind = "network"
			requestErr.timeout = netErr.Timeout()
		case operation == "send request":
			requestErr.kind = "transport"
		case operation == "read response":
			requestErr.kind = "response_io"
		}
	}
	return requestErr
}
