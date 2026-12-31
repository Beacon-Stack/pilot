package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/google/uuid"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// slowRun is how long a run takes before its end is logged at INFO even
// when it had nothing to do.
const slowRun = 30 * time.Second

type runKey struct{}

// outcome is what a job says about its run.
type outcome struct {
	mu     sync.Mutex
	failed bool
	did    bool
	fields []any
}

// Fail marks the run ctx belongs to as failed, for the task metrics. A
// job logs its own errors; this only says how the run is counted.
// Outside a scheduler run it does nothing.
func Fail(ctx context.Context) {
	if o, ok := ctx.Value(runKey{}).(*outcome); ok {
		o.mu.Lock()
		o.failed = true
		o.mu.Unlock()
	}
}

// Report gives the run ctx belongs to the figures its "task finished"
// line shows. The line is at INFO when the run did something, and at
// DEBUG when there was nothing to do. Outside a scheduler run it does
// nothing.
func Report(ctx context.Context, did bool, fields ...any) {
	if o, ok := ctx.Value(runKey{}).(*outcome); ok {
		o.mu.Lock()
		o.did = o.did || did
		o.fields = append(o.fields, fields...)
		o.mu.Unlock()
	}
}

// run performs a job once, logs it and counts it. Every line the job
// writes with its context carries the task's name and this run's id.
func (s *Scheduler) run(ctx context.Context, j Job) {
	ctx = beaconlog.With(ctx, "task", j.Name, "run_id", uuid.NewString()[:8])
	o := &outcome{}
	ctx = context.WithValue(ctx, runKey{}, o)

	m := s.metrics
	if m != nil {
		m.running.WithLabelValues(j.Name).Inc()
	}
	s.logger.DebugContext(ctx, "task started")
	start := time.Now()
	func() {
		defer func() {
			// Not recovered for good: the panic goes on after it is said
			// which task it was.
			if p := recover(); p != nil {
				s.logger.ErrorContext(ctx, "task panicked", "error", fmt.Sprint(p), "stack", string(debug.Stack()))
				panic(p)
			}
		}()
		j.Fn(ctx)
	}()
	now := time.Now()

	o.mu.Lock()
	failed, did, fields := o.failed, o.did, o.fields
	o.mu.Unlock()

	level := slog.LevelDebug
	if !failed && (did || now.Sub(start) > slowRun) {
		level = slog.LevelInfo
	}
	s.logger.Log(ctx, level, "task finished",
		append(fields, "failed", failed, "duration_ms", now.Sub(start).Milliseconds())...)

	if m == nil {
		return
	}
	m.running.WithLabelValues(j.Name).Dec()
	m.took.WithLabelValues(j.Name).Set(now.Sub(start).Seconds())
	m.lastRun.WithLabelValues(j.Name).Set(float64(now.Unix()))
	if failed {
		m.runs.WithLabelValues(j.Name, "failed").Inc()
		return
	}
	m.runs.WithLabelValues(j.Name, "ok").Inc()
	m.lastSuccess.WithLabelValues(j.Name).Set(float64(now.Unix()))
}
