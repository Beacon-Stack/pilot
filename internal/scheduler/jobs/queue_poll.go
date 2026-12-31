// Package jobs provides the built-in scheduler job definitions.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/pilot/internal/core/queue"
	"github.com/beacon-stack/pilot/internal/scheduler"
)

// QueuePoll returns a Job that polls all active downloads and updates their
// status in the database. Runs at the given interval (minimum 10 seconds).
func QueuePoll(svc *queue.Service, interval time.Duration, logger *slog.Logger) scheduler.Job {
	if interval < 10*time.Second {
		interval = 10 * time.Second
	}
	return scheduler.Job{
		Name:     "queue_poll",
		Interval: interval,
		Fn: func(ctx context.Context) {
			if err := svc.PollAndUpdate(ctx); err != nil {
				scheduler.Fail(ctx)
				logger.ErrorContext(ctx, "task failed", "error", err)
			}
		},
	}
}
