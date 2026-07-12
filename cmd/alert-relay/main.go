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
	"github.com/iagopiresdev/spotter/internal/processhealth"
)

const alertConsumerName = alert.ConsumerName

const alertProcessHealthStopTimeout = 3 * time.Second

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
		log.Error("alert relay stopped", "failure_code", relayRuntimeFailureCode(err))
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
	consumerReady := make(chan struct{}, 1)
	consumer := &eventbus.Consumer{
		Name:           cfg.ConsumerName,
		DSN:            cfg.DSN,
		DB:             db,
		Log:            log,
		Handler:        handler.Handle,
		Ready:          consumerReady,
		RetryThreshold: cfg.RetryThreshold,
		RetryBase:      cfg.RetryBase,
		RetryMax:       cfg.RetryMax,
	}
	consumerCtx, stopConsumer := context.WithCancel(ctx)
	defer stopConsumer()
	consumerDone := make(chan error, 1)
	go func() { consumerDone <- consumer.Run(consumerCtx) }()
	select {
	case <-consumerReady:
	case consumerErr := <-consumerDone:
		return normalizeConsumerResult(consumerCtx, consumerErr)
	case <-ctx.Done():
		stopConsumer()
		return normalizeConsumerResult(consumerCtx, <-consumerDone)
	}

	healthCtx, healthCancel := context.WithTimeout(ctx, 10*time.Second)
	processRun, err := processhealth.Register(healthCtx, db, processhealth.ProcessAlertRelay)
	healthCancel()
	if err != nil {
		stopConsumer()
		<-consumerDone
		if ctx.Err() != nil {
			return nil
		}
		return relayError("alert_process_health_unavailable")
	}
	log.Info("alert relay process registered",
		"process", processhealth.ProcessAlertRelay,
		"instance_id", processRun.InstanceID(),
	)
	if cfg.Ready != nil {
		select {
		case cfg.Ready <- struct{}{}:
		default:
		}
	}

	runErr := processhealth.Supervise(ctx, processRun.Monitor, func(runCtx context.Context) error {
		select {
		case consumerErr := <-consumerDone:
			return normalizeConsumerResult(consumerCtx, consumerErr)
		case <-runCtx.Done():
			stopConsumer()
			consumerErr := <-consumerDone
			if normalized := normalizeConsumerResult(consumerCtx, consumerErr); normalized != nil {
				return normalized
			}
			return runCtx.Err()
		}
	})
	stopCode, resultErr := alertProcessOutcome(runErr)
	stopCtx, stopCancel := context.WithTimeout(context.Background(), alertProcessHealthStopTimeout)
	stopErr := processRun.Stop(stopCtx, stopCode)
	stopCancel()
	if stopErr != nil && !errors.Is(stopErr, processhealth.ErrRunFenced) {
		log.Error("alert relay shutdown failed", "failure_code", "alert_process_health_stop_failed")
	}
	if finalErr := alertShutdownResult(resultErr, stopErr); finalErr != nil {
		return finalErr
	}
	log.Info("alert relay stopped", "consumer", cfg.ConsumerName)
	return nil
}

func normalizeConsumerResult(consumerCtx context.Context, err error) error {
	if err == nil && consumerCtx.Err() == nil {
		return relayError("alert_consumer_stopped")
	}
	if errors.Is(err, context.Canceled) && consumerCtx.Err() != nil {
		return nil
	}
	return err
}

func alertShutdownResult(primaryErr, stopErr error) error {
	if primaryErr != nil {
		return primaryErr
	}
	if stopErr != nil && !errors.Is(stopErr, processhealth.ErrRunFenced) {
		return relayError("alert_process_health_stop_failed")
	}
	return nil
}

func alertProcessOutcome(runErr error) (string, error) {
	if errors.Is(runErr, processhealth.ErrHeartbeatUnavailable) {
		return "alert_relay_process_health_unavailable", relayError("alert_process_health_unavailable")
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return "alert_relay_runtime_failed", runErr
	}
	return "alert_relay_stopped", nil
}

func relayRuntimeFailureCode(err error) string {
	type failureCoder interface {
		FailureCode() string
	}
	var coded failureCoder
	if errors.As(err, &coded) {
		return coded.FailureCode()
	}
	return "alert_relay_runtime_failed"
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
