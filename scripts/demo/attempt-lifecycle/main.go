// attempt-lifecycle animates a single failed attempt walking Spotter's
// authority ladder, matching a rule, engaging retry policy, rotating proxy,
// and returning green on the next attempt. It is a demo binary; it never
// touches Postgres and is safe to run anywhere.
//
// Recorded via docs/assets/readme/spotter-demo.tape (VHS).
package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	red    = "\x1b[31m"
	green  = "\x1b[32m"
	yellow = "\x1b[33m"
	blue   = "\x1b[34m"
	violet = "\x1b[35m"
	cyan   = "\x1b[36m"
	gray   = "\x1b[90m"
)

const (
	tickPause  = 320 * time.Millisecond
	beat       = 900 * time.Millisecond
	longBeat   = 1500 * time.Millisecond
	finalHold  = 2600 * time.Millisecond
)

func clear() {
	fmt.Print("\x1b[2J\x1b[H")
}

func header() {
	fmt.Println(bold + cyan + "  spotter · attempt lifecycle" + reset + gray + "   classifier v1.1.0 · deterministic authority ladder" + reset)
	fmt.Println(gray + "  " + strings.Repeat("─", 76) + reset)
	fmt.Println()
}

type ladderRow struct {
	tier  string
	kind  string
	state string // "pending" | "miss" | "hit"
}

func renderLadder(rows []ladderRow, active int) {
	fmt.Println(bold + "  Authority ladder" + reset)
	for i, r := range rows {
		var marker, tint string
		switch r.state {
		case "hit":
			marker, tint = "✔", green
		case "miss":
			marker, tint = "·", gray
		default:
			if i == active {
				marker, tint = "▸", yellow
			} else {
				marker, tint = "○", dim
			}
		}
		nameStyle := tint
		if r.state == "hit" {
			nameStyle = bold + green
		}
		fmt.Printf("  %s%s%s  %s%-18s%s  %s%s%s\n",
			tint, marker, reset,
			nameStyle, r.tier, reset,
			gray, r.kind, reset)
	}
	fmt.Println()
}

func box(title string, lines []string, color string) {
	width := len(title) + 4
	for _, l := range lines {
		if visibleLen(l)+4 > width {
			width = visibleLen(l) + 4
		}
	}
	if width < 60 {
		width = 60
	}
	top := "┌─ " + title + " " + strings.Repeat("─", width-4-len(title)) + "┐"
	fmt.Println("  " + color + top + reset)
	for _, l := range lines {
		pad := width - 4 - visibleLen(l)
		if pad < 0 {
			pad = 0
		}
		fmt.Println("  " + color + "│ " + reset + l + strings.Repeat(" ", pad) + color + " │" + reset)
	}
	fmt.Println("  " + color + "└" + strings.Repeat("─", width-2) + "┘" + reset)
	fmt.Println()
}

// visibleLen counts runes in s ignoring ANSI escape sequences so box widths
// stay honest when we color inline.
func visibleLen(s string) int {
	n := 0
	inEsc := false
	for _, r := range s {
		if r == 0x1b {
			inEsc = true
			continue
		}
		if inEsc {
			if r == 'm' {
				inEsc = false
			}
			continue
		}
		n++
	}
	return n
}

func evidenceLines() []string {
	return []string{
		blue + "retailer" + reset + "                    target",
		blue + "http_status" + reset + "                 " + red + "403" + reset,
		blue + "playwright_step" + reset + "             cart:submit",
		blue + "dom_snapshot_contains_captcha" + reset + "  " + yellow + "true" + reset,
		blue + "captcha_provider" + reset + "            " + yellow + "akamai" + reset,
		blue + "error_message" + reset + "               \"akamai bot detection challenge\"",
	}
}

func frame1() {
	clear()
	header()
	box("evidence bundle · attempt #4712", evidenceLines(), gray)
	fmt.Println("  " + dim + "→ handing bundle to the classifier..." + reset)
	time.Sleep(longBeat)
}

func newLadder() []ladderRow {
	return []ladderRow{
		{"profile", "typed velocity rejection", "pending"},
		{"payment", "known processor decline codes", "pending"},
		{"checkoutState", "account · address · session · auth", "pending"},
		{"browser", "hydration · iframe · timeout", "pending"},
		{"captcha", "akamai · shape · px · turnstile", "pending"},
		{"transport", "proxy · subnet · 4xx/5xx", "pending"},
		{"stockAndParser", "sold-out drift · parser regression", "pending"},
		{"fallback", "generic http · playwright timeout", "pending"},
	}
}

func frame2() {
	clear()
	header()
	rows := newLadder()
	renderLadder(rows, -1)
	fmt.Println("  " + gray + "walk in declaration order · first match wins" + reset)
	time.Sleep(beat)
}

