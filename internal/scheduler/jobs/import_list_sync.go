package jobs

import (
	"context"
	"time"

	"github.com/beacon-stack/pilot/internal/core/importlist"
	"github.com/beacon-stack/pilot/internal/scheduler"
)

// ImportListSync returns a Job that syncs all enabled import lists every 6 hours.
func ImportListSync(svc *importlist.Service) scheduler.Job {
	return scheduler.Job{
		Name:     "import_list_sync",
		Interval: 6 * time.Hour,
		Fn: func(ctx context.Context) {
			result := svc.Sync(ctx)
			if len(result.Errors) > 0 {
				scheduler.Fail(ctx)
			}
			scheduler.Report(ctx, result.ListsProcessed > 0,
				"lists_processed", result.ListsProcessed,
				"series_added", result.SeriesAdded,
				"series_skipped", result.SeriesSkipped,
				"errors", len(result.Errors),
			)
		},
	}
}
