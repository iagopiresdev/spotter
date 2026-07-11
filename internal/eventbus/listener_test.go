package eventbus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestReopenListenerRetriesTransientFailures(t *testing.T) {
	want := new(pgx.Conn)
	attempts := 0
	listener, err := reopenListener(
		context.Background(),
		"test-dsn",
		"test-consumer",
		time.Millisecond,
		func(context.Context, string, string) (*pgx.Conn, error) {
			attempts++
			if attempts < 3 {
				return nil, errors.New("temporary listener failure")
			}
			return want, nil
		},
	)
	if err != nil {
		t.Fatalf("reopenListener: %v", err)
	}
	if listener != want || attempts != 3 {
		t.Fatalf("listener=%p attempts=%d, want %p and 3", listener, attempts, want)
	}
}

func TestReopenListenerStopsWhenAnotherConsumerOwnsLock(t *testing.T) {
	attempts := 0
	_, err := reopenListener(
		context.Background(),
		"test-dsn",
		"test-consumer",
		time.Millisecond,
		func(context.Context, string, string) (*pgx.Conn, error) {
			attempts++
			return nil, fmt.Errorf("wrapped: %w", ErrConsumerAlreadyRunning)
		},
	)
	if !errors.Is(err, ErrConsumerAlreadyRunning) || attempts != reconnectLockRetryLimit {
		t.Fatalf("error=%v attempts=%d", err, attempts)
	}
}

func TestReopenListenerRecoversAfterStaleSelfLock(t *testing.T) {
	want := new(pgx.Conn)
	attempts := 0
	listener, err := reopenListener(
		context.Background(),
		"test-dsn",
		"test-consumer",
		time.Millisecond,
		func(context.Context, string, string) (*pgx.Conn, error) {
			attempts++
			if attempts < reconnectLockRetryLimit {
				return nil, fmt.Errorf("stale backend: %w", ErrConsumerAlreadyRunning)
			}
			return want, nil
		},
	)
	if err != nil {
		t.Fatalf("reopenListener: %v", err)
	}
	if listener != want || attempts != reconnectLockRetryLimit {
		t.Fatalf("listener=%p attempts=%d, want %p and %d", listener, attempts, want, reconnectLockRetryLimit)
	}
}
