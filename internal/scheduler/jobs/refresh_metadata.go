package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/pilot/internal/core/show"
	"github.com/beacon-stack/pilot/internal/scheduler"
)

// RefreshMetadata returns a Job that brings every series' seasons and
// episodes in line with TMDB: stored episodes get its current details, and
// seasons and episodes announced since the series was added are created.
// Runs every 12 hours.
func RefreshMetadata(showSvc *show.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "refresh_metadata",
		Interval: 12 * time.Hour,
		Fn: func(ctx context.Context) {
			logger.Info("task started", "task", "refresh_metadata")
			start := time.Now()

			if err := runRefreshMetadata(ctx, showSvc, logger); err != nil {
				scheduler.Fail(ctx)
				logger.Warn("task failed",
					"task", "refresh_metadata",
					"error", err,
					"duration_ms", time.Since(start).Milliseconds(),
				)
				return
			}

			logger.Info("task finished",
				"task", "refresh_metadata",
				"duration_ms", time.Since(start).Milliseconds(),
			)
		},
	}
}

func runRefreshMetadata(ctx context.Context, showSvc *show.Service, logger *slog.Logger) error {
	// IMDb/TVDB ids for any series that doesn't have them yet.
	if _, err := showSvc.BackfillExternalIDs(ctx); err != nil {
		logger.Warn("refresh_metadata: external ids backfill failed", "error", err)
	}

	result, err := showSvc.List(ctx, show.ListRequest{Page: 1, PerPage: 10000})
	if err != nil {
		return err
	}

	for _, s := range result.Series {
		added, err := showSvc.RefreshEpisodes(ctx, s.ID)
		if err != nil {
			logger.Warn("refresh_metadata: failed for series",
				"series", s.Title, "tmdb_id", s.TMDBID, "error", err)
			continue
		}
		logger.Info("refresh_metadata: updated", "series", s.Title, "episodes_added", len(added))
	}
	return nil
}
