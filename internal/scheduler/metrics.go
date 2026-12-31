package scheduler

import (
	"github.com/prometheus/client_golang/prometheus"
)

type taskMetrics struct {
	runs        *prometheus.CounterVec
	running     *prometheus.GaugeVec
	took        *prometheus.GaugeVec
	lastRun     *prometheus.GaugeVec
	lastSuccess *prometheus.GaugeVec
}

// Instrument exposes how each task is doing as metrics. Call it once,
// after every task is added and before Start.
func (s *Scheduler) Instrument(reg prometheus.Registerer) {
	gauge := func(name, help string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, []string{"task"})
	}
	m := &taskMetrics{
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pilot_task_runs_total",
			Help: "Finished runs of a scheduled task, by outcome (ok, failed).",
		}, []string{"task", "outcome"}),
		running:     gauge("pilot_task_running", "Runs of a scheduled task in progress."),
		took:        gauge("pilot_task_last_duration_seconds", "How long a scheduled task's last finished run took."),
		lastRun:     gauge("pilot_task_last_run_timestamp_seconds", "When a scheduled task last finished, in Unix time. Absent until its first run since Pilot started."),
		lastSuccess: gauge("pilot_task_last_success_timestamp_seconds", "When a scheduled task last finished without failing, in Unix time. Absent until its first good run since Pilot started."),
	}
	interval := gauge("pilot_task_interval_seconds", "How often a scheduled task runs.")
	for _, j := range s.jobs {
		interval.WithLabelValues(j.Name).Set(j.Interval.Seconds())
		m.running.WithLabelValues(j.Name)
		m.runs.WithLabelValues(j.Name, "ok")
		m.runs.WithLabelValues(j.Name, "failed")
	}
	reg.MustRegister(m.runs, m.running, m.took, m.lastRun, m.lastSuccess, interval)
	s.metrics = m
}
