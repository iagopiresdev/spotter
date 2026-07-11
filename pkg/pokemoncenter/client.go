package pokemoncenter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	catalogAPIBase     = "https://www.pokemoncenter.com/tpci-ecommweb-api"
	maxResponseBytes   = int64(2 << 20)
	catalogRole        = "CATALOG_BROWSER"
	catalogScope       = "pokemon"
	catalogStoreLocale = "en-us"
)

// HTTPError represents an unsuccessful catalog response without retaining its
// body, cookies, or incident details.
type HTTPError struct {
	Operation  string
	Status     int
	SKU        string
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	if e.SKU == "" {
		return fmt.Sprintf("pokemoncenter: %s returned status=%d", e.Operation, e.Status)
	}
	return fmt.Sprintf("pokemoncenter: %s returned status=%d sku=%s", e.Operation, e.Status, e.SKU)
}

// StatusCode exposes the response status to tracker retry and proxy health logic.
func (e *HTTPError) StatusCode() int { return e.Status }

// RetryAfterDuration exposes a sanitized server pacing hint without retaining
// response headers.
func (e *HTTPError) RetryAfterDuration() time.Duration { return e.RetryAfter }

// ChallengeError represents a defense or incident response returned with a
// successful HTTP status. It is never flattened into an out-of-stock result.
type ChallengeError struct {
	Operation string
	SKU       string
}

func (e *ChallengeError) Error() string {
	if e.SKU == "" {
		return fmt.Sprintf("pokemoncenter: %s returned a storefront challenge", e.Operation)
	}
	return fmt.Sprintf("pokemoncenter: %s returned a storefront challenge sku=%s", e.Operation, e.SKU)
}

// BanSignal tells the proxy pool that the response was a defense page even if
// the server used HTTP 200.
func (*ChallengeError) BanSignal() bool { return true }

// AuthenticateCatalog opens the same cookie-backed public catalog session used
// by the Pokemon Center storefront. It never sends account credentials.
func AuthenticateCatalog(ctx context.Context, client *http.Client, userAgent string) error {
	if client == nil {
		return errors.New("pokemoncenter: catalog authentication requires an HTTP client")
	}
	if client.Jar == nil {
		return errors.New("pokemoncenter: catalog authentication requires a cookie jar")
	}
	if strings.TrimSpace(userAgent) == "" {
		return errors.New("pokemoncenter: catalog authentication requires a user agent")
	}

	form := url.Values{
		"grant_type": {"password"},
		"password":   {""},
		"role":       {catalogRole},
		"scope":      {catalogScope},
		"username":   {""},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, catalogAPIBase+"/auth/get-public-token", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("pokemoncenter: build catalog authentication request")
	}
	setCatalogHeaders(req.Header, userAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")

	body, err := execute(ctx, client, req, "catalog authentication", "")
	if err != nil {
		return err
	}
	var response struct {
		Role  string   `json:"role"`
		Roles []string `json:"roles"`
		Scope string   `json:"scope"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return errors.New("pokemoncenter: catalog authentication returned malformed JSON")
	}
	if response.Role != catalogRole && !containsString(response.Roles, catalogRole) {
		return errors.New("pokemoncenter: catalog authentication did not grant the catalog browser role")
	}
	return nil
}

// FetchProduct reads one explicitly allowlisted SKU from the public catalog.
// The client must already hold the public-session cookies.
func FetchProduct(ctx context.Context, client *http.Client, sku, userAgent string) (Product, error) {
	if client == nil {
		return Product{}, errors.New("pokemoncenter: product fetch requires an HTTP client")
	}
	if err := validateSKU(sku); err != nil {
		return Product{}, err
	}
	if strings.TrimSpace(userAgent) == "" {
		return Product{}, errors.New("pokemoncenter: product fetch requires a user agent")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, catalogAPIBase+"/product/"+url.PathEscape(sku), nil)
	if err != nil {
		return Product{}, errors.New("pokemoncenter: build product request")
	}
	setCatalogHeaders(req.Header, userAgent)
	req.Header.Set("Content-Type", "application/json")
	body, err := execute(ctx, client, req, "product", sku)
	if err != nil {
		return Product{}, err
	}
	return ParseProduct(sku, body)
}

func setCatalogHeaders(headers http.Header, userAgent string) {
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Version", "1")
	headers.Set("User-Agent", userAgent)
	headers.Set("X-Store-Locale", catalogStoreLocale)
	headers.Set("X-Store-Scope", catalogScope)
}

func execute(ctx context.Context, client *http.Client, req *http.Request, operation, sku string) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, sanitizedTransportError(ctx, operation, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, errors.New("pokemoncenter: read " + operation + " response")
	}
	if int64(len(body)) > maxResponseBytes {
		return nil, errors.New("pokemoncenter: " + operation + " response exceeds size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{
			Operation:  operation,
			Status:     resp.StatusCode,
			SKU:        sku,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
	}
	if looksLikeChallenge(body) {
		return nil, &ChallengeError{Operation: operation, SKU: sku}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, errors.New("pokemoncenter: " + operation + " returned non-JSON content")
	}
	return body, nil
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	const maximum = 24 * time.Hour
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > int64(maximum/time.Second) {
			return maximum
		}
		return time.Duration(seconds) * time.Second
	}
	date, err := http.ParseTime(raw)
	if err != nil {
		return 0
	}
	delay := date.Sub(now)
	if delay <= 0 {
		return 0
	}
	if delay > maximum {
		return maximum
	}
	return delay
}

func sanitizedTransportError(ctx context.Context, operation string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	type safeTransportError interface {
		error
		SafeTransportError() bool
	}
	var safeErr safeTransportError
	if errors.As(err, &safeErr) && safeErr.SafeTransportError() {
		return safeErr
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("pokemoncenter: %s request failed (timeout): %w", operation, context.DeadlineExceeded)
	}
	kind := "transport"
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		kind = "timeout"
	} else if errors.Is(err, syscall.ECONNREFUSED) {
		kind = "connection_refused"
	} else if errors.Is(err, syscall.ECONNRESET) {
		kind = "connection_reset"
	}
	return fmt.Errorf("pokemoncenter: %s request failed (%s)", operation, kind)
}
