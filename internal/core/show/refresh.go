package show

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/metadata/tmdbtv"
)

// RefreshMetadata re-fetches series-level metadata from TMDB (including
// alternate titles) and updates the row. Episode metadata is NOT
// refreshed here — call RefreshEpisodeMetadata for that.
//
// Used to backfill alternate_titles for series that were added before
// the alternates feature shipped (the column starts as []), and to pick
// up alternate-title additions on TMDB after a series has aged in the
// library.
func (s *Service) RefreshMetadata(ctx context.Context, seriesID string) (Series, error) {
	if s.meta == nil {
		return Series{}, ErrMetadataNotConfigured
	}

	row, err := s.q.GetSeries(ctx, seriesID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Series{}, ErrNotFound
		}
		return Series{}, fmt.Errorf("get series: %w", err)
	}

	detail, err := s.meta.GetSeries(ctx, int(row.TmdbID))
	if err != nil {
		return Series{}, fmt.Errorf("fetch series metadata: %w", err)
	}

	altTitles, altErr := s.meta.GetAlternativeTitles(ctx, int(row.TmdbID))
	if altErr != nil {
		s.logger.WarnContext(ctx, "refresh metadata: alternate titles fetch failed (continuing)",
			"series_id", seriesID, "tmdb_id", row.TmdbID, "error", altErr)
		altTitles = nil
	}
	altTitlesJSON, err := json.Marshal(altTitles)
	if err != nil || altTitles == nil {
		altTitlesJSON = []byte("[]")
	}

	genresJSON, err := json.Marshal(detail.Genres)
	if err != nil {
		return Series{}, fmt.Errorf("marshal genres: %w", err)
	}

	var runtimeMinutes *int64
	if detail.RuntimeMinutes > 0 {
		v := int64(detail.RuntimeMinutes)
		runtimeMinutes = &v
	}

	now := time.Now().UTC().Format(time.RFC3339)
	updated, err := s.q.UpdateSeriesMetadata(ctx, db.UpdateSeriesMetadataParams{
		ImdbID:              keepIMDB(row.ImdbID, detail.IMDBID),
		Title:               detail.Title,
		SortTitle:           sortTitle(detail.Title),
		Year:                int64(detail.Year),
		Overview:            detail.Overview,
		RuntimeMinutes:      runtimeMinutes,
		GenresJson:          string(genresJSON),
		PosterUrl:           toNullString(detail.PosterPath),
		FanartUrl:           toNullString(detail.BackdropPath),
		Status:              detail.Status,
		Network:             toNullString(detail.Network),
		AirTime:             row.AirTime,
		Certification:       row.Certification,
		MetadataRefreshedAt: &now,
		UpdatedAt:           now,
		AlternateTitles:     string(altTitlesJSON),
		TvdbID:              keepTVDB(row.TvdbID, detail.TVDBID),
		ID:                  seriesID,
	})
	if err != nil {
		return Series{}, fmt.Errorf("update series metadata: %w", err)
	}

	if s.BackfillAnimeIfNeeded(ctx, seriesID, int(row.TmdbID), row.SeriesType) {
		updated.SeriesType = "anime"
	}

	s.logger.DebugContext(ctx, "series metadata refreshed",
		"series_id", seriesID,
		"tmdb_id", row.TmdbID,
		"alternate_titles_count", len(altTitles))

	return rowToSeries(updated)
}

