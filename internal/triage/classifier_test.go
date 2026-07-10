package triage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Unit tests: each rule matches its intended signature.
// ---------------------------------------------------------------------------

func TestClassifyMatchesEachRuleAtLeastOnce(t *testing.T) {
	// Sanity: every non-fallback rule fires on at least one Evidence input.
	// Prevents a rule from silently going dark.
	fired := map[string]bool{}
	rules := DefaultRules()

	fixtures := []Evidence{
		{HTTPStatus: 403, ErrorMessage: "raw 403"},
		{HTTPStatus: 418, ErrorMessage: "418"},
		{HTTPStatus: 429, ErrorMessage: "too many requests"},
		{HTTPStatus: 503, ErrorMessage: "svc"},
		{DOMSnapshotContainsCaptcha: true, CaptchaProvider: "akamai"},
		{DOMSnapshotContainsCaptcha: true, CaptchaProvider: "shape"},
		{DOMSnapshotContainsCaptcha: true, ErrorMessage: "challenge iframe"},
		{DOMSnapshotContainsCaptcha: true, CaptchaProvider: "datadome"},
		{ProfileVelocityHit: true},
		{ErrorMessage: "account flagged for review"},
		{PaymentDeclineCode: "gift_card_zero"},
		{PaymentDeclineCode: "authentication_required"},
		{PaymentDeclineCode: "insufficient_funds"},
		{PaymentDeclineCode: "processing_error"},
		{PaymentDeclineCode: "risk_score_exceeded"},
		{FieldErrors: map[string]string{"zip_code": "bad"}},
		{ErrorMessage: "shipping address restricted"},
		{ErrorMessage: "iframe failed to load"},
		{ErrorMessage: "Node is detached from document", PlaywrightStep: "step"},
		{ErrorMessage: "please sign in again"},
		{ErrorMessage: "verification code"},
		{ErrorMessage: "3DS challenge"},
		{ErrorMessage: "proxy: ASN flagged and banned"},
		{ErrorMessage: "connection reset by peer"},
		{ErrorMessage: "Item is no longer available"},
		{ErrorMessage: "Webshare control fetch conflicts with out of stock; X-Cache: HIT"},
		{ErrorMessage: "Timeout 30000ms", PlaywrightStep: "step"},
		{ErrorMessage: "parse envelope: unmarshal"},
	}
	for _, ev := range fixtures {
		r := Classify(ev, rules)
		if r.MatchedRule != "" {
			fired[r.MatchedRule] = true
		}
	}
	for _, r := range rules {
		if !fired[r.Name] {
			t.Errorf("rule %q never fired on any unit fixture", r.Name)
		}
	}
}

func TestClassifyEvidencePrecedence(t *testing.T) {
	tests := []struct {
		name     string
		evidence Evidence
		want     string
	}{
		{
			name: "unknown payment code beats generic 5xx",
			evidence: Evidence{
				HTTPStatus:         502,
				PaymentDeclineCode: "issuer_unavailable",
			},
			want: "unclassified",
		},
		{
			name: "typed velocity flag beats proxy text",
			evidence: Evidence{
				ErrorMessage:       "ProxyError: Webshare exit node blacklisted",
				ProfileVelocityHit: true,
			},
			want: "profile_velocity_hit",
		},
		{
			name: "typed velocity flag beats account text",
			evidence: Evidence{
				ErrorMessage:       "temporarily restricted checkout on this account",
				ProfileVelocityHit: true,
			},
			want: "profile_velocity_hit",
		},
		{
			name: "unsupported captcha vendor beats generic 403",
			evidence: Evidence{
				HTTPStatus:                 403,
				DOMSnapshotContainsCaptcha: true,
				CaptchaProvider:            "datadome",
			},
			want: "unclassified",
		},
		{
			name: "legal unavailability is not a stock flip",
			evidence: Evidence{
				HTTPStatus:   451,
				ErrorMessage: "Unavailable For Legal Reasons",
			},
			want: "unclassified",
		},
		{
			name: "conflicting cache observation stays unknown",
			evidence: Evidence{
				ErrorMessage: "proxy fetch says out of stock; control fetch is in stock; X-Cache: HIT",
			},
			want: "unclassified",
		},
		{
			name: "page selector timeout is not an iframe failure",
			evidence: Evidence{
				ErrorMessage:   "Timeout 30000ms exceeded waiting for button.add-to-cart",
				PlaywrightStep: "page.waitForSelector",
			},
			want: "playwright_timeout",
		},
		{
			name: "ordinary proxy prose does not contain an ASN signal",
			evidence: Evidence{
				ErrorMessage: "proxy wasn't selected because the pool is empty",
			},
			want: "unclassified",
		},
		{
			name: "origin reverse proxy block stays a retailer 403",
			evidence: Evidence{
				HTTPStatus:   403,
				ErrorMessage: "nginx reverse proxy blocked the request with 403 Forbidden",
			},
			want: "retailer_403",
		},
	}

	rules := DefaultRules()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Classify(tt.evidence, rules)
			if got.BucketSlug != tt.want {
				t.Fatalf("expected %s, got %s (rule=%s)", tt.want, got.BucketSlug, got.MatchedRule)
			}
		})
	}
}

