package stallwatcher

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
)

type stallMetrics struct {
	polls      *prometheus.CounterVec
	lastPoll   *prometheus.GaugeVec
	stalled    *prometheus.GaugeVec
	handled    *prometheus.CounterVec
	researches prometheus.Counter
	expired    prometheus.Counter
}

// Instrument exposes what the watcher sees and does as metrics. Call it
// once, before Run.
func (s *Service) Instrument(reg prometheus.Registerer) {
	m := &stallMetrics{
		polls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_stall_watcher_polls_total",
			Help: "Times Haul was asked for stalled torrents, by outcome (ok, failed). Not counted while no Haul client is set up.",
		}, []string{"outcome"}),
		// No labels: vectors so the figures are absent while unknown.
		lastPoll: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pilot_stall_watcher_last_poll_timestamp_seconds",
			Help: "When Haul last answered the stall watcher, in Unix time.",
		}, nil),
		stalled: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pilot_stalled_torrents",
			Help: "Torrents Haul reports as stalled, including ones Pilot did not grab. Absent while Haul does not answer.",
		}, nil),
		handled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_stalled_grabs_total",
			Help: "Grabs blocklisted because their download stalled, by reason: stall_no_peers_ever or stall_activity_lost.",
		}, []string{"reason"}),
		researches: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "pilot_stall_researches_total",
			Help: "Searches for another release asked for after a stalled download.",
		}),
		expired: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "pilot_expired_grabs_total",
			Help: "Grabs marked failed because a day passed with no torrent hash from the download client.",
		}),
	}
	m.polls.WithLabelValues("ok")
	m.polls.WithLabelValues("failed")
	m.handled.WithLabelValues(blocklist.ReasonStallNoPeersEver)
	m.handled.WithLabelValues(blocklist.ReasonStallActivityLost)
	reg.MustRegister(m.polls, m.lastPoll, m.stalled, m.handled, m.researches, m.expired)
	s.metrics = m
}

// polled records one answer, or the lack of one, from Haul.
func (m *stallMetrics) polled(stalled int, err error) {
	if m == nil {
		return
	}
	if err != nil {
		m.polls.WithLabelValues("failed").Inc()
		m.stalled.Reset()
		return
	}
	m.polls.WithLabelValues("ok").Inc()
	m.lastPoll.WithLabelValues().Set(float64(time.Now().Unix()))
	m.stalled.WithLabelValues().Set(float64(stalled))
}

// unwatched forgets the last answer once there is no Haul to ask.
func (m *stallMetrics) unwatched() {
	if m != nil {
		m.stalled.Reset()
		m.lastPoll.Reset()
	}
}

func (m *stallMetrics) blocklisted(reason string) {
	if m != nil {
		m.handled.WithLabelValues(reason).Inc()
	}
}

func (m *stallMetrics) researched() {
	if m != nil {
		m.researches.Inc()
	}
}

func (m *stallMetrics) expiredGrab() {
	if m != nil {
		m.expired.Inc()
	}
}
