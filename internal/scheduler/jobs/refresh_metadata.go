package jobs

import (
	"context"
	"log/slog"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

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
			if err := runRefreshMetadata(ctx, showSvc, logger); err != nil {
				scheduler.Fail(ctx)
				logger.ErrorContext(ctx, "task failed", "error", err)
			}
		},
	}
}

func runRefreshMetadata(ctx context.Context, showSvc *show.Service, logger *slog.Logger) error {
	// IMDb/TVDB ids for any series that doesn't have them yet.
	if _, err := showSvc.BackfillExternalIDs(ctx); err != nil {
		logger.WarnContext(ctx, "refresh_metadata: external ids backfill failed", "error", err)
	}

	result, err := showSvc.List(ctx, show.ListRequest{Page: 1, PerPage: 10000})
	if err != nil {
		return err
	}

	episodes, failed := 0, 0
	for _, s := range result.Series {
		ctx := beaconlog.With(ctx, "series_id", s.ID)
		added, err := showSvc.RefreshEpisodes(ctx, s.ID)
		if err != nil {
			failed++
			logger.WarnContext(ctx, "refresh_metadata: failed for series",
				"series", s.Title, "tmdb_id", s.TMDBID, "error", err)
			continue
		}
		episodes += len(added)
		logger.DebugContext(ctx, "refresh_metadata: updated", "series", s.Title, "episodes_added", len(added))
	}
	scheduler.Report(ctx, len(result.Series) > 0,
		"series", len(result.Series), "episodes_added", episodes, "series_failed", failed)
	return nil
}