func TestClassifyFallbackToUnclassified(t *testing.T) {
	rules := DefaultRules()
	r := Classify(Evidence{ErrorMessage: "totally unrecognised failure signature"}, rules)
	if r.BucketSlug != "unclassified" {
		t.Fatalf("expected unclassified, got %s (rule=%s)", r.BucketSlug, r.MatchedRule)
	}
	if r.Confidence != 0 {
		t.Fatalf("expected zero confidence on unclassified, got %f", r.Confidence)
	}
}

func TestClassifyEmptyRulesFallsBackToUnclassified(t *testing.T) {
	r := Classify(Evidence{HTTPStatus: 403}, nil)
	if r.BucketSlug != "unclassified" {
		t.Fatalf("expected unclassified when no rules present, got %s", r.BucketSlug)
	}
}

func TestClassifyPaymentBeforeGenericStatus(t *testing.T) {
	// A payment decline callback might be delivered as HTTP 200 with a
	// decline code; the payment rule must beat any generic fallback.
	rules := DefaultRules()
	r := Classify(Evidence{HTTPStatus: 200, PaymentDeclineCode: "insufficient_funds"}, rules)
	if r.BucketSlug != "payment_declined" {
		t.Fatalf("expected payment_declined, got %s", r.BucketSlug)
	}
}

func TestClassifyKnownTerminalPaymentDeclines(t *testing.T) {
	tests := []string{
		"expired_card",
		"fraudulent",
		"incorrect_number",
		"invalid_account",
		"lost_card",
		"pickup_card",
		"restricted_card",
		"stolen_card",
		"transaction_not_allowed",
	}

	rules := DefaultRules()
	for _, code := range tests {
		t.Run(code, func(t *testing.T) {
			got := Classify(Evidence{PaymentDeclineCode: code}, rules)
			if got.BucketSlug != "payment_declined" {
				t.Fatalf("expected payment_declined, got %s (rule=%s)", got.BucketSlug, got.MatchedRule)
			}
		})
	}
}

func TestClassifyRetryablePaymentProcessorErrorStaysUnclassified(t *testing.T) {
	got := Classify(Evidence{PaymentDeclineCode: "processing_error"}, DefaultRules())
	if got.BucketSlug != "unclassified" {
		t.Fatalf("expected unclassified, got %s (rule=%s)", got.BucketSlug, got.MatchedRule)
	}
}

func TestClassifyRedactionSafe(t *testing.T) {
	// Rationales are intended to be safe for logs and audit. Verify the
	// classifier never echoes the raw error message back. That message
	// might contain PII the caller forgot to redact.
	rules := DefaultRules()
	ev := Evidence{
		ErrorMessage: "session expired for user cardholder@example.com pan 4242424242424242",
	}
	r := Classify(ev, rules)
	if r.BucketSlug != "session_expired" {
		t.Fatalf("expected session_expired, got %s", r.BucketSlug)
	}
	if strings.Contains(r.Rationale, "@") || strings.Contains(r.Rationale, "4242") {
		t.Fatalf("rationale leaks source string: %q", r.Rationale)
	}
}

// ---------------------------------------------------------------------------
// Eval harness for precision and recall against tests/fixtures/triage/eval.json.
// ---------------------------------------------------------------------------

type evalCase struct {
	Name            string   `json:"name"`
	Evidence        rawEv    `json:"evidence"`
	ExpectedBucket  string   `json:"expected_bucket"`
	AcceptableAlso  []string `json:"acceptable_also,omitempty"`
	ExpectedRuleTag string   `json:"expected_rule,omitempty"`
	// Section markers used to visually group fixtures in the JSON file.
	// They have no expected bucket and are skipped by the eval harness.
	Section string `json:"_section,omitempty"`
}

