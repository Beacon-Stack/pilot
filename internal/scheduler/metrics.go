package scheduler

import (
	"context"
	"sync/atomic"
	"time"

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

type runKey struct{}

// Fail marks the run ctx belongs to as failed, for the task metrics. A
// job logs its own errors; this only says how the run is counted.
// Outside a scheduler run it does nothing.
func Fail(ctx context.Context) {
	if failed, ok := ctx.Value(runKey{}).(*atomic.Bool); ok {
		failed.Store(true)
	}
}

// run performs a job once and counts it.
func (s *Scheduler) run(ctx context.Context, j Job) {
	m := s.metrics
	if m == nil {
		j.Fn(ctx)
		return
	}
	failed := new(atomic.Bool)
	m.running.WithLabelValues(j.Name).Inc()
	start := time.Now()
	j.Fn(context.WithValue(ctx, runKey{}, failed))
	now := time.Now()
	m.running.WithLabelValues(j.Name).Dec()
	m.took.WithLabelValues(j.Name).Set(now.Sub(start).Seconds())
	m.lastRun.WithLabelValues(j.Name).Set(float64(now.Unix()))
	if failed.Load() {
		m.runs.WithLabelValues(j.Name, "failed").Inc()
		return
	}
	m.runs.WithLabelValues(j.Name, "ok").Inc()
	m.lastSuccess.WithLabelValues(j.Name).Set(float64(now.Unix()))
}
