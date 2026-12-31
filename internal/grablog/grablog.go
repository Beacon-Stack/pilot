// Package grablog puts the ids of a grab on a context, so every line
// logged about it, from the download client to the import, can be found
// with one grab_id.
package grablog

import (
	"context"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	db "github.com/beacon-stack/pilot/internal/db/generated"
)

// With returns ctx with the grab's id and what it is for: the series, and
// the episode or season when it is for one.
func With(ctx context.Context, g db.GrabHistory) context.Context {
	return beaconlog.With(For(ctx, g.SeriesID, g.EpisodeID, g.SeasonNumber), "grab_id", g.ID)
}

// For returns ctx with the ids of what a search or grab is for.
func For(ctx context.Context, seriesID string, episodeID *string, season *int64) context.Context {
	args := make([]any, 0, 6)
	if seriesID != "" {
		args = append(args, "series_id", seriesID)
	}
	if episodeID != nil && *episodeID != "" {
		args = append(args, "episode_id", *episodeID)
	} else if season != nil {
		args = append(args, "season", *season)
	}
	return beaconlog.With(ctx, args...)
}