// RefreshEpisodes brings a series' seasons and episodes in line with TMDB.
// Episodes already stored get TMDB's current title, overview, air date,
// still and runtime. Seasons and episodes TMDB has that the library
// doesn't are created, which is how a season announced after the series
// was added arrives. It returns the episodes it created.
//
// A new season is monitored when the series monitors new seasons
// (specials never are), and a new episode is monitored when its season
// is. Nothing is removed: a season or episode TMDB has dropped stays.
//
// New monitored episodes of a monitored series that have only just aired
// are searched for in the background.
func (s *Service) RefreshEpisodes(ctx context.Context, seriesID string) ([]Episode, error) {
	if s.meta == nil {
		return nil, ErrMetadataNotConfigured
	}

	series, err := s.q.GetSeries(ctx, seriesID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get series: %w", err)
	}
	tmdbID := int(series.TmdbID)

	detail, err := s.meta.GetSeries(ctx, tmdbID)
	if err != nil {
		return nil, fmt.Errorf("fetch series metadata: %w", err)
	}

	seasonRows, err := s.q.ListSeasonsBySeriesID(ctx, seriesID)
	if err != nil {
		return nil, fmt.Errorf("list seasons: %w", err)
	}
	seasons := make(map[int]db.Season, len(seasonRows))
	for _, row := range seasonRows {
		seasons[int(row.SeasonNumber)] = row
	}

	episodeRows, err := s.q.ListEpisodesBySeriesID(ctx, seriesID)
	if err != nil {
		return nil, fmt.Errorf("list episodes: %w", err)
	}
	type episodeKey struct{ season, episode int }
	stored := make(map[episodeKey]db.Episode, len(episodeRows))
	for _, ep := range episodeRows {
		stored[episodeKey{int(ep.SeasonNumber), int(ep.EpisodeNumber)}] = ep
	}

	var added []Episode
	for _, ss := range detail.Seasons {
		details, err := s.meta.GetSeasonEpisodes(ctx, tmdbID, ss.SeasonNumber)
		if err != nil {
			// The season is tried again on the next refresh.
			s.logger.WarnContext(ctx, "refresh: failed to fetch season episodes",
				"tmdb_id", tmdbID, "season", ss.SeasonNumber, "error", err)
			continue
		}

		season, ok := seasons[ss.SeasonNumber]
		if !ok {
			season, err = s.q.CreateSeason(ctx, db.CreateSeasonParams{
				ID:           uuid.NewString(),
				SeriesID:     seriesID,
				SeasonNumber: int64(ss.SeasonNumber),
				Monitored:    ss.SeasonNumber > 0 && series.MonitorNewSeasons,
			})
			if err != nil {
				return added, fmt.Errorf("create season %d: %w", ss.SeasonNumber, err)
			}
			seasons[ss.SeasonNumber] = season
			s.logger.InfoContext(ctx, "refresh: season added",
				"series_id", seriesID, "title", series.Title,
				"season", ss.SeasonNumber, "monitored", season.Monitored)
		}

		for _, d := range details {
			if ep, ok := stored[episodeKey{ss.SeasonNumber, d.EpisodeNumber}]; ok {
				if p, changed := refreshedEpisode(ep, d); changed {
					_, _ = s.q.UpdateEpisode(ctx, p)
				}
				continue
			}
			row, err := s.q.CreateEpisode(ctx, db.CreateEpisodeParams{
				ID:             uuid.NewString(),
				SeriesID:       seriesID,
				SeasonID:       season.ID,
				SeasonNumber:   int64(ss.SeasonNumber),
				EpisodeNumber:  int64(d.EpisodeNumber),
				AirDate:        toNullString(d.AirDate),
				Title:          d.Title,
				Overview:       d.Overview,
				Monitored:      season.Monitored,
				StillPath:      d.StillPath,
				RuntimeMinutes: int64(d.RuntimeMinutes),
			})
			if err != nil {
				return added, fmt.Errorf("create episode S%02dE%02d: %w", ss.SeasonNumber, d.EpisodeNumber, err)
			}
			stored[episodeKey{ss.SeasonNumber, d.EpisodeNumber}] = row
			added = append(added, rowToEpisode(row))
		}
	}

	if len(added) == 0 {
		return nil, nil
	}
	// Anime is searched by absolute episode number, which counts across
	// seasons, so the new episodes need theirs.
	if series.SeriesType == "anime" {
		if err := s.populateAbsoluteNumbers(ctx, seriesID); err != nil {
			s.logger.WarnContext(ctx, "refresh: absolute numbers not updated", "series_id", seriesID, "error", err)
		}
	}
	s.logger.InfoContext(ctx, "refresh: episodes added",
		"series_id", seriesID, "title", series.Title, "episodes", len(added))
	if series.Monitored {
		s.requestSearch(ctx, seriesID, recentlyAired(added, time.Now()))
	}
	return added, nil
}

// recentAirWindow is how far back a newly added episode may have aired
// and still be searched for when it is added. TMDB often lists an episode
// only around the day it airs, after its release has been and gone from
// the indexers' feeds; anything older is back catalogue, which is
// searched when the user asks.
const recentAirWindow = 14 * 24 * time.Hour

// recentlyAired returns the monitored episodes that aired within
// recentAirWindow of now, or air by tomorrow (an air date has no time
// zone, so tomorrow's may already be out).
func recentlyAired(episodes []Episode, now time.Time) []Episode {
	var out []Episode
	for _, ep := range episodes {
		if !ep.Monitored || ep.AirDate == "" {
			continue
		}
		aired, err := time.Parse("2006-01-02", ep.AirDate)
		if err != nil {
			continue
		}
		if aired.Before(now.Add(-recentAirWindow)) || aired.After(now.Add(24*time.Hour)) {
			continue
		}
		out = append(out, ep)
	}
	return out
}

