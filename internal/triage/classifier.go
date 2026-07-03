// Package triage owns the failure taxonomy: classifying failed attempts
// into buckets and driving retry policy off them.
//
// Contract (also enforced at the DB layer via failure_buckets + retry_policies):
//
//   - Every failed attempt lands in exactly one bucket. Unknown signatures
//     map to the "unclassified" bucket and page the operator daily until
//     manually promoted (via `spotter-cli triage promote`).
//   - Classification is deterministic. Same evidence in, same bucket out.
//     Rules live in a version-tagged table so eval runs pin a specific
//     classifier version.
//   - LLM-based hints are advisory only. They write to classifier_suggestions
//     and never drive retry policy directly. A human promotes.
//
// The classifier itself is a small rule table. Each rule is a Predicate over
// the Evidence bundle plus a target bucket and a base confidence. First
// matching rule wins; ties are broken by rule declaration order (higher =
// earlier). The rule table is versioned via ClassifierVersion so a shipped
// change is auditable.
package triage

import (
	"errors"
	"regexp"
	"strings"
)

// ClassifierVersion is the semver-like tag stitched into every
// classification result. Bump it every time the rule table changes.
const ClassifierVersion = "v1.0.0"

// Evidence is what the classifier sees. It intentionally mirrors the
// attempts table's evidence columns, but takes the shape by value so
// callers can build it from anywhere (DB row, event payload, test fixture).
type Evidence struct {
	// Retailer is the retailer slug (e.g. "target"). Optional but useful
	// for retailer-scoped rules.
	Retailer string
	// HTTPStatus is the last HTTP status code seen. 0 means "not
	// applicable" (transport failure, timeout, etc.).
	HTTPStatus int
	// ErrorMessage is the string form of the error surfaced by the worker.
	// Callers should redact secrets before passing this in; the classifier
	// treats the message as opaque text and only matches substrings.
	ErrorMessage string
	// PlaywrightStep is the Playwright step that failed, if the failure
	// happened inside a browser session. Empty for API-path failures.
	PlaywrightStep string
	// DOMSnapshotContainsCaptcha is true if the last DOM snapshot showed
	// a captcha challenge iframe or sensor.
	DOMSnapshotContainsCaptcha bool
	// CaptchaProvider identifies the challenge vendor when known
	// ("akamai", "shape", "px", "datadome", "cloudflare_turnstile", "").
	CaptchaProvider string
	// PaymentDeclineCode is set when the failure is a payment-processor
	// decline. Values like "insufficient_funds", "gift_card_zero", etc.
	PaymentDeclineCode string
	// FieldErrors is the set of retailer-side validation errors per form
	// field, if any. Keys are field names, values are the retailer's message.
	FieldErrors map[string]string
	// ProfileVelocityHit is true when the profile-velocity constraint
	// rejected the attempt before it left the worker.
	ProfileVelocityHit bool
}

// Result is what the classifier hands back.
type Result struct {
	BucketSlug        string
	Confidence        float64 // 0.0-1.0
	ClassifierVersion string
	MatchedRule       string
	// Rationale is a redacted, human-readable one-liner suitable for the
	// audit log. It never contains secret material.
	Rationale string
}

// Predicate is any function that inspects Evidence.
type Predicate func(Evidence) bool

// Rule is a single row in the classifier table.
type Rule struct {
	Name       string
	Bucket     string
	Confidence float64
	Match      Predicate
	Rationale  string
}

// Classify walks the rule table in declaration order and returns the first
// match. When no rule fires, the fallback is the "unclassified" bucket at
// confidence 0.0.
func Classify(ev Evidence, rules []Rule) Result {
	for _, r := range rules {
		if r.Match(ev) {
			return Result{
				BucketSlug:        r.Bucket,
				Confidence:        r.Confidence,
				ClassifierVersion: ClassifierVersion,
				MatchedRule:       r.Name,
				Rationale:         r.Rationale,
			}
		}
	}
	return Result{
		BucketSlug:        "unclassified",
		Confidence:        0.0,
		ClassifierVersion: ClassifierVersion,
		MatchedRule:       "",
		Rationale:         "no rule matched; requires human triage",
	}
}

