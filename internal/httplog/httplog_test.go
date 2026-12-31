package httplog

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

type refuse struct{}

func (refuse) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestTransport_LogsHostStatusAndNoQuery(t *testing.T) {
	logger, logs := beaconlog.New(beaconlog.Config{Service: "pilot", Level: "debug"})
	old := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(old) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	t.Cleanup(srv.Close)

	for _, next := range []http.RoundTripper{http.DefaultTransport, refuse{}} {
		c := &http.Client{Transport: Transport("indexer", next)}
		if resp, err := c.Get(srv.URL + "/api?apikey=TOPSECRET"); err == nil { //nolint:noctx // a test call
			_ = resp.Body.Close()
		}
	}

	got := logs.Buffer.Entries()
	if len(got) != 2 {
		t.Fatalf("%d lines, want 2: %v", len(got), got)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	for i, msg := range []string{"outbound call", "outbound call failed"} {
		l := got[i]
		if l.Message != msg || l.Level != "DEBUG" || l.Fields["host"] != host || l.Fields["component"] != "indexer" || l.Fields["duration_ms"] == nil {
			t.Errorf("line %d: %+v", i, l)
		}
		if strings.Contains(fmt.Sprint(l), "TOPSECRET") {
			t.Errorf("the query string was logged: %+v", l)
		}
	}
	if fmt.Sprint(got[0].Fields["status"]) != "418" {
		t.Errorf("status = %v", got[0].Fields["status"])
	}
}
