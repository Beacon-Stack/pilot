package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/removal"
	"github.com/beacon-stack/pilot/internal/core/searchlog"
	"github.com/beacon-stack/pilot/internal/core/show"
	"github.com/beacon-stack/pilot/internal/parser"
)

// regrabDeps is what downloading a removed file again needs. The steps
// are named by what is used of them, so the choice between the same
// release and a search can be tested without indexers.
type regrabDeps struct {
	removed  func(ctx context.Context, id string) (removal.RemovedFile, error)
	releases func(ctx context.Context, seriesID string, season, episode int) ([]indexer.SearchResult, error)
	grab     func(ctx context.Context, seriesID string, body grabReleaseBody) (string, error)
	search   func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error)
}

type regrabBody struct {
	Result       string `json:"result" enum:"grabbed,no_match,skipped" doc:"grabbed: a release is downloading. no_match and skipped: none was started; reason says why"`
	SameRelease  bool   `json:"same_release" doc:"True when the release the file came from was found and grabbed; false when Pilot searched for the episode instead"`
	ReleaseTitle string `json:"release_title,omitempty" doc:"The release that is downloading now"`
	Reason       string `json:"reason,omitempty"`
}

// regrab downloads a removed file again: the release it came from when
// the record names one, it held this episode alone and an indexer still
// lists it; otherwise the best single-episode release a search for the
// episode finds. A season pack (or a multi-episode release) is never
// grabbed again for one episode: it would download the season's other
// episodes again and replace the files they have.
func regrab(ctx context.Context, d regrabDeps, id string) (*regrabBody, error) {
	ctx = searchlog.Because(ctx, searchlog.Manual)
	f, err := d.removed(ctx, id)
	if err != nil {
		return nil, removalError(err, "read the removed file")
	}
	if f.EpisodeID == "" || f.SeriesID == "" {
		return nil, huma.Error422UnprocessableEntity("the episode is no longer in Pilot. Add the series again to download it")
	}
	season, episode := int(f.SeasonNumber), int(f.EpisodeNumber)

	var why string
	switch {
	case f.Release.GUID == "":
		why = "Pilot does not know which release the file came from, so it searched for the episode"
	case f.Release.SeasonPack || len(parser.Parse(f.Release.Title).EpisodeInfo.Episodes) > 1:
		why = "the file came from a release holding other episodes too, which would download them again and replace their files, so Pilot searched for this episode alone"
	default:
		results, err := d.releases(ctx, f.SeriesID, season, episode)
		if r, ok := sameRelease(results, f.Release); ok {
			b := grabBodyFor(r)
			b.EpisodeID, b.SeasonNumber = f.EpisodeID, season
			title, err := d.grab(ctx, f.SeriesID, b)
			if err != nil {
				return nil, err
			}
			return &regrabBody{Result: "grabbed", SameRelease: true, ReleaseTitle: title}, nil
		}
		if err != nil {
			why = "the indexers could not be asked for the same release, so Pilot searched for the episode"
		} else {
			why = "no indexer lists the same release any more, so Pilot searched for the episode"
		}
	}

	res, err := d.search(ctx, autoSearchParams{
		SeriesID: f.SeriesID, Season: season, Episode: episode, EpisodeID: f.EpisodeID,
		Source: "interactive", Packs: packsNever, Asked: true,
	})
	if err != nil {
		return nil, err
	}
	out := &regrabBody{Result: res.Result, ReleaseTitle: res.ReleaseTitle, Reason: why}
	if res.Reason != "" {
		out.Reason += ": " + res.Reason
	}
	return out, nil
}

// sameRelease finds the release a removed file came from among search
// results, by its GUID.
func sameRelease(results []indexer.SearchResult, rel removal.Release) (indexer.SearchResult, bool) {
	for _, r := range results {
		if rel.GUID != "" && r.GUID == rel.GUID {
			return r, true
		}
	}
	return indexer.SearchResult{}, false
}

func grabBodyFor(r indexer.SearchResult) grabReleaseBody {
	return grabReleaseBody{
		GUID: r.GUID, Title: r.Title, IndexerID: r.IndexerID, Protocol: string(r.Protocol),
		DownloadURL: r.DownloadURL, Size: r.Size, Quality: r.Quality, UncheckedSeeds: uncheckedSeeds(r),
	}
}

// RegisterRemovedFileGrabRoute registers POST
// /api/v1/removed-files/{id}/grab, which downloads a removed file again
// through Pilot's usual grab and search.
func RegisterRemovedFileGrabRoute(api huma.API, svc *removal.Service, showSvc *show.Service, indexerSvc *indexer.Service,
	downloaderSvc *downloader.Service, blocklistSvc *blocklist.Service, qualitySvc *quality.Service) {
	deps := autoSearchDeps{ShowSvc: showSvc, IndexerSvc: indexerSvc, DownloaderSvc: downloaderSvc, BlocklistSvc: blocklistSvc, QualitySvc: qualitySvc}
	gd := grabDeps{ShowSvc: deps.ShowSvc, IndexerSvc: deps.IndexerSvc, DownloaderSvc: deps.DownloaderSvc, BlocklistSvc: deps.BlocklistSvc}
	d := regrabDeps{
		removed: svc.GetRemoved,
		releases: func(ctx context.Context, seriesID string, season, episode int) ([]indexer.SearchResult, error) {
			series, err := deps.ShowSvc.Get(ctx, seriesID)
			if err != nil {
				return nil, err
			}
			abs, tvdbToAbs := episodeContext(ctx, deps.ShowSvc, series, season, episode)
			snap, err := deps.IndexerSvc.SearchStream(ctx, searchPlan(series, season, episode, abs, series.SeriesType == "anime"), nil)
			return filterByEpisode(snap.Results, series.Title, series.AlternateTitles, season, episode, abs, tvdbToAbs), err
		},
		grab: func(ctx context.Context, seriesID string, body grabReleaseBody) (string, error) {
			row, err := grabRelease(ctx, gd, seriesID, body)
			return row.ReleaseTitle, err
		},
		search: func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
			return runAutoSearchAndGrab(ctx, deps, p)
		},
	}
	type output struct {
		Body *regrabBody
	}
	huma.Register(api, huma.Operation{
		OperationID: "grab-removed-file-again",
		Method:      http.MethodPost,
		Path:        "/api/v1/removed-files/{id}/grab",
		Summary:     "Download a removed file again",
		Description: "Grabs the release the file came from when the record names one, it held this episode alone, and an indexer still lists it (matched by GUID). Otherwise, and always when the file came from a season pack or a multi-episode release, searches for this episode alone, never a pack, and grabs the best release its quality profile wants, as the episode's Search button does. Either way the episode's hold ends. Errors are those of the grab and the search.",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalIDInput) (*output, error) {
		body, err := regrab(ctx, d, in.ID)
		if err != nil {
			return nil, err
		}
		return &output{Body: body}, nil
	})
}
