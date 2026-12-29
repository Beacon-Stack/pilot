package tmdbtv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/pilot/internal/metadata/apimetrics"
)

func TestInstrument(t *testing.T) {
	c, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tv/1/external_ids"):
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/tv/2/external_ids"):
			w.WriteHeader(http.StatusTooManyRequests)
		case strings.HasSuffix(r.URL.Path, "/tv/3/external_ids"):
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = w.Write([]byte(`<html>`))
		}
	})
	m := metrics.New(metrics.Options{App: "pilot"})
	c.Instrument(apimetrics.New(m.Registerer()).For("tmdb"))

	for _, id := range []int{1, 1, 2, 3, 4} { // the second 1 is answered from memory
		_, _ = c.GetExternalIDs(context.Background(), id)
	}
	srv.Close()
	_, _ = c.GetExternalIDs(context.Background(), 5)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, line := range []string{
		`pilot_metadata_requests_total{app="pilot",outcome="ok",provider="tmdb"} 1`,
		`pilot_metadata_requests_total{app="pilot",outcome="rate_limited",provider="tmdb"} 1`,
		`pilot_metadata_requests_total{app="pilot",outcome="unauthorized",provider="tmdb"} 1`,
		`pilot_metadata_requests_total{app="pilot",outcome="bad_response",provider="tmdb"} 1`,
		`pilot_metadata_requests_total{app="pilot",outcome="unreachable",provider="tmdb"} 1`,
		`pilot_metadata_request_duration_seconds_count{app="pilot",provider="tmdb"} 5`,
		`pilot_metadata_cache_hits_total{app="pilot",provider="tmdb"} 1`,
	} {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("the scrape has no line %s", line)
		}
	}
	if strings.Contains(body, "test-key") {
		t.Error("the TMDB key is in the scrape")
	}
}
