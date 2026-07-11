package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStdoutNotifierWritesHumanAlert(t *testing.T) {
	var output bytes.Buffer
	notifier := &StdoutNotifier{Writer: &output}
	message := Message{
		EventID:       11,
		Retailer:      "pokemoncenter_us",
		ExternalSKU:   "SKU-11",
		Label:         "Test product",
		Status:        "in_stock",
		ObservedPrice: floatPointer(19.99),
		PriceCeiling:  floatPointer(20),
		PriceState:    "within_ceiling",
		ProductURL:    "https://www.pokemoncenter.com/product/SKU-11/",
		Actionable:    true,
	}
	if err := notifier.Send(context.Background(), message); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for _, expected := range []string{"READY: POKEMONCENTER US", "Test product", "$19.99", message.ProductURL} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("output missing %q: %s", expected, output.String())
		}
	}
}

func TestMessageTextSanitizesLegacyControlCharacters(t *testing.T) {
	message := Message{
		EventID:     12,
		Retailer:    "pokemoncenter_us",
		ExternalSKU: "SKU-12\nFAKE-LINK",
		Label:       "Product\x1b[31m\nInjected",
		Status:      "in_stock",
	}
	text := message.Text()
	if strings.ContainsAny(text, "\r\x1b") || strings.Contains(text, "\nInjected") || strings.Contains(text, "\nFAKE-LINK") {
		t.Fatalf("message retained control-character injection: %q", text)
	}
}

