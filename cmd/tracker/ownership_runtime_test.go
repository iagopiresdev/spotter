package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

type failingOwnershipChecker struct {
	err error
}

func (checker failingOwnershipChecker) Check(context.Context) error {
	return checker.err
}

type blockingOwnershipChecker struct {
	started chan<- struct{}
}

func (checker blockingOwnershipChecker) Check(ctx context.Context) error {
	close(checker.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestRunWithTrackerOwnershipCancelsRuntimeOnOwnershipLoss(t *testing.T) {
	checkErr := errors.New("owning session lost")
	runtimeCanceled := make(chan struct{})
	started := time.Now()
	err := runWithTrackerOwnership(
		context.Background(),
		failingOwnershipChecker{err: checkErr},
		func(ctx context.Context) error {
			<-ctx.Done()
			close(runtimeCanceled)
			return ctx.Err()
		},
	)
	if !errors.Is(err, errTrackerOwnershipLost) || !errors.Is(err, checkErr) {
		t.Fatalf("run error = %v, want ownership loss", err)
	}
	select {
	case <-runtimeCanceled:
	default:
		t.Fatal("runtime was not canceled after ownership loss")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("ownership loss took %s to stop runtime", elapsed)
	}
}

func TestRunWithTrackerOwnershipPreservesRuntimeFailure(t *testing.T) {
	runtimeErr := errors.New("runtime failed")
	err := runWithTrackerOwnership(
		context.Background(),
		failingOwnershipChecker{err: errors.New("unused check")},
		func(context.Context) error { return runtimeErr },
	)
	if !errors.Is(err, runtimeErr) {
		t.Fatalf("run error = %v, want runtime failure", err)
	}
}

func TestRunWithTrackerOwnershipTreatsCanceledCheckAsShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	err := runWithTrackerOwnership(
		ctx,
		blockingOwnershipChecker{started: started},
		func(runCtx context.Context) error {
			<-started
			cancel()
			<-runCtx.Done()
			return runCtx.Err()
		},
	)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errTrackerOwnershipLost) {
		t.Fatalf("run error = %v, want normal cancellation", err)
	}
}

func TestRunWithTrackerOwnershipRejectsInvalidInputs(t *testing.T) {
	if err := runWithTrackerOwnership(context.Background(), nil, func(context.Context) error { return nil }); err == nil {
		t.Fatal("nil ownership was accepted")
	}
	if err := runWithTrackerOwnership(context.Background(), failingOwnershipChecker{}, nil); err == nil {
		t.Fatal("nil runtime was accepted")
	}
}