// DefaultRules returns the shipped rule table. Ordering matters:
// more-specific rules must precede more-generic ones (a Redsky 403 gets
// bucketed as retailer_403 before a broader "any 4xx" rule can catch it).
//
// Every rule name here appears in the eval fixture directory
// (tests/fixtures/triage/) so precision + recall are measurable.
func DefaultRules() []Rule {
	captchaCue := regexp.MustCompile(`(?i)challenge|captcha|/_sec/|verify.*human|kmsi`)

	return []Rule{
		// -- Payment declines (very specific, run before generic 4xx) ------------
		{
			Name:       "payment_gift_card_zero_balance",
			Bucket:     "payment_gift_card_zero_balance",
			Confidence: 0.99,
			Match: func(ev Evidence) bool {
				return ev.PaymentDeclineCode == "gift_card_zero" ||
					ev.PaymentDeclineCode == "insufficient_gift_card_balance"
			},
			Rationale: "gift-card balance zero on decline callback",
		},
		{
			Name:       "payment_declined_generic",
			Bucket:     "payment_declined",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				return ev.PaymentDeclineCode != "" &&
					ev.PaymentDeclineCode != "gift_card_zero" &&
					ev.PaymentDeclineCode != "insufficient_gift_card_balance"
			},
			Rationale: "payment processor returned a non-zero decline code",
		},

		// -- Profile / account rules ---------------------------------------------
		{
			Name:       "profile_velocity",
			Bucket:     "profile_velocity_hit",
			Confidence: 1.0,
			Match: func(ev Evidence) bool {
				return ev.ProfileVelocityHit
			},
			Rationale: "profile hit velocity constraint before submit",
		},
		{
			Name:       "account_flagged",
			Bucket:     "account_flagged",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "account flagged") ||
					strings.Contains(m, "account is on hold") ||
					strings.Contains(m, "unable to proceed with your order at this time")
			},
			Rationale: "retailer surfaced an account-hold message",
		},

		// -- Captcha walls (before generic 4xx) ----------------------------------
		{
			Name:       "captcha_wall_akamai",
			Bucket:     "captcha_wall_akamai",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				if !ev.DOMSnapshotContainsCaptcha {
					return false
				}
				return ev.CaptchaProvider == "akamai"
			},
			Rationale: "DOM snapshot shows an Akamai bot-manager challenge",
		},
		{
			Name:       "captcha_wall_shape",
			Bucket:     "captcha_wall_shape",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				if !ev.DOMSnapshotContainsCaptcha {
					return false
				}
				return ev.CaptchaProvider == "shape"
			},
			Rationale: "DOM snapshot shows an F5/Shape challenge",
		},
		{
			Name:       "captcha_wall_generic",
			Bucket:     "captcha_wall_akamai", // Fallback to akamai bucket for Target-first; will fan out per retailer
			Confidence: 0.6,
			Match: func(ev Evidence) bool {
				if !ev.DOMSnapshotContainsCaptcha {
					return false
				}
				return captchaCue.MatchString(ev.ErrorMessage) || captchaCue.MatchString(ev.PlaywrightStep)
			},
			Rationale: "DOM shows a challenge iframe but the vendor is not confirmed",
		},

		// -- OTP / 3DS -----------------------------------------------------------
		{
			Name:       "otp_gate",
			Bucket:     "otp_gate",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "otp") ||
					strings.Contains(m, "one-time password") ||
					strings.Contains(m, "verification code")
			},
			Rationale: "retailer prompted for an OTP",
		},
		{
			Name:       "three_ds_challenge",
			Bucket:     "three_ds_challenge",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "3ds") ||
					strings.Contains(m, "3d-secure") ||
					strings.Contains(m, "acs challenge")
			},
			Rationale: "payment stack raised a 3DS challenge",
		},

		// -- Shipping / address --------------------------------------------------
		{
			Name:       "shipping_address_rejected",
			Bucket:     "shipping_address_rejected",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				for k := range ev.FieldErrors {
					lk := strings.ToLower(k)
					if strings.Contains(lk, "address") || strings.Contains(lk, "zip") || strings.Contains(lk, "postal") {
						return true
					}
				}
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "shipping address") || strings.Contains(m, "delivery address")
			},
			Rationale: "retailer or address service refused the shipping payload",
		},

		// -- Browser session / DOM -----------------------------------------------
		{
			Name:       "iframe_load_failed",
			Bucket:     "iframe_load_failed",
			Confidence: 0.85,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "iframe") &&
					(strings.Contains(m, "timeout") || strings.Contains(m, "detached") || strings.Contains(m, "failed to load"))
			},
			Rationale: "required iframe failed to load or detached",
		},
		{
			Name:       "dom_hydration_race",
			Bucket:     "dom_hydration_race",
			Confidence: 0.75,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "hydration") ||
					strings.Contains(m, "element detached") ||
					strings.Contains(m, "node is detached from document") ||
					strings.Contains(m, "target element is not attached")
			},
			Rationale: "form fill collided with a re-hydration",
		},
		{
			Name:       "session_expired",
			Bucket:     "session_expired",
			Confidence: 0.85,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "session expired") ||
					strings.Contains(m, "please sign in again") ||
					strings.Contains(m, "authentication required")
			},
			Rationale: "browser session no longer authenticated",
		},

		// -- Retailer HTTP status ------------------------------------------------
		{
			Name:       "retailer_403",
			Bucket:     "retailer_403",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 403 && !ev.DOMSnapshotContainsCaptcha
			},
			Rationale: "raw 403 from retailer with no captcha DOM evidence",
		},
		{
			Name:       "retailer_418",
			Bucket:     "retailer_418",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 418
			},
			Rationale: "retailer returned 418 (bot-defense sentinel)",
		},
		{
			Name:       "retailer_429",
			Bucket:     "retailer_429",
			Confidence: 0.98,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 429
			},
			Rationale: "retailer rate-limited the request",
		},
		{
			Name:       "retailer_5xx",
			Bucket:     "retailer_5xx",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus >= 500 && ev.HTTPStatus < 600
			},
			Rationale: "retailer 5xx",
		},

		// -- Proxy layer ---------------------------------------------------------
		{
			Name:       "proxy_ban_subnet",
			Bucket:     "proxy_ban_subnet",
			Confidence: 0.75,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "proxy") &&
					(strings.Contains(m, "banned") || strings.Contains(m, "reputation") || strings.Contains(m, "asn"))
			},
			Rationale: "proxy layer reported a per-subnet ban indicator",
		},
		{
			Name:       "network_partition",
			Bucket:     "network_partition",
			Confidence: 0.8,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "connection reset") ||
					strings.Contains(m, "no route to host") ||
					strings.Contains(m, "connection refused") ||
					strings.Contains(m, "network unreachable") ||
					strings.Contains(m, "eof")
			},
			Rationale: "socket / TCP-level failure",
		},

		// -- Stock lifecycle -----------------------------------------------------
		{
			Name:       "stock_flip_lost_race",
			Bucket:     "stock_flip_lost_race",
			Confidence: 0.85,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "out of stock") ||
					strings.Contains(m, "sold out") ||
					strings.Contains(m, "unavailable") ||
					strings.Contains(m, "item is no longer available")
			},
			Rationale: "cart or PDP reported OOS during add/checkout",
		},

		// -- Playwright timeouts -------------------------------------------------
		{
			Name:       "playwright_timeout",
			Bucket:     "playwright_timeout",
			Confidence: 0.85,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "timeout") && ev.PlaywrightStep != ""
			},
			Rationale: "Playwright operation exceeded its timeout",
		},

		// -- Parser regression (last resort before unclassified) ----------------
		{
			Name:       "parser_regression",
			Bucket:     "parser_regression",
			Confidence: 0.7,
			Match: func(ev Evidence) bool {
				m := strings.ToLower(ev.ErrorMessage)
				return strings.Contains(m, "parse") ||
					strings.Contains(m, "unmarshal") ||
					strings.Contains(m, "unexpected shape") ||
					strings.Contains(m, "missing data.product")
			},
			Rationale: "unknown response shape suggests upstream schema shift",
		},
	}
}

// ErrEmptyRules is returned by classifiers built with no rules.
var ErrEmptyRules = errors.New("triage: empty rule table")
