package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	operatorstate "github.com/iagopiresdev/spotter/internal/operator"
	"github.com/iagopiresdev/spotter/internal/processhealth"
)

var (
	errStatusDegraded           = errors.New("one or more monitors, processes, or consumers are degraded")
	errRequiredProcessUnhealthy = errors.New("required process is unhealthy")
	errHandoffBlocked           = errors.New("handoff is not ready")
)

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit JSON instead of a table")
	requiredProcess := fs.String("require-process", "", "require a fresh running tracker or alert_relay process")
	processInstance := fs.String("process-instance", "", "print the latest tracker or alert_relay process instance")
	rejectedProcessInstance := fs.String("reject-process-instance", "", "reject one prior process instance when requiring health")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("status does not accept positional arguments")
	}
	if *requiredProcess != "" && *requiredProcess != processhealth.ProcessTracker && *requiredProcess != processhealth.ProcessAlertRelay {
		return errors.New("require-process must be tracker or alert_relay")
	}
	if *processInstance != "" && *processInstance != processhealth.ProcessTracker && *processInstance != processhealth.ProcessAlertRelay {
		return errors.New("process-instance must be tracker or alert_relay")
	}
	if *processInstance != "" && (*requiredProcess != "" || *rejectedProcessInstance != "" || *asJSON) {
		return errors.New("process-instance cannot be combined with json or process health requirements")
	}
	if *rejectedProcessInstance != "" {
		if *requiredProcess == "" {
			return errors.New("reject-process-instance requires require-process")
		}
		parsed, err := uuid.Parse(*rejectedProcessInstance)
		if err != nil {
			return errors.New("reject-process-instance must be a UUID")
		}
		*rejectedProcessInstance = parsed.String()
	}
	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	report, err := (&operatorstate.Store{DB: db}).Status(ctx)
	if err != nil {
		return err
	}
	if *processInstance != "" {
		fmt.Fprintln(os.Stdout, selectedProcessInstance(report.Processes, *processInstance))
		return nil
	}
	if *asJSON {
		if err := writeJSON(report); err != nil {
			return err
		}
	} else {
		printStatus(report)
	}
	if *requiredProcess != "" {
		return requireHealthyProcess(report.Processes, *requiredProcess, *rejectedProcessInstance)
	}
	if report.Status == "degraded" {
		return errStatusDegraded
	}
	return nil
}

func requireHealthyProcess(processes []operatorstate.ProcessStatus, required string, rejectedInstance string) error {
	for _, process := range processes {
		if process.Name != required {
			continue
		}
		if process.Missing || process.Stale || process.StopState != "running" || process.InstanceID == nil {
			return fmt.Errorf("%w: %s", errRequiredProcessUnhealthy, required)
		}
		if rejectedInstance != "" && *process.InstanceID == rejectedInstance {
			return fmt.Errorf("%w: %s retained prior instance", errRequiredProcessUnhealthy, required)
		}
		return nil
	}
	return fmt.Errorf("%w: %s", errRequiredProcessUnhealthy, required)
}

func selectedProcessInstance(processes []operatorstate.ProcessStatus, selected string) string {
	for _, process := range processes {
		if process.Name == selected && process.InstanceID != nil {
			return *process.InstanceID
		}
	}
	return "none"
}

func runSKU(args []string) error {
	if len(args) == 0 {
		return errors.New("expected sku action: add, list, enable, or disable")
	}
	switch args[0] {
	case "add":
		return runSKUAdd(args[1:])
	case "list":
		return runSKUList(args[1:])
	case "enable":
		return runSKUEnabled(args[1:], true)
	case "disable":
		return runSKUEnabled(args[1:], false)
	default:
		return fmt.Errorf("unknown sku action %q", args[0])
	}
}

