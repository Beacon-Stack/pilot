package importlist

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type listMetrics struct {
	syncs       *prometheus.CounterVec
	lastSuccess *prometheus.GaugeVec
	added       prometheus.Counter
	addFailed   prometheus.Counter
}

// Instrument exposes import list syncs as metrics. Lists are labelled by
// id; pilot_import_list_info gives each id its name. Call it once at
// startup.
func (s *Service) Instrument(reg prometheus.Registerer) {
	m := &listMetrics{
		syncs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_import_list_syncs_total",
			Help: "Times an import list was fetched, by outcome (ok, failed).",
		}, []string{"list_id", "outcome"}),
		lastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pilot_import_list_last_success_timestamp_seconds",
			Help: "When an import list was last fetched, in Unix time. Absent until its first good fetch since Pilot started.",
		}, []string{"list_id"}),
		added: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "pilot_import_list_series_added_total",
			Help: "Series added by import lists.",
		}),
		addFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "pilot_import_list_series_failed_total",
			Help: "Series on an import list that could not be added.",
		}),
	}
	reg.MustRegister(m.syncs, m.lastSuccess, m.added, m.addFailed)
	s.metrics = m
}

func (m *listMetrics) synced(listID string, err error) {
	if m == nil {
		return
	}
	if err != nil {
		m.syncs.WithLabelValues(listID, "failed").Inc()
		return
	}
	m.syncs.WithLabelValues(listID, "ok").Inc()
	m.lastSuccess.WithLabelValues(listID).Set(float64(time.Now().Unix()))
}

func (m *listMetrics) seriesAdded(err error) {
	if m == nil {
		return
	}
	if err != nil {
		m.addFailed.Inc()
		return
	}
	m.added.Inc()
}