type rawEv struct {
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

func (r rawEv) toEvidence() Evidence {
	return Evidence{
		Retailer:                   r.Retailer,
		HTTPStatus:                 r.HTTPStatus,
		ErrorMessage:               r.ErrorMessage,
		PlaywrightStep:             r.PlaywrightStep,
		DOMSnapshotContainsCaptcha: r.DOMSnapshotContainsCaptcha,
		CaptchaProvider:            r.CaptchaProvider,
		PaymentDeclineCode:         r.PaymentDeclineCode,
		FieldErrors:                r.FieldErrors,
		ProfileVelocityHit:         r.ProfileVelocityHit,
	}
}

type evalFile struct {
	Version     string     `json:"version"`
	Role        string     `json:"role"`
	Description string     `json:"description"`
	Cases       []evalCase `json:"cases"`
}

func requireEvalMetadata(t *testing.T, ef evalFile, wantRole string) {
	t.Helper()
	if ef.Version != ClassifierVersion {
		t.Fatalf("eval version %q does not match classifier version %q", ef.Version, ClassifierVersion)
	}
	if ef.Role != wantRole {
		t.Fatalf("eval role %q does not match expected role %q", ef.Role, wantRole)
	}
}

func loadEval(t *testing.T) evalFile {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	fixture := filepath.Join(filepath.Dir(thisFile), "..", "..", "tests", "fixtures", "triage", "eval.json")
	f, err := os.Open(fixture)
	if err != nil {
		t.Fatalf("open eval file: %v", err)
	}
	defer f.Close()
	var ef evalFile
	if err := json.NewDecoder(f).Decode(&ef); err != nil {
		t.Fatalf("decode eval file: %v", err)
	}
	if len(ef.Cases) == 0 {
		t.Fatal("eval file has no cases")
	}
	return ef
}

func TestClassifierEval(t *testing.T) {
	ef := loadEval(t)
	requireEvalMetadata(t, ef, "spec")
	rules := DefaultRules()

	// Per-bucket precision + recall.
	tp := map[string]int{}
	fp := map[string]int{}
	fn := map[string]int{}
	misses := []string{}

	for _, c := range ef.Cases {
		if c.Section != "" || c.ExpectedBucket == "" {
			continue
		}
		got := Classify(c.Evidence.toEvidence(), rules)
		if got.BucketSlug == c.ExpectedBucket {
			tp[got.BucketSlug]++
		} else {
			fp[got.BucketSlug]++
			fn[c.ExpectedBucket]++
			misses = append(misses, fmt.Sprintf("case=%q expected=%s got=%s rule=%s", c.Name, c.ExpectedBucket, got.BucketSlug, got.MatchedRule))
		}
	}

	buckets := uniqueBuckets(tp, fp, fn)
	var totalTP, totalFP, totalFN int
	for _, b := range buckets {
		p := precision(tp[b], fp[b])
		r := recall(tp[b], fn[b])
		t.Logf("bucket=%s tp=%d fp=%d fn=%d precision=%.2f recall=%.2f", b, tp[b], fp[b], fn[b], p, r)
		totalTP += tp[b]
		totalFP += fp[b]
		totalFN += fn[b]
	}
	overallP := precision(totalTP, totalFP)
	overallR := recall(totalTP, totalFN)
	t.Logf("OVERALL tp=%d fp=%d fn=%d precision=%.2f recall=%.2f", totalTP, totalFP, totalFN, overallP, overallR)

	// Gate: this is the ship criterion from the plan doc.
	if overallP < 0.9 {
		t.Errorf("overall precision below 0.9 (%.2f); misses:\n  %s", overallP, strings.Join(misses, "\n  "))
	}
	if overallR < 0.8 {
		t.Errorf("overall recall below 0.8 (%.2f); misses:\n  %s", overallR, strings.Join(misses, "\n  "))
	}
}

func precision(tp, fp int) float64 {
	if tp+fp == 0 {
		return 0
	}
	return float64(tp) / float64(tp+fp)
}
func recall(tp, fn int) float64 {
	if tp+fn == 0 {
		return 0
	}
	return float64(tp) / float64(tp+fn)
}
func uniqueBuckets(m ...map[string]int) []string {
	seen := map[string]struct{}{}
	for _, mm := range m {
		for k := range mm {
			seen[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	return out
}
