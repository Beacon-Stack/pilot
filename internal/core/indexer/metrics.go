package indexer

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/pilot/pkg/plugin"
)

type searchMetrics struct {
	searches *prometheus.CounterVec
	took     *prometheus.HistogramVec
	results  *prometheus.CounterVec
	grabs    *prometheus.CounterVec
}

// Instrument counts indexer requests and grabs as metrics, as they
// happen. Indexers are labelled by id; pilot_indexer_info gives each id
// its name. Call it once at startup, before the first search.
func (s *Service) Instrument(reg prometheus.Registerer) {
	m := &searchMetrics{
		searches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_indexer_searches_total",
			Help: "Requests to an indexer, by type (search, or rss for its latest releases) and outcome (ok, timeout, failed, or canceled when Pilot stopped waiting).",
		}, []string{"indexer_id", "type", "outcome"}),
		took: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pilot_indexer_search_duration_seconds",
			Help:    "How long an indexer took to answer or time out. Canceled requests are left out.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 15, 25},
		}, []string{"indexer_id"}),
		results: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_indexer_search_results_total",
			Help: "Releases an indexer returned, before any filtering.",
		}, []string{"indexer_id"}),
		grabs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_grabs_total",
			Help: "Releases grabbed, by who chose them (interactive, auto_search, manual_research) and protocol (torrent, nzb).",
		}, []string{"source", "protocol"}),
	}
	for _, source := range []string{"interactive", "auto_search"} {
		for _, protocol := range []plugin.Protocol{plugin.ProtocolTorrent, plugin.ProtocolNZB} {
			m.grabs.WithLabelValues(source, string(protocol))
		}
	}
	reg.MustRegister(m.searches, m.took, m.results, m.grabs)
	s.metrics = m
}

// request counts one request to an indexer. ctx is the caller's, not the
// one carrying the per-indexer timeout: it tells a search nobody waits
// for any more from an indexer that is slow.
func (m *searchMetrics) request(ctx context.Context, indexerID, kind string, took time.Duration, results int, err error) {
	if m == nil {
		return
	}
	outcome := "ok"
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.Canceled):
		outcome = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		outcome = "timeout"
	default:
		outcome = "failed"
	}
	m.searches.WithLabelValues(indexerID, kind, outcome).Inc()
	m.results.WithLabelValues(indexerID).Add(float64(results))
	if outcome != "canceled" {
		m.took.WithLabelValues(indexerID).Observe(took.Seconds())
	}
}

// grabbed counts one recorded grab. The protocol of an interactive grab
// comes from the request body, so anything unknown is "unknown" rather
// than a new series.
func (m *searchMetrics) grabbed(source string, protocol plugin.Protocol) {
	if m == nil {
		return
	}
	switch source {
	case "interactive", "auto_search", "manual_research":
	default:
		source = "other"
	}
	switch protocol {
	case plugin.ProtocolTorrent, plugin.ProtocolNZB:
	default:
		protocol = plugin.ProtocolUnknown
	}
	m.grabs.WithLabelValues(source, string(protocol)).Inc()
}

// RecentHealth is how an indexer did in its last few searches.
type RecentHealth struct {
	Misses     int  // searches that timed out or failed, of the last healthWindow
	Struggling bool // interactive searches wait less for it
}

// RecentHealth returns the recent health of every indexer searched so
// far, keyed by indexer ID.
func (s *Service) RecentHealth() map[string]RecentHealth {
	out := make(map[string]RecentHealth)
	for id, recent := range s.health.snapshot() {
		var h RecentHealth
		for _, miss := range recent {
			if miss {
				h.Misses++
			}
		}
		h.Struggling = h.Misses >= struggleMisses
		out[id] = h
	}
	return out
}
