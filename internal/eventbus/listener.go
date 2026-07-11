package eventbus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type listenerOpener func(context.Context, string, string) (*pgx.Conn, error)

const reconnectLockRetryLimit = 3

func openListener(ctx context.Context, dsn, consumerName string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("eventbus.Consumer: connect listener: %w", err)
	}
	closeOnError := func(err error) (*pgx.Conn, error) {
		closeListener(conn)
		return nil, err
	}

	var locked bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_try_advisory_lock($1, hashtext($2))`,
		consumerLockScope,
		consumerName,
	).Scan(&locked); err != nil {
		return closeOnError(fmt.Errorf("eventbus.Consumer: acquire singleton lock: %w", err))
	}
	if !locked {
		return closeOnError(fmt.Errorf("%w: %q", ErrConsumerAlreadyRunning, consumerName))
	}
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ChannelName}.Sanitize()); err != nil {
		return closeOnError(fmt.Errorf("eventbus.Consumer: LISTEN: %w", err))
	}
	return conn, nil
}

func reopenListener(
	ctx context.Context,
	dsn string,
	consumerName string,
	retryDelay time.Duration,
	open listenerOpener,
) (*pgx.Conn, error) {
	if open == nil {
		return nil, errors.New("eventbus: nil listener opener")
	}
	lockFailures := 0
	for {
		listener, err := open(ctx, dsn, consumerName)
		if err == nil {
			return listener, nil
		}
		if errors.Is(err, ErrConsumerAlreadyRunning) {
			// A dropped backend can retain its session lock briefly. Retry a
			// bounded number of times; pg_try_advisory_lock still makes it
			// impossible to succeed while a healthy peer owns the lock.
			lockFailures++
			if lockFailures >= reconnectLockRetryLimit {
				return nil, err
			}
		}
		if err := waitForRetry(ctx, retryDelay); err != nil {
			return nil, err
		}
	}
}

func closeListener(conn *pgx.Conn) {
	if conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}
