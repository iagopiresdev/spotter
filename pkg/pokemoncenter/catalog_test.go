package pokemoncenter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	testSKU       = "10-10377-109"
	testUserAgent = "spotter-catalog-test"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func response(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func clientWithJar(t *testing.T, transport http.RoundTripper) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create cookie jar: %v", err)
	}
	return &http.Client{Transport: transport, Jar: jar}
}

func productBody(sku, state string, amount float64) string {
	return fmt.Sprintf(`{
		"_code":[{"code":%q}],
		"_definition":[{"display-name":"Booster Bundle"}],
		"_availability":[{"state":%q}],
		"_price":[{"list-price":[{"amount":%.2f,"currency":"USD"}]}]
	}`, sku, state, amount)
}

func TestProductURLAcceptsCurrentSKUShapes(t *testing.T) {
	for _, sku := range []string{"699-85363", "10-10377-109", "705E10221"} {
		got, err := ProductURL(sku)
		if err != nil {
			t.Fatalf("ProductURL(%q): %v", sku, err)
		}
		want := "https://www.pokemoncenter.com/product/" + sku + "/"
		if got != want {
			t.Fatalf("ProductURL(%q) = %q, want %q", sku, got, want)
		}
	}
	for _, sku := range []string{"", "a", "../checkout", "sku?token=secret", strings.Repeat("A", 65)} {
		if _, err := ProductURL(sku); err == nil {
			t.Fatalf("ProductURL(%q) accepted an invalid SKU", sku)
		}
	}
}

func TestAuthenticateCatalogUsesPublicSessionContract(t *testing.T) {
	client := clientWithJar(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.Path != "/tpci-ecommweb-api/auth/get-public-token" {
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
		for key, want := range map[string]string{
			"Accept":         "application/json",
			"Accept-Version": "1",
			"Content-Type":   "application/x-www-form-urlencoded;charset=utf-8",
			"User-Agent":     testUserAgent,
			"X-Store-Locale": "en-us",
			"X-Store-Scope":  "pokemon",
		} {
			if got := request.Header.Get(key); got != want {
				t.Fatalf("%s = %q, want %q", key, got, want)
			}
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		values, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if values.Get("username") != "" || values.Get("password") != "" ||
			values.Get("grant_type") != "password" || values.Get("role") != catalogRole || values.Get("scope") != catalogScope {
			t.Fatalf("unexpected catalog form: %s", body)
		}
		resp := response(http.StatusOK, "application/json", `{"role":"CATALOG_BROWSER","scope":"pokemon"}`)
		resp.Header.Add("Set-Cookie", "pc_session=test-session; Path=/; Secure; HttpOnly")
		return resp, nil
	}))

	if err := AuthenticateCatalog(context.Background(), client, testUserAgent); err != nil {
		t.Fatalf("AuthenticateCatalog: %v", err)
	}
	if cookies := client.Jar.Cookies(mustURL(t, catalogAPIBase)); len(cookies) != 1 || cookies[0].Name != "pc_session" {
		t.Fatalf("catalog cookies = %+v, want pc_session", cookies)
	}
}

func TestFetchProductUsesSessionCookieWithoutBearer(t *testing.T) {
	client := clientWithJar(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Path != "/tpci-ecommweb-api/product/"+testSKU {
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "" {
			t.Fatalf("Authorization = %q, want empty", got)
		}
		cookie, err := request.Cookie("pc_session")
		if err != nil || cookie.Value != "test-session" {
			t.Fatalf("session cookie = %+v, err=%v", cookie, err)
		}
		return response(http.StatusOK, "application/json", productBody(testSKU, "AVAILABLE", 26.94)), nil
	}))
	client.Jar.SetCookies(mustURL(t, catalogAPIBase), []*http.Cookie{{Name: "pc_session", Value: "test-session", Path: "/", Secure: true}})

	product, err := FetchProduct(context.Background(), client, testSKU, testUserAgent)
	if err != nil {
		t.Fatalf("FetchProduct: %v", err)
	}
	if product.Status != StatusInStock || product.PriceUSD == nil || *product.PriceUSD != 26.94 {
		t.Fatalf("product = %+v", product)
	}
}