func runSKUAdd(args []string) error {
	fs := flag.NewFlagSet("sku add", flag.ContinueOnError)
	retailer := fs.String("retailer", "", "retailer slug")
	externalSKU := fs.String("sku", "", "retailer SKU")
	label := fs.String("label", "", "operator label")
	maxPrice := fs.Float64("max-price", 0, "maximum acceptable USD price")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("sku add does not accept positional arguments")
	}
	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, err := (&operatorstate.Store{DB: db, Actor: os.Getenv("SPOTTER_ACTOR")}).AddSKU(ctx, operatorstate.AddSKUInput{
		Retailer:        *retailer,
		ExternalSKU:     *externalSKU,
		Label:           *label,
		PriceCeilingUSD: *maxPrice,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(record)
	}
	fmt.Printf("enabled %s %s (%s), maximum $%.2f\n", record.Retailer, record.ExternalSKU, record.Label, *record.PriceCeilingUSD)
	fmt.Println("the running tracker will discover this SKU within five seconds")
	return nil
}

func runSKUList(args []string) error {
	fs := flag.NewFlagSet("sku list", flag.ContinueOnError)
	retailer := fs.String("retailer", "", "optional retailer filter")
	asJSON := fs.Bool("json", false, "emit JSON instead of a table")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("sku list does not accept positional arguments")
	}
	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	records, err := (&operatorstate.Store{DB: db}).ListSKUs(ctx, *retailer)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(records)
	}
	printSKUs(records)
	return nil
}

func runSKUEnabled(args []string, enabled bool) error {
	action := "disable"
	if enabled {
		action = "enable"
	}
	fs := flag.NewFlagSet("sku "+action, flag.ContinueOnError)
	retailer := fs.String("retailer", "", "retailer slug")
	externalSKU := fs.String("sku", "", "retailer SKU")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("sku %s does not accept positional arguments", action)
	}
	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, err := (&operatorstate.Store{DB: db, Actor: os.Getenv("SPOTTER_ACTOR")}).SetSKUEnabled(ctx, *retailer, *externalSKU, enabled)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(record)
	}
	fmt.Printf("%sd %s %s (%s)\n", action, record.Retailer, record.ExternalSKU, record.Label)
	if enabled {
		fmt.Println("the running tracker will resume this SKU within five seconds")
	}
	return nil
}

