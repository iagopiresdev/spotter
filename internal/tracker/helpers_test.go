package tracker

import (
	"errors"
	"testing"
	"time"
)

func TestTransitionAndPriceHelpers(t *testing.T) {
	if !transitioned("out_of_stock", "in_stock") {
		t.Fatal("expected transition")
	}
	if transitioned("in_stock", "in_stock") {
		t.Fatal("expected no transition")
	}
	if transitioned("", "in_stock") {
		t.Fatal("bootstrap is not a known-state transition")
	}
	if transitioned("unknown", "unknown") {
		t.Fatal("unknown to unknown is not a transition")
	}
	if transitioned("in_stock", "unknown") {
		t.Fatal("transition into unknown is not a signal")
	}
	if from, ok := stockTransition("", "in_stock"); !ok || from != "unknown" {
		t.Fatalf("initial in-stock transition = %q, %t", from, ok)
	}
	if from, ok := stockTransition("", "preorder"); !ok || from != "unknown" {
		t.Fatalf("initial preorder transition = %q, %t", from, ok)
	}
	if from, ok := stockTransition("unknown", "in_stock"); !ok || from != "unknown" {
		t.Fatalf("unknown to in-stock transition = %q, %t", from, ok)
	}
	if from, ok := stockTransition("unknown", "preorder"); !ok || from != "unknown" {
		t.Fatalf("unknown to preorder transition = %q, %t", from, ok)
	}
	if _, ok := stockTransition("", "out_of_stock"); ok {
		t.Fatal("initial out-of-stock observation must not emit")
	}
	if _, ok := stockTransition("unknown", "out_of_stock"); ok {
		t.Fatal("unknown to out-of-stock observation must not emit")
	}
	previous := 30.0
	next := 25.0
	if !priceChanged(&previous, &next) {
		t.Fatal("expected price drop")
	}
	same := 30.0
	if priceChanged(&previous, &same) {
		t.Fatal("same price is not a drop")
	}
	if priceChanged(nil, &next) {
		t.Fatal("nil previous price is not a drop")
	}
	for _, status := range []string{"in_stock", "preorder"} {
		if !actionableStockStatus(status) {
			t.Fatalf("status %q was not actionable", status)
		}
	}
	for _, status := range []string{"", "unknown", "out_of_stock"} {
		if actionableStockStatus(status) {
			t.Fatalf("status %q was actionable", status)
		}
	}
}

func TestBackoffDurationDoublesAndCaps(t *testing.T) {
	base := 30 * time.Second
	maximum := 15 * time.Minute
	for _, test := range []struct {
		failures int
		want     time.Duration
	}{
		{failures: 0, want: base},
		{failures: 1, want: time.Minute},
		{failures: 2, want: 2 * time.Minute},
		{failures: 10, want: maximum},
	} {
		if got := backoffDuration(base, test.failures, maximum); got != test.want {
			t.Fatalf("backoffDuration(%d)=%s, want %s", test.failures, got, test.want)
		}
	}
}

func TestIsBanClassification(t *testing.T) {
	if !isBan(statusTestError{status: 403}) {
		t.Fatal("expected 403 to classify as ban")
	}
	if !isBan(banSignalTestError{}) {
		t.Fatal("expected explicit challenge signal to classify as ban")
	}
	if isBan(errors.New("target: parse envelope: unexpected end of json input")) {
		t.Fatal("parse errors should not classify as ban")
	}
	if isBan(errors.New("upstream body contains status=429 but no typed status")) {
		t.Fatal("untyped text should not classify as ban")
	}
}
