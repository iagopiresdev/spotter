// Command eventbus-relay runs Spotter's diagnostic Postgres subscriber.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/iagopiresdev/spotter/internal/eventbus"
)

const diagnosticConsumerName = "spotter.diagnostic-relay.v1"

type config struct {
	DSN          string
	ConsumerName string
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	cfg := config{
		DSN:          os.Getenv("DATABASE_URL"),
		ConsumerName: diagnosticConsumerName,
	}
	if err := run(ctx, cfg, log); err != nil {
		log.Error("eventbus relay stopped", "failure_code", "relay_runtime_failed")
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, log *slog.Logger) error {
	if cfg.DSN == "" {
		return errors.New("eventbus relay: DATABASE_URL is required")
	}
	if cfg.ConsumerName == "" {
		return errors.New("eventbus relay: consumer name is required")
	}
	if log == nil {
		log = slog.Default()
	}

	db, err := sql.Open("pgx", cfg.DSN)
	if err != nil {
		return fmt.Errorf("eventbus relay: open database: %w", err)
	}
	defer db.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("eventbus relay: ping database: %w", err)
	}

	consumer := &eventbus.Consumer{
		Name:    cfg.ConsumerName,
		DSN:     cfg.DSN,
		DB:      db,
		Log:     log,
		Handler: diagnosticHandler(log, cfg.ConsumerName),
	}
	if err := consumer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	log.Info("eventbus relay stopped")
	return nil
}

func diagnosticHandler(log *slog.Logger, consumerName string) eventbus.Handler {
	return func(_ context.Context, row eventbus.Row) error {
		log.Info("eventbus: event observed",
			"consumer", consumerName,
			"event_id", row.ID,
			"event_type", row.Type,
			"trace_id", row.TraceID)
		return nil
	}
}
