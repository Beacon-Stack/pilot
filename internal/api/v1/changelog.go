package v1

import (
	"context"
	"fmt"
	"log/slog"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/core/show"
)

// logChange logs something done through the API: what was changed, with
// its id and name. The request's id and the kind of caller are on ctx.
// Settings that hold a credential are named, never shown.
func logChange(ctx context.Context, what string, args ...any) {
	beaconlog.Component(slog.Default(), "api").InfoContext(ctx, what, args...)
}

// logTest logs the outcome of a connection test a person asked for.
func logTest(ctx context.Context, what string, err error, args ...any) {
	logger := beaconlog.Component(slog.Default(), "api")
	if err != nil {
		logger.WarnContext(ctx, what+" test failed", append(args, "error", err)...)
		return
	}
	logger.InfoContext(ctx, what+" test passed", args...)
}

// logSeriesEdit logs which of a series' settings an edit changed, as
// "old -> new".
func logSeriesEdit(ctx context.Context, before, after show.Series) {
	args := []any{"series_id", after.ID, "title", after.Title}
	for _, f := range []struct {
		name     string
		old, new any
	}{
		{"monitored", before.Monitored, after.Monitored},
		{"monitor_new_seasons", before.MonitorNewSeasons, after.MonitorNewSeasons},
		{"quality_profile_id", before.QualityProfileID, after.QualityProfileID},
		{"library_id", before.LibraryID, after.LibraryID},
		{"series_type", before.SeriesType, after.SeriesType},
		{"path", before.Path, after.Path},
	} {
		if f.old != f.new {
			args = append(args, f.name, fmt.Sprintf("%v -> %v", f.old, f.new))
		}
	}
	logChange(ctx, "series edited", args...)
}
