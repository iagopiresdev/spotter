package triage

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// decodeEval reads an evalFile from r, shared by the spec and held-out loaders.
func decodeEval(t *testing.T, r io.Reader) evalFile {
	t.Helper()
	var ef evalFile
	if err := json.NewDecoder(r).Decode(&ef); err != nil {
		t.Fatalf("decode eval file: %v", err)
	}
	if len(ef.Cases) == 0 {
		t.Fatal("eval file has no cases")
	}
	return ef
}

// ---------------------------------------------------------------------------
// Frozen adversarial regression gate for the failure taxonomy.
//
// tests/fixtures/triage/eval.json is the *spec* set: each rule was written
// with its fixtures in view, so it scores ~1.00 by construction. That number
// is a liability, not a credential. Independent evaluation exposes a
// memorized classifier immediately.
//
// tests/fixtures/triage/eval-heldout.json was authored independently of v1.0.0,
// then used to diagnose and develop v1.1.0. It is therefore a regression set,
// not fresh out-of-sample evidence. It covers ambiguous, boundary, and novel
// signatures and remains the release gate until real attempt evidence exists.
//
// Gate (from IMPLEMENTATION-PLAN.md Milestone 2 ship-criterion):
//   - overall precision >= 0.90
//   - overall recall    >= 0.80
//   - per-bucket precision >= 0.90 when support or predictions reach 5
//   - per-bucket recall >= 0.80 for every bucket with support >= 5
//     (precision protects against a rule that over-fires into a bucket).
// Low-support buckets are reported but not hard-gated. Their sample sizes are
// too small to support a stable release threshold.
// ---------------------------------------------------------------------------

const (
	heldoutMinPrecision        = 0.90
	heldoutMinRecall           = 0.80
	heldoutPerBucketMinSupport = 5
)

func loadHeldout(t *testing.T) evalFile {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	fixture := filepath.Join(filepath.Dir(thisFile), "..", "..", "tests", "fixtures", "triage", "eval-heldout.json")
	f, err := os.Open(fixture)
	if err != nil {
		t.Fatalf("open held-out eval file: %v", err)
	}
	defer f.Close()
	return decodeEval(t, f)
}

func TestClassifierHeldoutEval(t *testing.T) {
	ef := loadHeldout(t)
	requireEvalMetadata(t, ef, "regression")
	rules := DefaultRules()

	tp := map[string]int{}
	fp := map[string]int{}
	fn := map[string]int{}
	predicted := map[string]int{}
	support := map[string]int{}
	var differences []string
	var acceptedAlternates []string
	var evaluated int
	var exactCorrect int
	var acceptedCorrect int

	for _, c := range ef.Cases {
		if c.Section != "" || c.ExpectedBucket == "" {
			continue
		}
		if c.Evidence.ProfileVelocityHit && c.ExpectedBucket != "profile_velocity_hit" {
			t.Errorf("case %q sets profile_velocity_hit but expects %q", c.Name, c.ExpectedBucket)
		}
		evaluated++
		support[c.ExpectedBucket]++
		got := Classify(c.Evidence.toEvidence(), rules)
		predicted[got.BucketSlug]++
		if got.BucketSlug == c.ExpectedBucket {
			tp[c.ExpectedBucket]++
			exactCorrect++
			acceptedCorrect++
			continue
		}

		fp[got.BucketSlug]++
		fn[c.ExpectedBucket]++
		difference := fmt.Sprintf("case=%q expected=%s got=%s rule=%s",
			c.Name, c.ExpectedBucket, got.BucketSlug, got.MatchedRule)
		differences = append(differences, difference)
		if accepts(c, got.BucketSlug) {
			acceptedCorrect++
			acceptedAlternates = append(acceptedAlternates, difference)
		}
	}

	if evaluated < 100 {
		t.Errorf("held-out set has only %d evaluable cases; ship-criterion requires >= 100", evaluated)
	}

	// Per-bucket report and gates for well-supported buckets.
	buckets := uniqueBuckets(tp, fp, fn, predicted, support)
	sort.Strings(buckets)
	for _, b := range buckets {
		p := precision(tp[b], fp[b])
		r := recall(tp[b], fn[b])
		t.Logf("bucket=%-32s support=%2d predicted=%2d precision=%.2f recall=%.2f",
			b, support[b], predicted[b], p, r)
		if max(support[b], predicted[b]) >= heldoutPerBucketMinSupport && p < heldoutMinPrecision {
			t.Errorf("bucket %q precision %.2f < %.2f (support %d, predicted %d)",
				b, p, heldoutMinPrecision, support[b], predicted[b])
		}
		if support[b] >= heldoutPerBucketMinSupport && r < heldoutMinRecall {
			t.Errorf("bucket %q recall %.2f < %.2f (support %d)",
				b, r, heldoutMinRecall, support[b])
		}
	}

	knownTP := 0
	knownFP := 0
	knownFN := 0
	for _, b := range buckets {
		if b == "unclassified" {
			continue
		}
		knownTP += tp[b]
		knownFP += fp[b]
		knownFN += fn[b]
	}
	exactAccuracy := ratio(exactCorrect, evaluated)
	knownPrecision := precision(knownTP, knownFP)
	knownRecall := recall(knownTP, knownFN)
	acceptedAccuracy := ratio(acceptedCorrect, evaluated)

	// Honest "silent miss" rate: true-labeled (non-unclassified) cases that the
	// classifier dropped into unclassified.
	silentMiss := 0
	for _, c := range ef.Cases {
		if c.Section != "" || c.ExpectedBucket == "" || c.ExpectedBucket == "unclassified" {
			continue
		}
		if Classify(c.Evidence.toEvidence(), rules).BucketSlug == "unclassified" {
			silentMiss++
		}
	}

	t.Logf("OVERALL evaluated=%d exact=%d exact_accuracy=%.3f known_precision=%.3f known_recall=%.3f accepted_accuracy=%.3f silent_unclassified=%d",
		evaluated, exactCorrect, exactAccuracy, knownPrecision, knownRecall, acceptedAccuracy, silentMiss)
	if len(acceptedAlternates) > 0 {
		t.Logf("ACCEPTED ALTERNATES (strict metric misses):\n  %s", strings.Join(acceptedAlternates, "\n  "))
	}
	if len(differences) > 0 {
		t.Logf("ALL PRIMARY-LABEL DIFFERENCES:\n  %s", strings.Join(differences, "\n  "))
	}

	if knownPrecision < heldoutMinPrecision {
		t.Errorf("known-bucket precision %.3f < %.2f", knownPrecision, heldoutMinPrecision)
	}
	if knownRecall < heldoutMinRecall {
		t.Errorf("known-bucket recall %.3f < %.2f", knownRecall, heldoutMinRecall)
	}
}

// accepts reports whether got is an explicitly acceptable alternate label for
// this case (a human would accept either).
func accepts(c evalCase, got string) bool {
	for _, a := range c.AcceptableAlso {
		if a == got {
			return true
		}
	}
	return false
}

func ratio(numerator, denominator int) float64 {
	if denominator == 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}
