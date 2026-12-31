package failing

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestTracker(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	tr := New(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	line := func() string { s := buf.String(); buf.Reset(); return s }

	down := errors.New("connection refused")
	tr.Failed(ctx, "a", down, "search failed")
	if got := line(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "connection refused") {
		t.Errorf("first failure = %q, want one WARN with the error", got)
	}
	tr.Failed(ctx, "a", down, "search failed")
	if got := line(); got != "" {
		t.Errorf("second failure = %q, want nothing at INFO", got)
	}
	tr.Failed(ctx, "a", errors.New("search returned HTTP 401"), "search failed")
	if got := line(); !strings.Contains(got, "level=ERROR") {
		t.Errorf("refusal while failing = %q, want an ERROR", got)
	}
	tr.OK(ctx, "a", "answering again")
	if got := line(); !strings.Contains(got, "level=INFO") || !strings.Contains(got, "answering again") {
		t.Errorf("recovery = %q", got)
	}
	tr.OK(ctx, "a", "answering again")
	tr.Failed(ctx, "b", context.Canceled, "search failed")
	if got := line(); got != "" {
		t.Errorf("a success after a success and a cancelled call logged %q", got)
	}
	tr.Failed(ctx, "b", errors.New("indexer reported error 100: Incorrect user credentials"), "search failed")
	if got := line(); strings.Count(got, "level=ERROR") != 1 || strings.Contains(got, "WARN") {
		t.Errorf("first refusal = %q, want one ERROR", got)
	}
}
