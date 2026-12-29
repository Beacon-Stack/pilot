// Package apimetrics counts requests to the services series information
// comes from (TMDB, Trakt), the same way for each.
package apimetrics

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the counts for every provider.
type Metrics struct {
	requests *prometheus.CounterVec
	took     *prometheus.HistogramVec
	cached   *prometheus.CounterVec
}

// New registers the metrics.
func New(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_metadata_requests_total",
			Help: "Requests to a metadata service, by provider (tmdb, trakt) and outcome: ok, not_found, unauthorized (bad API key), rate_limited, http_error, timeout, unreachable, bad_response, canceled.",
		}, []string{"provider", "outcome"}),
		took: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pilot_metadata_request_duration_seconds",
			Help:    "How long a metadata service took to answer or fail.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		}, []string{"provider"}),
		cached: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_metadata_cache_hits_total",
			Help: "Metadata lookups answered from memory, without a request.",
		}, []string{"provider"}),
	}
	reg.MustRegister(m.requests, m.took, m.cached)
	return m
}

// For returns the counts for one provider.
func (m *Metrics) For(provider string) *Provider {
	m.requests.WithLabelValues(provider, "ok")
	return &Provider{m: m, name: provider}
}

// Provider counts one service's requests. A nil Provider does nothing.
type Provider struct {
	m    *Metrics
	name string
}

// Done counts a request that was sent. status is the HTTP status, 0 when
// no answer came; err is what the caller gets.
func (p *Provider) Done(ctx context.Context, took time.Duration, status int, err error) {
	if p == nil {
		return
	}
	p.m.requests.WithLabelValues(p.name, outcome(ctx, status, err)).Inc()
	p.m.took.WithLabelValues(p.name).Observe(took.Seconds())
}

// CacheHit counts a lookup that needed no request.
func (p *Provider) CacheHit() {
	if p != nil {
		p.m.cached.WithLabelValues(p.name).Inc()
	}
}

func outcome(ctx context.Context, status int, err error) string {
	if err == nil {
		return "ok"
	}
	switch status {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "unauthorized"
	case http.StatusTooManyRequests:
		return "rate_limited"
	}
	if status != 0 && status != http.StatusOK {
		return "http_error"
	}
	var netErr net.Error
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case status == http.StatusOK:
		return "bad_response"
	}
	return "unreachable"
}
