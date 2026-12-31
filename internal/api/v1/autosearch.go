package v1

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/dbutil"
	"github.com/beacon-stack/pilot/internal/core/decision"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/searchlog"
	"github.com/beacon-stack/pilot/internal/core/seedcheck"
	"github.com/beacon-stack/pilot/internal/core/show"
	"github.com/beacon-stack/pilot/internal/core/wanted"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/grablog"
	"github.com/beacon-stack/pilot/internal/parser"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// autoSearchDeps gathers the services runAutoSearchAndGrab needs. Lifted
// out of the handler closure so the same flow can be reused by the
// /grabs/by-hash/{hash}/research endpoint, which calls it after
// blocklisting the dead release.
// maxAutoSeedChecks is how many of the best-ranked releases an
// auto-search checks with trackers. The pick is almost always among
// them, and the check costs a round of tracker requests.
const maxAutoSeedChecks = 40

// uncheckedSeeds is the indexer's listed seed count for a release whose
// count was not checked with trackers, and 0 for one that was.
func uncheckedSeeds(r indexer.SearchResult) int {
	if r.SeedsVerified {
		return 0
	}
	return r.ListedSeeds()
}

// episodeRef is an episode id for a log context, nil when there is none.
func episodeRef(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

type autoSearchDeps struct {
	ShowSvc       *show.Service
	IndexerSvc    *indexer.Service
	DownloaderSvc *downloader.Service
	BlocklistSvc  *blocklist.Service
	QualitySvc    *quality.Service
}

// autoSearchParams scopes one auto-search call to a single (series,
// season[, episode]) target. Source is recorded on the resulting
// grab row — "auto_search" makes the stall watcher eligible to
// auto-re-search; "manual_research" stamps user-driven retries so the
// circuit breaker treats them as off-band.
type autoSearchParams struct {
	SeriesID  string
	Season    int
	Episode   int
	EpisodeID string
	Source    string
	// Packs narrows the releases considered by whether they are season
	// packs. The zero value considers both.
	Packs packMode
	// Asked is set when a person asked for this search (the episode's or
	// season's Search button, Grab again on a removed file). It ends the
	// holds of the episodes it covers; any other search skips them.
	Asked bool
	// Replaces is the stalled grab this search is to replace. Its release
	// is never picked again, not even from another indexer.
	Replaces *db.GrabHistory
}

// heldReason is why an automatic search skipped a held episode.
const heldReason = "its file was removed, and Pilot will not fetch it again until you ask"

// checkHolds applies episode holds to a search. A search a person asked
// for ends the holds of the episodes it covers: the episode, or for a
// season search the whole season. Any other search is skipped when it
// covers a held episode, a season search when any episode of the season
// is held (a season pack would fetch it again). It returns a body to
// answer with when the search is skipped.
func checkHolds(ctx context.Context, showSvc *show.Service, p autoSearchParams) (*autoSearchResultBody, error) {
	episodeID := p.EpisodeID
	if episodeID == "" && p.Episode > 0 {
		if ep, err := showSvc.EpisodeByNumber(ctx, p.SeriesID, p.Season, p.Episode); err == nil {
			episodeID = ep.ID
		}
	}
	if p.Asked {
		if episodeID != "" {
			if _, err := showSvc.EndHold(ctx, episodeID); err != nil && !errors.Is(err, show.ErrNotFound) {
				return nil, err
			}
			return nil, nil
		}
		if p.Episode == 0 {
			return nil, showSvc.EndSeasonHolds(ctx, p.SeriesID, p.Season)
		}
		return nil, nil
	}
	if episodeID != "" {
		ep, err := showSvc.GetEpisode(ctx, episodeID)
		if err == nil && ep.HeldSince != nil {
			return &autoSearchResultBody{Result: "skipped", Reason: heldReason}, nil
		}
		return nil, nil
	}
	if p.Episode == 0 {
		n, err := showSvc.HeldInSeason(ctx, p.SeriesID, p.Season)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return &autoSearchResultBody{Result: "skipped", Reason: fmt.Sprintf(
				"%d episode(s) of season %d had their file removed, and a season pack would fetch them again; Pilot will not until you ask", n, p.Season)}, nil
		}
	}
	return nil, nil
}

// packMode says whether a search may pick a season pack.
type packMode int

const (
	packsAllowed packMode = iota // packs and single episodes alike
	packsOnly                    // a whole season is wanted: nothing smaller will do
	packsNever                   // one episode is wanted: a pack would re-download the rest
)