func TestParseProductMapsAvailability(t *testing.T) {
	tests := map[string]Status{
		"AVAILABLE":                StatusInStock,
		"AVAILABLE_FOR_PRE_ORDER":  StatusPreorder,
		"AVAILABLE_FOR_BACK_ORDER": StatusUnknown,
		"OUT_OF_STOCK":             StatusOutOfStock,
		"NOT_AVAILABLE":            StatusOutOfStock,
		"NEW_STATE":                StatusUnknown,
	}
	for state, wanted := range tests {
		t.Run(state, func(t *testing.T) {
			product, err := ParseProduct(testSKU, []byte(productBody(testSKU, state, 26.94)))
			if err != nil {
				t.Fatalf("ParseProduct: %v", err)
			}
			if product.Status != wanted {
				t.Fatalf("status = %q, want %q", product.Status, wanted)
			}
		})
	}
}

func TestParseProductUsesVariantAvailabilityAndPurchasePrice(t *testing.T) {
	body := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_definition":[{"display-name":"Booster Bundle"}],
		"_availability":[{"state":"OUT_OF_STOCK"}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-A"}],"_availability":[{"state":"OUT_OF_STOCK"}]},
			{"_code":[{"code":"10-10377-109-B"}],"_availability":[{"state":"AVAILABLE"}],"_price":[{"purchase-price":[{"amount":"24.99","currency":"USD"}]}]}
		]}]
	}`)
	product, err := ParseProduct(testSKU, body)
	if err != nil {
		t.Fatalf("ParseProduct: %v", err)
	}
	if product.Status != StatusInStock || product.PriceUSD == nil || *product.PriceUSD != 24.99 {
		t.Fatalf("product = %+v", product)
	}
}

func TestParseProductUsesConcreteOutOfStockOverUnknownSibling(t *testing.T) {
	body := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-A"}],"_availability":[{"state":"OUT_OF_STOCK"}]},
			{"_code":[{"code":"10-10377-109-B"}],"_availability":[{"state":"AVAILABLE_FOR_BACK_ORDER"}]}
		]}]
	}`)
	product, err := ParseProduct(testSKU, body)
	if err != nil {
		t.Fatalf("ParseProduct: %v", err)
	}
	if product.Status != StatusOutOfStock {
		t.Fatalf("status = %q, want %q", product.Status, StatusOutOfStock)
	}

	allUnknown := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-A"}],"_availability":[{"state":"AVAILABLE_FOR_BACK_ORDER"}]},
			{"_code":[{"code":"10-10377-109-B"}],"_availability":[{"state":"NEW_STATE"}]}
		]}]
	}`)
	product, err = ParseProduct(testSKU, allUnknown)
	if err != nil {
		t.Fatalf("ParseProduct all unknown: %v", err)
	}
	if product.Status != StatusUnknown {
		t.Fatalf("all-unknown status = %q, want %q", product.Status, StatusUnknown)
	}
}

func TestParseProductUsesOnlyTheRequestedVariant(t *testing.T) {
	body := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_availability":[{"state":"AVAILABLE"}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-A"}],"_availability":[{"state":"AVAILABLE"}],"_price":[{"purchase-price":[{"amount":99.99,"currency":"USD"}]}]},
			{"_code":[{"code":"10-10377-109-B"}],"_availability":[{"state":"OUT_OF_STOCK"}],"_price":[{"purchase-price":[{"amount":24.99,"currency":"USD"}]}]}
		]}]
	}`)
	product, err := ParseProduct("10-10377-109-B", body)
	if err != nil {
		t.Fatalf("ParseProduct: %v", err)
	}
	if product.Status != StatusOutOfStock || product.PriceUSD == nil || *product.PriceUSD != 24.99 {
		t.Fatalf("product = %+v", product)
	}
}

func TestParseProductDoesNotInheritRootAvailabilityForRequestedVariant(t *testing.T) {
	body := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_availability":[{"state":"AVAILABLE"}],
		"_price":[{"purchase-price":[{"amount":999.99,"currency":"USD"}]}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-B"}],"_availability":[{"state":"AVAILABLE"}]}
		]}]
	}`)
	product, err := ParseProduct("10-10377-109-B", body)
	if err != nil {
		t.Fatalf("ParseProduct: %v", err)
	}
	if product.PriceUSD != nil {
		t.Fatalf("requested variant inherited root price: %+v", product)
	}

	missingAvailability := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_availability":[{"state":"AVAILABLE"}],
		"_items":[{"_element":[
			{"_code":[{"code":"10-10377-109-B"}]}
		]}]
	}`)
	if _, err := ParseProduct("10-10377-109-B", missingAvailability); err == nil {
		t.Fatal("requested variant without availability inherited the root state")
	}
}

