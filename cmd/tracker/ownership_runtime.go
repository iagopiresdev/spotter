package main

import (
	"context"
	"errors"
	"time"
)

const (
	trackerOwnershipCheckInterval = time.Second
	trackerOwnershipCheckTimeout  = 2 * time.Second
)

var errTrackerOwnershipLost = errors.New("tracker_ownership_lost")

type trackerOwnershipChecker interface {
	Check(context.Context) error
}

func runWithTrackerOwnership(
	ctx context.Context,
	ownership trackerOwnershipChecker,
	run func(context.Context) error,
) error {
	if ownership == nil {
		return errors.New("tracker ownership monitor: nil ownership")
	}
	if run == nil {
		return errors.New("tracker ownership monitor: nil runtime")
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		err := monitorTrackerOwnership(runCtx, ownership)
		if errors.Is(err, errTrackerOwnershipLost) {
			cancel()
		}
		done <- err
	}()

	runErr := run(runCtx)
	cancel()
	monitorErr := <-done
	if errors.Is(monitorErr, errTrackerOwnershipLost) {
		return monitorErr
	}
	return runErr
}

func monitorTrackerOwnership(ctx context.Context, ownership trackerOwnershipChecker) error {
	ticker := time.NewTicker(trackerOwnershipCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, trackerOwnershipCheckTimeout)
			err := ownership.Check(checkCtx)
			cancel()
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return errors.Join(errTrackerOwnershipLost, err)
			}
		}
	}
}