// filterPacks keeps the releases mode allows.
func filterPacks(results []indexer.SearchResult, mode packMode) []indexer.SearchResult {
	if mode == packsAllowed {
		return results
	}
	kept := make([]indexer.SearchResult, 0, len(results))
	for _, r := range results {
		if parser.Parse(r.Title).EpisodeInfo.IsSeasonPack == (mode == packsOnly) {
			kept = append(kept, r)
		}
	}
	return kept
}

// pickBestViable returns the release to grab from viable, which is in
// ranking order. Among releases of the top quality and revision only, it
// prefers one listed by several indexers: more confidence that its seed
// count is real.
func pickBestViable(viable []indexer.SearchResult) indexer.SearchResult {
	best := viable[0]
	sameTier := func(r indexer.SearchResult) bool {
		return r.QualityScore == best.QualityScore && r.Quality.EffectiveRevision() == best.Quality.EffectiveRevision()
	}
	titleCounts := make(map[string]int)
	for _, r := range viable {
		if sameTier(r) {
			titleCounts[r.Title]++
		}
	}
	for _, r := range viable {
		if !sameTier(r) {
			break // viable is ranked; nothing later is in the top tier
		}
		if titleCounts[r.Title] > 1 && titleCounts[r.Title] > titleCounts[best.Title] {
			return r
		}
	}
	return best
}

// pickUnblocked is pickBestViable, passing over torrents blocklisted by
// info hash: indexers list one torrent under their own GUIDs, so a dead
// one comes back from the next indexer. ok is false when none is left.
func pickUnblocked(ctx context.Context, blocklistSvc *blocklist.Service, viable []indexer.SearchResult) (best indexer.SearchResult, ok bool) {
	for len(viable) > 0 {
		best = pickBestViable(viable)
		hash := resultHash(best.DownloadURL)
		if blocklistSvc == nil || hash == "" {
			return best, true
		}
		if blocked, err := blocklistSvc.IsBlocklistedGUIDOrInfoHash(ctx, best.GUID, hash); err != nil || !blocked {
			return best, true
		}
		kept := make([]indexer.SearchResult, 0, len(viable))
		for _, r := range viable {
			if resultHash(r.DownloadURL) != hash {
				kept = append(kept, r)
			}
		}
		viable = kept
	}
	return indexer.SearchResult{}, false
}