func runHandoff(args []string) error {
	fs := flag.NewFlagSet("handoff", flag.ContinueOnError)
	retailer := fs.String("retailer", "", "retailer slug")
	externalSKU := fs.String("sku", "", "retailer SKU")
	asJSON := fs.Bool("json", false, "emit JSON")
	openBrowser := fs.Bool("open", false, "open a ready handoff in the visible browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("handoff does not accept positional arguments")
	}
	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	handoff, err := (&operatorstate.Store{DB: db}).BuildHandoff(ctx, *retailer, *externalSKU)
	if err != nil {
		return err
	}
	if *asJSON {
		if err := writeJSON(handoff); err != nil {
			return err
		}
	} else {
		printHandoff(handoff)
	}
	if !handoff.Ready {
		return fmt.Errorf("%w: %s", errHandoffBlocked, handoff.Reason)
	}
	if *openBrowser {
		openCtx, openCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer openCancel()
		if err := openOfficialProductURL(openCtx, handoff.ProductURL); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(value any) error {
	return writeJSONTo(os.Stdout, value)
}

func writeJSONTo(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func printStatus(report operatorstate.StatusReport) {
	fmt.Printf("spotter status=%s enabled=%d degraded=%d stale=%d event_head=%d\n",
		report.Status,
		report.EnabledSKUs,
		report.DegradedSKUs,
		report.StaleSKUs,
		report.EventHeadID,
	)
	printSKUs(report.SKUs)
	printProcessesTo(os.Stdout, report.Processes)
	printRetailerRequestsTo(os.Stdout, report.RetailerRequests)
	if len(report.Consumers) == 0 {
		fmt.Println("\nconsumers: none")
		return
	}
	fmt.Printf("\n%-32s %-9s %8s %8s %8s %s\n", "consumer", "health", "offset", "lag", "failures", "dead_letters")
	for _, consumer := range report.Consumers {
		fmt.Printf("%-32s %-9s %8d %8d %8d %d\n",
			consumer.Name,
			consumerHealth(consumer),
			consumer.LastEventID,
			consumer.EventLag,
			consumer.FailureCount,
			consumer.DeadLetters,
		)
	}
}

func printProcessesTo(writer io.Writer, processes []operatorstate.ProcessStatus) {
	if len(processes) == 0 {
		fmt.Fprintln(writer, "\nprocess health: none")
		return
	}
	fmt.Fprintln(writer, "\nprocess health:")
	fmt.Fprintf(writer, "%-18s %-9s %-13s %8s %8s %8s %-25s %-25s %s\n",
		"process",
		"health",
		"stop_state",
		"starts",
		"restarts",
		"unclean",
		"started_at",
		"last_heartbeat_at",
		"stop_code",
	)
	for _, process := range processes {
		fmt.Fprintf(writer, "%-18s %-9s %-13s %8d %8d %8d %-25s %-25s %s\n",
			process.Name,
			processHealth(process),
			process.StopState,
			process.StartCount,
			process.RestartCount,
			process.UncleanRestartCount,
			optionalTime(process.StartedAt),
			optionalTime(process.LastHeartbeatAt),
			optionalString(process.StopCode),
		)
	}
}

func processHealth(process operatorstate.ProcessStatus) string {
	switch {
	case process.Missing:
		return "missing"
	case process.Stale:
		return "stale"
	default:
		return "healthy"
	}
}

func printRetailerRequestsTo(writer io.Writer, requests []operatorstate.RetailerRequestStatus) {
	if len(requests) == 0 {
		fmt.Fprintln(writer, "\nretailer request state: none")
		return
	}
	fmt.Fprintln(writer, "\nretailer request state:")
	fmt.Fprintf(writer, "%-18s %-25s %-30s %-24s %s\n",
		"retailer",
		"next_request_at",
		"consecutive_challenge_failures",
		"last_failure_code",
		"updated_at",
	)
	for _, request := range requests {
		fmt.Fprintf(writer, "%-18s %-25s %-30d %-24s %s\n",
			request.Retailer,
			optionalTime(request.NextRequestAt),
			request.ConsecutiveChallengeFailures,
			optionalString(request.LastFailureCode),
			request.UpdatedAt.UTC().Format(time.RFC3339),
		)
	}
}

func consumerHealth(consumer operatorstate.ConsumerStatus) string {
	switch {
	case consumer.Missing:
		return "missing"
	case consumer.Stale:
		return "stale"
	case consumer.FailureCount > 0 || consumer.RecentDeadLetter:
		return "degraded"
	default:
		return "healthy"
	}
}

func printSKUs(records []operatorstate.SKURecord) {
	if len(records) == 0 {
		fmt.Println("skus: none")
		return
	}
	fmt.Printf("%-18s %-20s %-8s %-10s %-14s %-10s %s\n", "retailer", "sku", "enabled", "health", "status", "price", "label")
	for _, record := range records {
		fmt.Printf("%-18s %-20s %-8t %-10s %-14s %-10s %s\n",
			record.Retailer,
			record.ExternalSKU,
			record.Enabled,
			record.Health,
			optionalString(record.LastStatus),
			optionalPrice(record.LastPriceUSD),
			record.Label,
		)
	}
}

func printHandoff(handoff operatorstate.Handoff) {
	fmt.Printf("%s %s (%s)\n", handoff.Retailer, handoff.ExternalSKU, handoff.Label)
	fmt.Printf("status=%s price=%s ceiling=%s ready=%t reason=%s\n",
		optionalString(handoff.Status),
		optionalPrice(handoff.ObservedPrice),
		optionalPrice(handoff.PriceCeilingUSD),
		handoff.Ready,
		handoff.Reason,
	)
	if handoff.Ready {
		fmt.Println(handoff.ProductURL)
	}
}

func optionalString(value *string) string {
	if value == nil || strings.TrimSpace(*value) == "" {
		return "-"
	}
	return *value
}

func optionalPrice(value *float64) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprintf("$%.2f", *value)
}

func optionalTime(value *time.Time) string {
	if value == nil {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}