func TestParseProductIgnoresEmptyMoneyAmount(t *testing.T) {
	body := []byte(`{
		"_code":[{"code":"10-10377-109"}],
		"_availability":[{"state":"AVAILABLE"}],
		"_price":[{"purchase-price":[{"amount":"","currency":"USD"}]}]
	}`)
	product, err := ParseProduct(testSKU, body)
	if err != nil {
		t.Fatalf("ParseProduct: %v", err)
	}
	if product.Status != StatusInStock || product.PriceUSD != nil {
		t.Fatalf("product = %+v", product)
	}
}

func TestParseProductFailsClosed(t *testing.T) {
	tests := map[string]string{
		"malformed JSON":       `{`,
		"missing availability": `{"_code":[{"code":"10-10377-109"}]}`,
		"mismatched SKU":       productBody("699-85363", "AVAILABLE", 10),
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseProduct(testSKU, []byte(body)); err == nil {
				t.Fatal("invalid response was accepted")
			}
		})
	}
}

func TestChallengeBodyIsNeverStock(t *testing.T) {
	for _, body := range []string{
		`<html><body>Request unsuccessful. Incapsula incident ID: 123</body></html>`,
		`{"errorCode":15,"incidentId":"redacted"}`,
		`{"errorCode": 15, "message":"blocked"}`,
	} {
		_, err := ParseProduct(testSKU, []byte(body))
		var challenge *ChallengeError
		if !errors.As(err, &challenge) || !challenge.BanSignal() {
			t.Fatalf("error = %v, want ChallengeError", err)
		}
	}
}

func TestFetchProductReturnsTypedHTTPError(t *testing.T) {
	client := clientWithJar(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		resp := response(http.StatusTooManyRequests, "application/json", `{"messages":"slow down"}`)
		resp.Header.Set("Retry-After", "120")
		return resp, nil
	}))
	_, err := FetchProduct(context.Background(), client, testSKU, testUserAgent)
	var statusErr *HTTPError
	if !errors.As(err, &statusErr) || statusErr.StatusCode() != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want HTTP 429", err)
	}
	if statusErr.RetryAfterDuration() != 2*time.Minute {
		t.Fatalf("retry after = %s, want 2m", statusErr.RetryAfterDuration())
	}
}

func TestParseRetryAfterSupportsHTTPDateAndBoundsValues(t *testing.T) {
	now := time.Date(2026, time.July, 10, 12, 0, 0, 0, time.UTC)
	date := now.Add(3 * time.Minute).Format(http.TimeFormat)
	if got := parseRetryAfter(date, now); got != 3*time.Minute {
		t.Fatalf("date retry after = %s, want 3m", got)
	}
	if got := parseRetryAfter("999999999", now); got != 24*time.Hour {
		t.Fatalf("bounded retry after = %s, want 24h", got)
	}
	for _, raw := range []string{"", "invalid", "-1", "0"} {
		if got := parseRetryAfter(raw, now); got != 0 {
			t.Fatalf("parseRetryAfter(%q) = %s, want 0", raw, got)
		}
	}
}

func TestFetchProductCapsResponseAndSanitizesTransportErrors(t *testing.T) {
	t.Run("response cap", func(t *testing.T) {
		client := clientWithJar(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(http.StatusOK, "application/json", strings.Repeat("x", int(maxResponseBytes)+1)), nil
		}))
		_, err := FetchProduct(context.Background(), client, testSKU, testUserAgent)
		if err == nil || !strings.Contains(err.Error(), "size limit") {
			t.Fatalf("error = %v, want size limit", err)
		}
	})

	t.Run("transport sanitization", func(t *testing.T) {
		secret := "secret-query-value"
		client := clientWithJar(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("dial failed for %s?token=%s", request.URL, secret)
		}))
		_, err := FetchProduct(context.Background(), client, testSKU, testUserAgent)
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "token=") {
			t.Fatalf("transport error was not sanitized: %v", err)
		}
	})

	t.Run("client timeout sanitization", func(t *testing.T) {
		secret := "secret-query-value"
		client := clientWithJar(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  http.MethodGet,
				URL: "https://www.pokemoncenter.com/product?token=" + secret,
				Err: context.DeadlineExceeded,
			}
		}))
		_, err := FetchProduct(context.Background(), client, testSKU, testUserAgent)
		if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "token=") {
			t.Fatalf("client timeout was not sanitized: %v", err)
		}
	})
}

func TestAuthenticateCatalogRequiresCookieJar(t *testing.T) {
	err := AuthenticateCatalog(context.Background(), &http.Client{}, testUserAgent)
	if err == nil || !strings.Contains(err.Error(), "cookie jar") {
		t.Fatalf("error = %v, want cookie jar requirement", err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	return parsed
}