// autoSearchResultBody is shared between the public auto-search
// handler and the research handler.
type autoSearchResultBody struct {
	Result       string `json:"result"` // "grabbed", "no_match", "skipped" (a held episode)
	ReleaseTitle string `json:"release_title,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// runAutoSearchAndGrab executes the full search → filter → grab → submit
// flow. Returns a structured result body for "no_match" cases and a
// huma error for fatal ones (series not found, DB errors). Caller wraps
// the body in whatever output struct it needs.
func runAutoSearchAndGrab(ctx context.Context, deps autoSearchDeps, p autoSearchParams) (*autoSearchResultBody, error) {
	showSvc := deps.ShowSvc
	indexerSvc := deps.IndexerSvc
	downloaderSvc := deps.DownloaderSvc
	blocklistSvc := deps.BlocklistSvc
	qualitySvc := deps.QualitySvc

	source := p.Source
	if source == "" {
		source = "auto_search"
	}

	why := searchlog.Automatic
	if p.Asked {
		why = searchlog.Manual
	}
	ctx = searchlog.Because(ctx, why)
	season := int64(p.Season)
	ctx = grablog.For(ctx, p.SeriesID, episodeRef(p.EpisodeID), &season)
	logger := beaconlog.Component(slog.Default(), "search")

	if skip, err := checkHolds(ctx, showSvc, p); err != nil {
		return nil, huma.NewError(http.StatusInternalServerError, "failed to check the episode's hold", err)
	} else if skip != nil {
		logger.InfoContext(ctx, "search skipped", "season", p.Season, "episode", p.Episode, "reason", skip.Reason)
		return skip, nil
	}

	series, err := showSvc.Get(ctx, p.SeriesID)
	if err != nil {
		if errors.Is(err, show.ErrNotFound) {
			return nil, huma.Error404NotFound("series not found")
		}
		return nil, huma.NewError(http.StatusInternalServerError, "failed to get series", err)
	}

	tally := searchlog.Start(logger)
	var searchErr error
	// finish logs the search: what it was for, and what came of it.
	finish := func(res *autoSearchResultBody) *autoSearchResultBody {
		reason := res.Reason
		if searchErr != nil && reason == searchErr.Error() {
			reason = "no results, and some indexers failed" // the line names them
		}
		tally.Finish(ctx, "series", series.Title, "season", p.Season, "episode", p.Episode,
			"result", res.Result, "release", res.ReleaseTitle, "reason", reason)
		return res
	}
	if p.Asked {
		logChange(ctx, "manual search started", "series", series.Title, "season", p.Season, "episode", p.Episode)
	}

	absoluteEp, tvdbToAbs := episodeContext(ctx, showSvc, series, p.Season, p.Episode)
	groups := searchPlan(series, p.Season, p.Episode, absoluteEp, series.SeriesType == "anime")
	var snap indexer.Snapshot
	snap, searchErr = indexerSvc.SearchStream(ctx, groups, nil)

	// Filter results to only include the requested series and season/episode.
	tally.Found(len(snap.Results), snap.Outcomes)
	results := filterByEpisode(snap.Results, series.Title, series.AlternateTitles, p.Season, p.Episode, absoluteEp, tvdbToAbs)
	tally.RejectMissing(ctx, snap.Results, results, "wrong_series_or_episode")
	matching := results
	results = filterPacks(results, p.Packs)
	tally.RejectMissing(ctx, matching, results, "pack_or_single_not_wanted")

	// Check the best-ranked releases' seed counts with trackers (through
	// Haul), so a release whose seeders have gone is tagged and skipped.
	// With no Haul to ask, or a failed check, the indexers' counts stay.
	if deps.DownloaderSvc != nil && len(results) > 0 {
		asked, answered, vErr := seedcheck.NewService(deps.DownloaderSvc).VerifyResults(ctx, indexerSvc, results, maxAutoSeedChecks, nil)
		switch {
		case vErr != nil && !errors.Is(vErr, seedcheck.ErrUnavailable):
			logger.WarnContext(ctx, "auto-search: seed check failed, using the indexers' counts", "error", vErr)
		case vErr == nil && asked > 0:
			logger.DebugContext(ctx, "auto-search: checked seed counts with trackers", "asked", asked, "answered", answered)
		}
	}

	// Tag releases outside the series' quality profile. For auto-search
	// these tags also gate the viable set further down, so the auto-grab
	// never picks a release rejected by the profile.
	var profile *quality.Profile
	if qualitySvc != nil && series.QualityProfileID != "" {
		if prof, err := qualitySvc.Get(ctx, series.QualityProfileID); err == nil {
			profile = &prof
			applyQualityProfile(results, profile)
		}
	}

	// When the episode already has a file of known quality, only real
	// upgrades (or a PROPER of the same quality) are viable. Without this
	// an auto-search for an episode on disk grabbed the top result even if
	// it was worse than the file. A file of unknown quality doesn't gate:
	// the user asked for this search explicitly.
	var current *plugin.Quality
	if p.EpisodeID != "" && p.Episode > 0 {
		if files, err := showSvc.ListFiles(ctx, p.SeriesID); err == nil {
			if cur := wanted.BestFileQuality(files, p.EpisodeID); cur != nil && cur.Score() > 0 {
				current = cur
			}
		}
	}

	if len(results) == 0 {
		reason := "no results from any indexer"
		if searchErr != nil {
			reason = searchErr.Error()
		}
		return finish(&autoSearchResultBody{
			Result: "no_match",
			Reason: reason,
		}), nil
	}

	// Auto-search honors the per-indexer min_seeders filter and the
	// blocklist filter. Search() already populates FilterReasons for
	// min_seeders violations; we additionally check blocklist here.
	// A release is "viable" for auto-grab if it has no filter reasons.
	// One blocklist query for all of them, not one per release.
	var blocked map[string]bool
	if blocklistSvc != nil {
		guids := make([]string, len(results))
		for i, r := range results {
			guids[i] = r.GUID
		}
		blocked, _ = blocklistSvc.BlocklistedGUIDs(ctx, guids)
	}
	var viable []indexer.SearchResult
	for _, r := range results {
		if len(r.FilterReasons) > 0 {
			tally.Reject(ctx, r, r.FilterReasons[0])
			continue
		}
		if current != nil {
			if ok, why := decision.Evaluate(r.Quality, current, profile); !ok {
				tally.Reject(ctx, r, why)
				continue
			}
		}
		if blocked[r.GUID] {
			tally.Reject(ctx, r, "blocklisted")
			continue
		}
		if p.Replaces != nil && isReplaced(p.Replaces, r.GUID, r.Title, resultHash(r.DownloadURL)) {
			tally.Reject(ctx, r, "release_being_replaced")
			continue
		}
		viable = append(viable, r)
	}

	if len(viable) == 0 {
		reason := fmt.Sprintf("found %d results but all were filtered (below min_seeders or on blocklist)", len(results))
		if current != nil {
			reason = fmt.Sprintf("found %d results but none is an upgrade over the current %s file", len(results), current.Name)
		}
		return finish(&autoSearchResultBody{
			Result: "no_match",
			Reason: reason,
		}), nil
	}

	// A caller that stopped waiting was told nothing came of this; with a
	// download to replace, that has to stay true.
	if p.Replaces != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ctx = context.WithoutCancel(ctx)
	}

	best, ok := pickUnblocked(ctx, blocklistSvc, viable)
	if !ok {
		tally.RejectMissing(ctx, viable, nil, "blocklisted")
		return finish(&autoSearchResultBody{
			Result: "no_match",
			Reason: fmt.Sprintf("found %d results but all were filtered (below min_seeders or on blocklist)", len(results)),
		}), nil
	}

	// Look up series for TMDB id + title (used by Haul's history
	// index and rename-on-complete). Best-effort; fall back to
	// whatever we already had if the lookup fails.
	var seriesTitle string
	var seriesYear int
	var seriesTMDBID int
	if s, sErr := showSvc.Get(ctx, p.SeriesID); sErr == nil {
		seriesTitle = s.Title
		seriesYear = s.Year
		seriesTMDBID = int(s.TMDBID)
	}

	release := plugin.Release{
		GUID:         best.GUID,
		Title:        best.Title,
		Protocol:     best.Protocol,
		DownloadURL:  best.DownloadURL,
		Size:         best.Size,
		Quality:      best.Quality,
		MediaType:    "tv",
		MediaTitle:   seriesTitle,
		MediaYear:    seriesYear,
		SeasonNumber: p.Season,
		// Arr-side identity for Haul's history lookup.
		TMDBID:    seriesTMDBID,
		SeriesID:  p.SeriesID,
		EpisodeID: p.EpisodeID,
	}

	// Record the grab. Source is whatever the caller said — stall
	// watcher uses this to decide whether to auto-re-search on later
	// failure ("auto_search" yes; "manual_research" or anything else no).
	row, err := indexerSvc.CreateGrab(ctx, indexer.GrabRequest{
		SeriesID:       p.SeriesID,
		EpisodeID:      p.EpisodeID,
		SeasonNumber:   p.Season,
		Release:        release,
		IndexerID:      best.IndexerID,
		Source:         source,
		UncheckedSeeds: uncheckedSeeds(best),
	})
	if err != nil {
		logger.ErrorContext(ctx, "grab could not be recorded", "release", release.Title, "error", err)
		return nil, huma.NewError(http.StatusInternalServerError, "failed to record grab", err)
	}
	ctx = grablog.With(ctx, row)

	// Submit to download client.
	if downloaderSvc != nil {
		clientID, itemID, addErr := downloaderSvc.Add(ctx, release, nil)
		if addErr != nil {
			// Mark the grab as failed so the search-time guardrail
			// doesn't keep surfacing "already grabbed" on a release
			// that never actually made it to the download client.
			_ = indexerSvc.UpdateGrabStatus(ctx, row.ID, "failed")
			// nilerr: we intentionally return the rejection as a
			// structured "no_match" body instead of a 500 so the UI
			// can show the user why the grab failed.
			return finish(&autoSearchResultBody{ //nolint:nilerr
				Result:       "no_match",
				ReleaseTitle: best.Title,
				Reason:       "download client rejected: " + addErr.Error(),
			}), nil
		}
		if p.Replaces != nil && itemID != "" && strings.EqualFold(itemID, dbutil.NullStringValue(p.Replaces.ClientItemID)) {
			// A .torrent link hides its info hash until it is added. This
			// one is the stalled torrent itself, so the client still has
			// one torrent, and removing the "old" one would lose both.
			_ = indexerSvc.UpdateGrabStatus(ctx, row.ID, "failed")
			return finish(&autoSearchResultBody{
				Result: "no_match",
				Reason: "the best other release turned out to be the same torrent",
			}), nil
		}
		_ = indexerSvc.UpdateGrabDownloadClient(ctx, db.UpdateGrabDownloadClientParams{
			ID:               row.ID,
			DownloadClientID: dbutil.NullableString(clientID),
			ClientItemID:     dbutil.NullableString(itemID),
		})
		if itemID != "" && release.Protocol == plugin.ProtocolTorrent {
			_ = indexerSvc.UpdateGrabInfoHash(ctx, row.ID, itemID)
		}
	}

	return finish(&autoSearchResultBody{
		Result:       "grabbed",
		ReleaseTitle: best.Title,
	}), nil
}
