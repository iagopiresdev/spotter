package alert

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
	"time"

	"github.com/iagopiresdev/spotter/internal/eventbus"
)

const maxTelegramResponseBytes = int64(64 << 10)

const telegramRequestTimeout = 15 * time.Second

const maxTelegramRetryAfter = time.Hour

type Notifier interface {
	Send(context.Context, Message) error
}

type Handler struct {
	Builder  *Builder
	Notifier Notifier
}

func (h *Handler) Handle(ctx context.Context, row eventbus.Row) error {
	if h.Builder == nil || h.Notifier == nil {
		return codedError("alert_handler_unconfigured")
	}
	message, err := h.Builder.Build(ctx, row)
	if err != nil || message == nil {
		return err
	}
	return h.Notifier.Send(ctx, *message)
}

type StdoutNotifier struct {
	Writer io.Writer
}

func (n *StdoutNotifier) Send(_ context.Context, message Message) error {
	if n.Writer == nil {
		return codedError("alert_stdout_unconfigured")
	}
	_, err := fmt.Fprintln(n.Writer, message.Text())
	if err != nil {
		return retryableCodedError("alert_stdout_write_failed", 0)
	}
	return nil
}

type TelegramConfig struct {
	BotToken string
	ChatID   string
	BaseURL  string
}

type TelegramNotifier struct {
	baseURL string
	token   func() string
	chatID  string
	client  *http.Client
}

func NewTelegramNotifier(config TelegramConfig) (*TelegramNotifier, error) {
	token := strings.TrimSpace(config.BotToken)
	chatID := strings.TrimSpace(config.ChatID)
	if token == "" || chatID == "" {
		return nil, errors.New("alert: Telegram bot token and chat ID are required")
	}
	parsedChatID, err := strconv.ParseInt(chatID, 10, 64)
	if err != nil || parsedChatID == 0 || strconv.FormatInt(parsedChatID, 10) != chatID {
		return nil, errors.New("alert: Telegram chat ID must be a nonzero signed integer")
	}
	baseURL := strings.TrimRight(config.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.telegram.org"
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("alert: invalid Telegram API base URL")
	}
	if parsed.Scheme == "http" && !telegramLoopbackHost(parsed.Hostname()) {
		return nil, errors.New("alert: insecure Telegram API base URL")
	}
	tokenValue := token
	return &TelegramNotifier{
		baseURL: baseURL,
		token:   func() string { return tokenValue },
		chatID:  chatID,
		client: &http.Client{
			Timeout: telegramRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func telegramLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (n *TelegramNotifier) Send(ctx context.Context, message Message) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":                  n.chatID,
		"text":                     message.Text(),
		"disable_web_page_preview": false,
	})
	if err != nil {
		return codedError("telegram_request_invalid")
	}
	// Telegram requires the bot token in its request path. Keep it out of the
	// notifier's printable endpoint state and construct that URL only for Send.
	endpoint := n.baseURL + "/bot" + url.PathEscape(n.token()) + "/sendMessage"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return codedError("telegram_request_invalid")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := n.client.Do(request)
	if err != nil {
		return retryableCodedError("telegram_transport_failed", 0)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxTelegramResponseBytes+1))
	if err != nil {
		return retryableCodedError("telegram_response_read_failed", 0)
	}
	if int64(len(responseBody)) > maxTelegramResponseBytes {
		return retryableCodedError("telegram_response_too_large", 0)
	}
	var result struct {
		OK         bool `json:"ok"`
		Parameters struct {
			RetryAfter int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	decodeErr := json.Unmarshal(responseBody, &result)
	if response.StatusCode == http.StatusTooManyRequests {
		return retryableCodedError("telegram_rate_limited", telegramRetryAfter(result.Parameters.RetryAfter))
	}
	if response.StatusCode >= 500 {
		return retryableCodedError("telegram_http_failed", 0)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if retryableTelegramStatus(response.StatusCode) {
			return retryableCodedError("telegram_http_rejected", 0)
		}
		return codedError("telegram_http_rejected")
	}
	if decodeErr != nil || !result.OK {
		return retryableCodedError("telegram_response_invalid", 0)
	}
	return nil
}

func retryableTelegramStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusRequestTimeout:
		return true
	default:
		return false
	}
}

func telegramRetryAfter(seconds int64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	maximumSeconds := int64(maxTelegramRetryAfter / time.Second)
	if seconds > maximumSeconds {
		seconds = maximumSeconds
	}
	return time.Duration(seconds) * time.Second
}
