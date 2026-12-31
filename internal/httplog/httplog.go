// Package httplog logs calls to other services at DEBUG: who was called,
// how it answered and how long it took. The path and query are left out,
// because that is where indexers and media servers take their keys.
package httplog

import (
	"log/slog"
	"net/http"
	"time"
)

// Transport returns next with each call logged as one made by component
// ("indexer", "downloader", ...). The lines carry the request context's
// fields, so a call can be traced to the search or grab it was made for.
func Transport(component string, next http.RoundTripper) http.RoundTripper {
	return &transport{component: component, next: next}
}

type transport struct {
	component string
	next      http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	logger := slog.Default()
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return t.next.RoundTrip(req)
	}
	start := time.Now()
	resp, err := t.next.RoundTrip(req)
	args := []any{
		"component", t.component,
		"method", req.Method,
		"host", req.URL.Host,
		"duration_ms", time.Since(start).Milliseconds(),
	}
	if err != nil {
		logger.DebugContext(ctx, "outbound call failed", append(args, "error", err)...)
		return resp, err
	}
	logger.DebugContext(ctx, "outbound call", append(args, "status", resp.StatusCode)...)
	return resp, nil
}

// CloseIdleConnections passes http.Client.CloseIdleConnections on.
func (t *transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
