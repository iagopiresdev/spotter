package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/iagopiresdev/spotter/internal/eventbus"
)

func TestRunRequiresDatabaseURL(t *testing.T) {
	err := run(context.Background(), config{ConsumerName: "test.relay"}, slog.Default())
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Fatalf("expected missing DATABASE_URL error, got %v", err)
	}
}

func TestDiagnosticLogExcludesPayload(t *testing.T) {
	var output bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&output, nil))
	handler := diagnosticHandler(log, "test.relay")

	if err := handler(context.Background(), eventbus.Row{
		ID:      42,
		Type:    "drop-detected",
		TraceID: "trace-safe",
		Payload: []byte(`{"password":"must-not-appear"}`),
	}); err != nil {
		t.Fatalf("handler: %v", err)
	}
	text := output.String()
	if strings.Contains(text, "must-not-appear") || strings.Contains(text, "password") {
		t.Fatalf("diagnostic log exposed payload: %s", text)
	}
	for _, expected := range []string{"drop-detected", "trace-safe", "42"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("diagnostic log missing %q: %s", expected, text)
		}
	}
}
