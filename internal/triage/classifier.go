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
)

// ClassifierVersion is the semver-like tag stitched into every
// classification result. Bump it every time the rule table changes.
const ClassifierVersion = "v1.1.0"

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

// ErrEmptyRules is returned by classifiers built with no rules.
var ErrEmptyRules = errors.New("triage: empty rule table")
