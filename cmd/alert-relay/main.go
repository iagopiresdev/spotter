// Command alert-relay delivers durable Spotter availability alerts.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/iagopiresdev/spotter/internal/alert"
	"github.com/iagopiresdev/spotter/internal/eventbus"
)

const alertConsumerName = alert.ConsumerName

type config struct {
	DSN                string
	ConsumerName       string
	Driver             string
	TelegramTokenFile  string
	TelegramChatID     string
	TelegramAPIBaseURL string
	RetryThreshold     int
	RetryBase          time.Duration
	RetryMax           time.Duration
	Stdout             io.Writer
	Ready              chan<- struct{}
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	cfg := configFromEnv(os.Getenv)
	cfg.Stdout = os.Stdout
	if err := run(ctx, cfg, log); err != nil {
		log.Error("alert relay stopped", "failure_code", "alert_relay_runtime_failed")
		os.Exit(1)
	}
}

func configFromEnv(getenv func(string) string) config {
	driver := strings.ToLower(strings.TrimSpace(getenv("SPOTTER_ALERT_DRIVER")))
	if driver == "" {
		driver = "stdout"
	}
	return config{
		DSN:               strings.TrimSpace(getenv("DATABASE_URL")),
		ConsumerName:      alertConsumerName,
		Driver:            driver,
		TelegramTokenFile: strings.TrimSpace(getenv("TELEGRAM_BOT_TOKEN_FILE")),
		TelegramChatID:    strings.TrimSpace(getenv("TELEGRAM_CHAT_ID")),
		RetryThreshold:    eventbus.DefaultRetryThreshold,
		RetryBase:         eventbus.DefaultRetryBase,
		RetryMax:          eventbus.DefaultRetryMax,
	}
}

func run(ctx context.Context, cfg config, log *slog.Logger) error {
	if cfg.DSN == "" {
		return relayError("alert_database_url_missing")
	}
	if cfg.ConsumerName == "" {
		return relayError("alert_consumer_name_missing")
	}
	if log == nil {
		log = slog.Default()
	}

	notifier, err := buildNotifier(cfg)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", cfg.DSN)
	if err != nil {
		return fmt.Errorf("alert relay: open database: %w", err)
	}
	defer db.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("alert relay: ping database: %w", err)
	}

	handler := &alert.Handler{
		Builder:  &alert.Builder{DB: db},
		Notifier: notifier,
	}
	consumer := &eventbus.Consumer{
		Name:           cfg.ConsumerName,
		DSN:            cfg.DSN,
		DB:             db,
		Log:            log,
		Handler:        handler.Handle,
		Ready:          cfg.Ready,
		RetryThreshold: cfg.RetryThreshold,
		RetryBase:      cfg.RetryBase,
		RetryMax:       cfg.RetryMax,
	}
	if err := consumer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	log.Info("alert relay stopped", "consumer", cfg.ConsumerName)
	return nil
}

func buildNotifier(cfg config) (alert.Notifier, error) {
	switch cfg.Driver {
	case "stdout":
		if cfg.Stdout == nil {
			return nil, relayError("alert_stdout_unconfigured")
		}
		return &alert.StdoutNotifier{Writer: cfg.Stdout}, nil
	case "telegram":
		token, err := readTelegramToken(cfg.TelegramTokenFile)
		if err != nil {
			return nil, err
		}
		notifier, err := alert.NewTelegramNotifier(alert.TelegramConfig{
			BotToken: token,
			ChatID:   cfg.TelegramChatID,
			BaseURL:  cfg.TelegramAPIBaseURL,
		})
		if err != nil {
			return nil, relayError("alert_telegram_configuration_invalid")
		}
		return notifier, nil
	default:
		return nil, relayError("alert_driver_unsupported")
	}
}