// requestSearch asks for the given episodes of a series to be searched
// for in the background.
func (s *Service) requestSearch(ctx context.Context, seriesID string, episodes []Episode) {
	if s.bus == nil || len(episodes) == 0 {
		return
	}
	ids := make([]string, len(episodes))
	for i, ep := range episodes {
		ids[i] = ep.ID
	}
	s.bus.Publish(ctx, events.Event{
		Type:   events.TypeSearchRequested,
		ShowID: seriesID,
		Data:   map[string]any{"episode_ids": ids},
	})
}

// sortTitle returns a normalised sort key by stripping common leading articles.
// refreshedEpisode merges fresh TMDB data into a stored episode. Titles,
// overviews and air dates are taken from TMDB when it has them: an
// episode added before it aired is stored as "Episode 1" with no
// overview, and without this it kept that placeholder forever, which
// then ended up in renamed file names. Empty TMDB fields never blank
// out stored ones. changed is false when there is nothing to write.
func refreshedEpisode(ep db.Episode, d tmdbtv.EpisodeDetail) (db.UpdateEpisodeParams, bool) {
	p := db.UpdateEpisodeParams{
		ID:             ep.ID,
		Title:          ep.Title,
		Overview:       ep.Overview,
		AirDate:        ep.AirDate,
		HasFile:        ep.HasFile,
		StillPath:      ep.StillPath,
		RuntimeMinutes: ep.RuntimeMinutes,
	}
	if d.Title != "" {
		p.Title = d.Title
	}
	if d.Overview != "" {
		p.Overview = d.Overview
	}
	if d.AirDate != "" {
		airDate := d.AirDate
		p.AirDate = &airDate
	}
	if d.StillPath != "" {
		p.StillPath = d.StillPath
	}
	if d.RuntimeMinutes > 0 {
		p.RuntimeMinutes = int64(d.RuntimeMinutes)
	}
	sameAirDate := (p.AirDate == nil) == (ep.AirDate == nil) &&
		(p.AirDate == nil || *p.AirDate == *ep.AirDate)
	changed := p.Title != ep.Title || p.Overview != ep.Overview || !sameAirDate ||
		p.StillPath != ep.StillPath || p.RuntimeMinutes != ep.RuntimeMinutes
	return p, changed
}

// keepTVDB prefers a fresh TVDB id from TMDB, and otherwise keeps what
// was stored (a refresh with TMDB briefly missing it shouldn't wipe it).
func keepTVDB(stored *int64, fresh int) *int64 {
	if fresh > 0 || stored == nil {
		return ptrInt64(fresh)
	}
	return stored
}

// keepIMDB is keepTVDB for the IMDb id.
func keepIMDB(stored *string, fresh string) *string {
	if fresh != "" || stored == nil {
		return &fresh
	}
	return stored
}

// ExternalIDLookup is the optional MetadataProvider method that reads a
// series' IMDb/TVDB ids on their own (tmdbtv.Client has it).
type ExternalIDLookup interface {
	GetExternalIDs(ctx context.Context, tmdbID int) (tmdbtv.ExternalIDs, error)
}

// BackfillExternalIDs looks up IMDb and TVDB ids for series that don't
// have them yet — those added before Pilot stored them. Each series is
// asked about once: a series TMDB has no id for is stored as ”/0. A
// short pause between requests keeps a large library well inside TMDB's
// rate limit. Returns how many series were updated.
func (s *Service) BackfillExternalIDs(ctx context.Context) (int, error) {
	lookup, ok := s.meta.(ExternalIDLookup)
	if !ok || s.meta == nil {
		return 0, nil
	}
	rows, err := s.q.ListSeriesMissingExternalIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list series missing external ids: %w", err)
	}
	updated := 0
	for i, row := range rows {
		if i > 0 {
			select {
			case <-ctx.Done():
				return updated, ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
		ids, err := lookup.GetExternalIDs(ctx, int(row.TmdbID))
		if err != nil {
			s.logger.WarnContext(ctx, "external ids: lookup failed", "series_id", row.ID, "tmdb_id", row.TmdbID, "error", err)
			continue
		}
		imdb := ids.IMDBID
		if err := s.q.SetSeriesExternalIDs(ctx, db.SetSeriesExternalIDsParams{
			ImdbID: &imdb,
			TvdbID: ptrInt64(ids.TVDBID),
			ID:     row.ID,
		}); err != nil {
			return updated, fmt.Errorf("store external ids: %w", err)
		}
		updated++
	}
	if updated > 0 {
		s.logger.InfoContext(ctx, "external ids: filled in", "series", updated)
	}
	return updated, nil
}
