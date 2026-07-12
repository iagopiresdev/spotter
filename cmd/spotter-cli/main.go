// spotter-cli is the operator CLI for spotter.
//
// Subcommands:
//
//	status     Reports monitor health, relay health, and event lag.
//	sku        Manages the explicit monitoring allowlist.
//	handoff    Validates an observation and presents its official product link.
//	digest     Prints a redacted failure-taxonomy digest for a time window.
//	classify   Runs the classifier on a single Evidence blob from stdin/json.
//	           Useful for reproducing a triage decision without touching state.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/iagopiresdev/spotter/internal/triage"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "status":
		if err := runStatus(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "status:", err)
			os.Exit(1)
		}
	case "sku":
		if err := runSKU(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "sku:", err)
			os.Exit(1)
		}
	case "handoff":
		if err := runHandoff(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "handoff:", err)
			os.Exit(1)
		}
	case "digest":
		if err := runDigest(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "digest:", err)
			os.Exit(1)
		}
	case "classify":
		if err := runClassify(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "classify:", err)
			os.Exit(1)
		}
	case "-h", "--help", "help":
		usage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `usage: spotter-cli <subcommand> [flags]

subcommands:
	status     Show monitor health, event lag, and durable failures.
	           Flags: --json [--require-process tracker|alert_relay]
	                  [--process-instance tracker|alert_relay]
	                  [--reject-process-instance UUID]

	sku        Manage the explicit monitoring allowlist.
	           Actions: add, list, enable, disable

	handoff    Validate health, stock, and price, then present the official link.
	           Flags: --retailer SLUG --sku ID [--open] [--json]

	digest     Print a failure-taxonomy digest for a recent time window.
	           Flags: --since 24h   (default 24h)
	                  --json        (emit JSON instead of a table)
	                  --min-count N (hide buckets with fewer than N attempts)

	classify   Read Evidence JSON on stdin and print the classifier's decision.
	           Useful for reproducing a decision without touching DB state.

	help       Print this message.

environment:
	DATABASE_URL  Postgres connection string.
	SPOTTER_ACTOR Audit actor for state-changing SKU commands.`)
}

// ---------------------------------------------------------------------------
// digest
// ---------------------------------------------------------------------------

func runDigest(args []string) error {
	fs := flag.NewFlagSet("digest", flag.ContinueOnError)
	since := fs.Duration("since", 24*time.Hour, "time window (parses like 24h, 3h, 30m)")
	asJSON := fs.Bool("json", false, "emit JSON instead of a table")
	minCount := fs.Int("min-count", 0, "hide buckets with fewer than N attempts")
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	windowStart := time.Now().Add(-*since)

	rows, err := db.QueryContext(ctx, `
		SELECT COALESCE(fb.slug, 'unclassified') AS bucket,
		       COUNT(*) AS n,
		       AVG(COALESCE(a.classifier_confidence, 0)) AS avg_conf,
		       COUNT(*) FILTER (WHERE a.classifier_version IS NULL) AS legacy_rows
		  FROM attempts a
		  LEFT JOIN failure_buckets fb ON fb.id = a.bucket_id
		 WHERE a.updated_at >= $1
		   AND a.outcome = 'failure'
		 GROUP BY bucket
		 ORDER BY n DESC
	`, windowStart)
	if err != nil {
		return err
	}
	defer rows.Close()

	var out []digestRow
	var total int64
	for rows.Next() {
		var r digestRow
		if err := rows.Scan(&r.Bucket, &r.Count, &r.AvgConf, &r.LegacyN); err != nil {
			return err
		}
		total += r.Count
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range out {
		if total > 0 {
			out[i].ShareOfN = float64(out[i].Count) / float64(total)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"window":         since.String(),
			"start":          windowStart.UTC().Format(time.RFC3339),
			"total_failures": total,
			"buckets":        out,
		})
	}

	// Human-readable table.
	fmt.Printf("failure digest  window=%s  start=%s  total=%d\n",
		since.String(), windowStart.UTC().Format(time.RFC3339), total)
	if total == 0 {
		fmt.Println("(no failed attempts in window)")
		return nil
	}
	fmt.Printf("%-40s %8s %8s %9s %8s\n", "bucket", "n", "share", "avg_conf", "legacy")
	fmt.Println(strings.Repeat("-", 74))
	for _, r := range out {
		if r.Count < int64(*minCount) {
			continue
		}
		fmt.Printf("%-40s %8d %7.1f%% %9.2f %8d\n", r.Bucket, r.Count, 100*r.ShareOfN, r.AvgConf, r.LegacyN)
	}
	if unc := findBucketCount(out, "unclassified"); unc > 0 {
		fmt.Printf("\nunclassified: %d attempts (%.1f%% of window). Run `spotter-cli triage promote` on the highest-count signatures.\n",
			unc, 100*float64(unc)/float64(total))
	}
	return nil
}

type digestRow struct {
	Bucket   string  `json:"bucket"`
	Count    int64   `json:"count"`
	AvgConf  float64 `json:"avg_confidence"`
	LegacyN  int64   `json:"legacy_rows"`
	ShareOfN float64 `json:"share_of_window,omitempty"`
}

func findBucketCount(rows []digestRow, slug string) int64 {
	for _, r := range rows {
		if r.Bucket == slug {
			return r.Count
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// classify
// ---------------------------------------------------------------------------

func runClassify(args []string) error {
	fs := flag.NewFlagSet("classify", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	body, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("empty stdin; pass an Evidence JSON blob")
	}
	var raw struct {
		Retailer                   string            `json:"retailer"`
		HTTPStatus                 int               `json:"http_status"`
		ErrorMessage               string            `json:"error_message"`
		PlaywrightStep             string            `json:"playwright_step"`
		DOMSnapshotContainsCaptcha bool              `json:"dom_snapshot_contains_captcha"`
		CaptchaProvider            string            `json:"captcha_provider"`
		PaymentDeclineCode         string            `json:"payment_decline_code"`
		FieldErrors                map[string]string `json:"field_errors"`
		ProfileVelocityHit         bool              `json:"profile_velocity_hit"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return fmt.Errorf("parse evidence json: %w", err)
	}
	ev := triage.Evidence{
		Retailer:                   raw.Retailer,
		HTTPStatus:                 raw.HTTPStatus,
		ErrorMessage:               raw.ErrorMessage,
		PlaywrightStep:             raw.PlaywrightStep,
		DOMSnapshotContainsCaptcha: raw.DOMSnapshotContainsCaptcha,
		CaptchaProvider:            raw.CaptchaProvider,
		PaymentDeclineCode:         raw.PaymentDeclineCode,
		FieldErrors:                raw.FieldErrors,
		ProfileVelocityHit:         raw.ProfileVelocityHit,
	}
	r := triage.Classify(ev, triage.DefaultRules())
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func openDB() (*sql.DB, error) {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is required for database-backed commands")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, errors.New("database configuration is invalid")
	}
	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, errors.New("database is unavailable")
	}
	return db, nil
}