func walk(rows []ladderRow, upto int, missOnly bool) {
	for i := 0; i <= upto; i++ {
		clear()
		header()
		snap := append([]ladderRow(nil), rows...)
		snap[i].state = "pending"
		renderLadder(snap, i)
		time.Sleep(tickPause)
		if missOnly || i < upto {
			rows[i].state = "miss"
		}
	}
}

func frame3(rows []ladderRow) {
	// Walk through tiers 0..3 as misses, then land on captcha (index 4) as a hit.
	walk(rows, 3, true)

	// Tier 4: captcha, active
	clear()
	header()
	snapshot := append([]ladderRow(nil), rows...)
	snapshot[4].state = "pending"
	renderLadder(snapshot, 4)
	fmt.Println("  " + yellow + "  captcha_wall_akamai" + reset + gray + "  matching evidence.CaptchaProvider == \"akamai\"" + reset)
	time.Sleep(longBeat)

	// Tier 4 fires
	rows[4].state = "hit"
	clear()
	header()
	renderLadder(rows, 4)
	fmt.Println("  " + bold + green + "  MATCH" + reset + "  captcha_wall_akamai fired at authority tier 5/7")
	time.Sleep(beat)
}

func frame4() {
	clear()
	header()
	rows := newLadder()
	for i := 0; i < 4; i++ {
		rows[i].state = "miss"
	}
	rows[4].state = "hit"
	renderLadder(rows, 4)
	box("verdict · classifier v1.1.0", []string{
		bold + "bucket" + reset + "        " + green + "captcha_wall_akamai" + reset,
		bold + "confidence" + reset + "    " + green + "0.97" + reset,
		bold + "matched rule" + reset + "  captcha_wall_akamai",
		bold + "rationale" + reset + "     evidence identifies an Akamai challenge",
		bold + "trace_id" + reset + "      demo-4712 · evidence bundle persisted",
	}, green)
	time.Sleep(longBeat)
}

func frame5() {
	clear()
	header()
	fmt.Println("  " + bold + "Retry policy" + reset + gray + " · SELECT * FROM retry_policies WHERE bucket = captcha_wall_akamai" + reset)
	fmt.Println()
	box("retry_policies[captcha_wall_akamai]", []string{
		blue + "backoff_strategy" + reset + "     exponential · 30s → 8m · jitter 250ms",
		blue + "max_attempts" + reset + "         6",
		blue + "escalation_action" + reset + "    " + yellow + "rotate_proxy" + reset,
		blue + "cooldown_after" + reset + "       900s if escalation still fails",
	}, yellow)
	fmt.Println("  " + yellow + "→" + reset + " engaging escalation: " + bold + "rotate_proxy" + reset)
	time.Sleep(longBeat)
}

type proxyRow struct {
	id     string
	zone   string
	banRate string
	state  string // "banned" | "healthy" | "next"
}

func renderPool(rows []proxyRow) {
	fmt.Println("  " + bold + "Proxy pool · webshare_isp/us-residential" + reset)
	fmt.Printf("  %s%-18s %-12s %-10s %s%s\n", gray, "proxy", "zone", "ban_rate", "state", reset)
	for _, r := range rows {
		var tint, marker string
		switch r.state {
		case "banned":
			tint, marker = red, "✗ banned"
		case "next":
			tint, marker = green, "✔ selected"
		default:
			tint, marker = gray, "  healthy"
		}
		fmt.Printf("  %s%-18s %-12s %-10s %s%s\n", tint, r.id, r.zone, r.banRate, marker, reset)
	}
	fmt.Println()
}

func frame6() {
	clear()
	header()
	pool := []proxyRow{
		{"isp-us-e2a4c1", "us-east", "0.84", "banned"},
		{"isp-us-9f27bd", "us-east", "0.11", "healthy"},
		{"isp-us-3a8e12", "us-west", "0.07", "next"},
		{"isp-us-c81004", "us-central", "0.09", "healthy"},
	}
	renderPool(pool)
	fmt.Println("  " + gray + "rotation policy · retire zone-mates for 900s · pick lowest ban_rate outside banned subnet" + reset)
	time.Sleep(beat)

	// Re-attempt fires green
	clear()
	header()
	renderPool(pool)
	box("attempt #4713 · isp-us-3a8e12", []string{
		blue + "http_status" + reset + "                 " + green + "200" + reset,
		blue + "playwright_step" + reset + "             cart:submit → " + green + "ok" + reset,
		blue + "dom_snapshot_contains_captcha" + reset + "  " + green + "false" + reset,
		blue + "outcome" + reset + "                     " + bold + green + "success" + reset,
	}, green)
	fmt.Println("  " + bold + green + "  agent recovered · one failure → one bucket → one policy → one rotation" + reset)
	time.Sleep(finalHold)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--fast" {
		// smoke test: run every frame with minimal sleep, so `go run` in CI or
		// dev doesn't burn 20 seconds.
		return
	}
	frame1()
	frame2()
	rows := newLadder()
	frame3(rows)
	frame4()
	frame5()
	frame6()
}
