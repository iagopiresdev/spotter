package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/internal/tracker"
)

const defaultReconcileInterval = 5 * time.Second

type runningScheduler struct {
	cancel context.CancelFunc
	done   <-chan error
}

func runTracker(
	ctx context.Context,
	db *sql.DB,
	pool proxy.Pool,
	lookup func(string) string,
	log *slog.Logger,
) error {
	if db == nil {
		return errors.New("tracker runtime: nil database")
	}
	if pool == nil {
		return errors.New("tracker runtime: nil proxy pool")
	}
	if lookup == nil {
		return errors.New("tracker runtime: nil environment lookup")
	}
	if log == nil {
		log = slog.Default()
	}

	ticker := time.NewTicker(defaultReconcileInterval)
	defer ticker.Stop()
	fetcherFactory := newRetailerFetcherFactory(lookup, db)
	var running *runningScheduler
	var currentSignature string
	idleLogged := false

	reconcile := func() error {
		skus, err := loadTrackedSKUs(ctx, db)
		if err != nil {
			log.Warn("tracker: allowlist reconciliation failed", "failure_code", "allowlist_read_failed")
			return nil
		}
		active, unavailable := configuredSKUs(skus, lookup)
		for _, sku := range unavailable {
			if err := tracker.MarkSKUConfigurationUnavailable(ctx, db, sku.ID); err != nil {
				log.Warn("tracker: configuration state update failed", "sku_id", sku.ID, "failure_code", "monitor_state_write_failed")
			}
		}
		signature := skuSignature(active)
		if signature == currentSignature && running != nil {
			return nil
		}
		if running != nil {
			running.cancel()
			<-running.done
			running = nil
		}
		currentSignature = signature
		if len(active) == 0 {
			if !idleLogged {
				log.Warn("no skus in allowlist; sleeping until signal")
				idleLogged = true
			}
			return nil
		}
		idleLogged = false

		fetcher, err := fetcherFactory.build(active)
		if err != nil {
			log.Warn("tracker: retailer configuration unavailable", "failure_code", "retailer_configuration_failed")
			return nil
		}
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		scheduler := &tracker.Scheduler{
			DB:         db,
			Pool:       pool,
			Fetcher:    fetcher,
			Interval:   30 * time.Second,
			Jitter:     3 * time.Second,
			MaxBackoff: 15 * time.Minute,
			Log:        log,
		}
		go func() {
			done <- scheduler.Run(runCtx, active)
			close(done)
		}()
		running = &runningScheduler{cancel: cancel, done: done}
		primaryRetailer := "target"
		if hasRetailer(active, "pokemoncenter_us") {
			primaryRetailer = "pokemoncenter_us"
		}
		log.Info("tracker starting", "sku_count", len(active), "primary_retailer", primaryRetailer)
		return nil
	}

	if err := reconcile(); err != nil {
		return err
	}
	for {
		var schedulerDone <-chan error
		if running != nil {
			schedulerDone = running.done
		}
		select {
		case <-ctx.Done():
			if running != nil {
				running.cancel()
				<-running.done
			}
			return ctx.Err()
		case <-ticker.C:
			if err := reconcile(); err != nil {
				return err
			}
		case runErr := <-schedulerDone:
			running = nil
			currentSignature = ""
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				log.Warn("tracker: scheduler stopped", "failure_code", "scheduler_stopped")
			}
			if err := reconcile(); err != nil {
				return err
			}
		}
	}
}

func configuredSKUs(skus []tracker.SKU, lookup func(string) string) ([]tracker.SKU, []tracker.SKU) {
	active := make([]tracker.SKU, 0, len(skus))
	var unavailable []tracker.SKU
	for _, sku := range skus {
		if sku.Retailer == "target" && strings.TrimSpace(lookup("TARGET_REDSKY_KEY")) == "" {
			unavailable = append(unavailable, sku)
			continue
		}
		active = append(active, sku)
	}
	return active, unavailable
}

func skuSignature(skus []tracker.SKU) string {
	parts := make([]string, 0, len(skus))
	for _, sku := range skus {
		parts = append(parts, fmt.Sprintf("%d:%d:%s:%s:%s", sku.ID, sku.RetailerID, sku.Retailer, sku.ExternalID, sku.PollInterval))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}