func TestTelegramNotifierSendsPlainTextRequest(t *testing.T) {
	const token = "12345:TEST_TOKEN_VALUE"
	requestSeen := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			t.Errorf("method = %s", request.Method)
		}
		if request.URL.Path != "/bot"+token+"/sendMessage" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type = %q", request.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		requestSeen <- body
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	notifier, err := NewTelegramNotifier(TelegramConfig{
		BotToken: token,
		ChatID:   "-100123",
		BaseURL:  server.URL,
	})
	if err != nil {
		t.Fatalf("NewTelegramNotifier: %v", err)
	}
	message := Message{EventID: 12, Label: "Plain <text>", ExternalSKU: "SKU-12", Status: "preorder"}
	if err := notifier.Send(context.Background(), message); err != nil {
		t.Fatalf("Send: %v", err)
	}
	body := <-requestSeen
	var request struct {
		ChatID                string `json:"chat_id"`
		Text                  string `json:"text"`
		DisableWebPagePreview bool   `json:"disable_web_page_preview"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if request.ChatID != "-100123" || !strings.Contains(request.Text, "Plain <text>") || request.DisableWebPagePreview {
		t.Fatalf("request = %+v", request)
	}
	if strings.Contains(string(body), "parse_mode") {
		t.Fatalf("request unexpectedly enabled Telegram markup: %s", body)
	}
	if printed := fmt.Sprintf("%+v", notifier); strings.Contains(printed, token) {
		t.Fatalf("printable notifier exposed bot token: %s", printed)
	}
}

func TestTelegramNotifierReturnsRedactedStableErrors(t *testing.T) {
	const token = "67890:TEST_TOKEN_VALUE"
	const providerBody = "provider diagnostic body"
	tests := map[string]struct {
		handler http.Handler
		want    string
	}{
		"http failure": {
			handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				http.Error(writer, providerBody, http.StatusBadGateway)
			}),
			want: "telegram_http_failed",
		},
		"invalid response": {
			handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = writer.Write([]byte(`{"ok":false,"description":"` + providerBody + `"}`))
			}),
			want: "telegram_response_invalid",
		},
		"oversized response": {
			handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = writer.Write(bytes.Repeat([]byte("x"), int(maxTelegramResponseBytes+1)))
			}),
			want: "telegram_response_too_large",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(test.handler)
			defer server.Close()
			notifier, err := NewTelegramNotifier(TelegramConfig{
				BotToken: token,
				ChatID:   "123",
				BaseURL:  server.URL,
			})
			if err != nil {
				t.Fatalf("NewTelegramNotifier: %v", err)
			}
			err = notifier.Send(context.Background(), Message{EventID: 13, Label: "Test"})
			if err == nil || failureCode(t, err) != test.want {
				t.Fatalf("Send error = %v, want code %q", err, test.want)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), providerBody) {
				t.Fatalf("error exposed provider data: %v", err)
			}
		})
	}

	disconnect := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, _, err := writer.(http.Hijacker).Hijack()
		if err == nil {
			_ = connection.Close()
		}
	}))
	defer disconnect.Close()
	notifier, err := NewTelegramNotifier(TelegramConfig{
		BotToken: token,
		ChatID:   "123",
		BaseURL:  disconnect.URL,
	})
	if err != nil {
		t.Fatalf("NewTelegramNotifier: %v", err)
	}
	err = notifier.Send(context.Background(), Message{EventID: 14})
	if err == nil || failureCode(t, err) != "telegram_transport_failed" {
		t.Fatalf("transport error = %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), disconnect.URL) {
		t.Fatalf("transport error exposed request details: %v", err)
	}
}

func TestTelegramNotifierClassifiesRateLimitForDurableRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = writer.Write([]byte(`{"ok":false,"parameters":{"retry_after":17}}`))
	}))
	defer server.Close()
	notifier, err := NewTelegramNotifier(TelegramConfig{
		BotToken: "12345:TEST_TOKEN_VALUE",
		ChatID:   "123",
		BaseURL:  server.URL,
	})
	if err != nil {
		t.Fatalf("NewTelegramNotifier: %v", err)
	}
	err = notifier.Send(context.Background(), Message{EventID: 16})
	if err == nil || failureCode(t, err) != "telegram_rate_limited" {
		t.Fatalf("rate limit error = %v", err)
	}
	retryable, ok := err.(interface{ Retryable() bool })
	if !ok || !retryable.Retryable() {
		t.Fatalf("rate limit error is not retryable: %v", err)
	}
	directed, ok := err.(interface{ RetryAfterDuration() time.Duration })
	if !ok || directed.RetryAfterDuration() != 17*time.Second {
		t.Fatalf("retry after = %v, want 17s", directed)
	}
	if got := telegramRetryAfter(int64((24 * time.Hour) / time.Second)); got != maxTelegramRetryAfter {
		t.Fatalf("oversized retry after = %s, want %s", got, maxTelegramRetryAfter)
	}
}

func TestTelegramNotifierRetriesRecoverableConfigurationStatuses(t *testing.T) {
	for _, status := range []int{
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusRequestTimeout,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(status)
				_, _ = writer.Write([]byte(`{"ok":false}`))
			}))
			defer server.Close()
			notifier, err := NewTelegramNotifier(TelegramConfig{
				BotToken: "12345:TEST_TOKEN_VALUE",
				ChatID:   "123",
				BaseURL:  server.URL,
			})
			if err != nil {
				t.Fatalf("NewTelegramNotifier: %v", err)
			}
			err = notifier.Send(context.Background(), Message{EventID: 17})
			if err == nil || failureCode(t, err) != "telegram_http_rejected" {
				t.Fatalf("status %d error = %v", status, err)
			}
			retryable, ok := err.(interface{ Retryable() bool })
			if !ok || !retryable.Retryable() {
				t.Fatalf("status %d is not retryable: %v", status, err)
			}
		})
	}
}

func TestTelegramNotifierRejectsUnsafeConfiguration(t *testing.T) {
	for name, config := range map[string]TelegramConfig{
		"missing token": {ChatID: "123"},
		"missing chat":  {BotToken: "123:TEST"},
		"named chat":    {BotToken: "123:TEST", ChatID: "@operator"},
		"zero chat":     {BotToken: "123:TEST", ChatID: "0"},
		"padded chat":   {BotToken: "123:TEST", ChatID: "00123"},
		"userinfo URL": {
			BotToken: "123:TEST",
			ChatID:   "123",
			BaseURL:  "https://user@example.com",
		},
		"query URL": {
			BotToken: "123:TEST",
			ChatID:   "123",
			BaseURL:  "https://example.com?token=value",
		},
		"non-http URL": {
			BotToken: "123:TEST",
			ChatID:   "123",
			BaseURL:  "ftp://example.com",
		},
		"non-loopback HTTP URL": {
			BotToken: "123:TEST",
			ChatID:   "123",
			BaseURL:  "http://example.com",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewTelegramNotifier(config); err == nil {
				t.Fatal("configuration was accepted")
			}
		})
	}
}

func TestTelegramNotifierDoesNotFollowRedirects(t *testing.T) {
	var redirectTargetCalled atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirectTargetCalled.Store(true)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	notifier, err := NewTelegramNotifier(TelegramConfig{
		BotToken: "12345:TEST_TOKEN_VALUE",
		ChatID:   "123",
		BaseURL:  server.URL,
	})
	if err != nil {
		t.Fatalf("NewTelegramNotifier: %v", err)
	}
	err = notifier.Send(context.Background(), Message{EventID: 15})
	if err == nil || failureCode(t, err) != "telegram_http_rejected" {
		t.Fatalf("redirect error = %v", err)
	}
	if redirectTargetCalled.Load() {
		t.Fatal("Telegram notifier followed a redirect containing its token path")
	}
}
