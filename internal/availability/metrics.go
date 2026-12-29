package availability

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type refreshMetrics struct {
	total    *prometheus.CounterVec
	last     *prometheus.GaugeVec
	episodes *prometheus.GaugeVec
}

// Instrument exposes the reads of the media servers' contents as
// metrics. Call it once, before the first Refresh.
func (s *Service) Instrument(reg prometheus.Registerer) {
	m := &refreshMetrics{
		total: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_media_server_syncs_total",
			Help: "Times Pilot read which episodes the media servers hold, by outcome (ok, failed). Not counted while no media server is set up.",
		}, []string{"outcome"}),
		// No labels: a vector so the figures are absent until there is one.
		last: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pilot_media_server_last_sync_timestamp_seconds",
			Help: "When the media servers' contents were last read, in Unix time.",
		}, nil),
		episodes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pilot_media_server_episodes",
			Help: "Episodes the media servers listed at the last read, added up over servers and libraries.",
		}, nil),
	}
	m.total.WithLabelValues("ok")
	m.total.WithLabelValues("failed")
	reg.MustRegister(m.total, m.last, m.episodes)
	s.metrics = m
}

// refreshed counts one read of the media servers.
func (m *refreshMetrics) refreshed(servers, episodes int, err error) {
	if m == nil {
		return
	}
	if err != nil {
		m.total.WithLabelValues("failed").Inc()
		return
	}
	if servers == 0 {
		m.last.Reset()
		m.episodes.Reset()
		return
	}
	m.total.WithLabelValues("ok").Inc()
	m.last.WithLabelValues().Set(float64(time.Now().Unix()))
	m.episodes.WithLabelValues().Set(float64(episodes))
}
