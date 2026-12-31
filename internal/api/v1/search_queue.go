package v1

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/show"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
)

// NewSearchRequestHandler returns an event-bus handler for
// TypeSearchRequested: episodes that have just become wanted (a series
// was added, or a refresh found them on TMDB after they aired) are
// searched for and the best release each one's quality profile accepts
// is grabbed.
//
// Searches go through one queue and run one at a time, so a long series
// or a refresh that turns up many episodes doesn't hit the indexers all
// at once.
func NewSearchRequestHandler(
	q db.Querier,
	showSvc *show.Service,
	indexerSvc *indexer.Service,
	downloaderSvc *downloader.Service,
	blocklistSvc *blocklist.Service,
	qualitySvc *quality.Service,
	logger *slog.Logger,
) events.Handler {
	deps := autoSearchDeps{
		ShowSvc:       showSvc,
		IndexerSvc:    indexerSvc,
		DownloaderSvc: downloaderSvc,
		BlocklistSvc:  blocklistSvc,
		QualitySvc:    qualitySvc,
	}
	queue := newSearchQueue(
		func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
			return runAutoSearchAndGrab(ctx, deps, p)
		},
		func(ctx context.Context, p autoSearchParams) bool {
			return stillWanted(ctx, q, p)
		},
		logger,
	)
	h := &searchRequestHandler{
		logger: logger,
		queue:  queue,
		lookupEpisode: func(ctx context.Context, id string) (int, int, error) {
			ep, err := showSvc.GetEpisode(ctx, id)
			if err != nil {
				return 0, 0, err
			}
			return ep.SeasonNumber, ep.EpisodeNumber, nil
		},
		listEpisodes: showSvc.EpisodesOfSeries,
	}
	return h.handle
}

type searchRequestHandler struct {
	logger        *slog.Logger
	queue         *searchQueue
	lookupEpisode func(ctx context.Context, episodeID string) (season, episode int, err error)
	listEpisodes  func(ctx context.Context, seriesID string) ([]show.Episode, error)
}

func (h *searchRequestHandler) handle(ctx context.Context, e events.Event) {
	if e.Type != events.TypeSearchRequested {
		return
	}
	if e.ShowID == "" {
		h.logger.WarnContext(ctx, "search request: event has no series")
		return
	}
	var items []searchItem
	if all, _ := e.Data["all_missing"].(bool); all {
		episodes, err := h.listEpisodes(ctx, e.ShowID)
		if err != nil {
			h.logger.WarnContext(ctx, "search request: listing episodes failed", "series_id", e.ShowID, "error", err)
			return
		}
		if season, ok := eventInt(e.Data, "season"); ok {
			episodes = slices.DeleteFunc(episodes, func(ep show.Episode) bool { return ep.SeasonNumber != season })
		}
		items = planSeriesSearch(e.ShowID, episodes, time.Now().UTC().Format("2006-01-02"))
	} else {
		ids, _ := e.Data["episode_ids"].([]string)
		for _, id := range ids {
			season, episode, err := h.lookupEpisode(ctx, id)
			if err != nil {
				h.logger.WarnContext(ctx, "search request: episode lookup failed",
					"series_id", e.ShowID, "episode_id", id, "error", err)
				continue
			}
			items = append(items, searchItem{target: queuedEpisode(e.ShowID, id, season, episode)})
		}
	}
	if queued := h.queue.add(ctx, items); queued > 0 {
		h.logger.InfoContext(ctx, "search request: searches queued", "series_id", e.ShowID, "searches", queued)
	}
}

// queuedEpisode is a queued search for one episode. It never takes a
// season pack: the rest of the season is either on disk already or has
// its own place in the queue.
func queuedEpisode(seriesID, episodeID string, season, episode int) autoSearchParams {
	t := episodeTarget(seriesID, episodeID, int64(season), int64(episode))
	t.Packs = packsNever
	return t
}

// planSeriesSearch lays out the searches for every wanted episode of a
// series: monitored, without a file, and aired by today (a YYYY-MM-DD
// date). A season wanted in full is searched for as one season pack, with
// its episodes searched one by one only if no pack is found. Any other
// season, and the specials, are searched episode by episode.
func planSeriesSearch(seriesID string, episodes []show.Episode, today string) []searchItem {
	bySeason := make(map[int][]show.Episode)
	var seasons []int
	for _, ep := range episodes {
		if _, seen := bySeason[ep.SeasonNumber]; !seen {
			seasons = append(seasons, ep.SeasonNumber)
		}
		bySeason[ep.SeasonNumber] = append(bySeason[ep.SeasonNumber], ep)
	}
	sort.Ints(seasons)

	var items []searchItem
	for _, season := range seasons {
		all := bySeason[season]
		var wanted []autoSearchParams
		for _, ep := range all {
			if ep.Wanted(today) {
				wanted = append(wanted, queuedEpisode(seriesID, ep.ID, ep.SeasonNumber, ep.EpisodeNumber))
			}
		}
		if season > 0 && len(wanted) > 1 && len(wanted) == len(all) {
			items = append(items, searchItem{
				target:   autoSearchParams{SeriesID: seriesID, Season: season, Source: "auto_search", Packs: packsOnly},
				fallback: wanted,
			})
			continue
		}
		for _, t := range wanted {
			items = append(items, searchItem{target: t})
		}
	}
	return items
}

// stillWanted reports whether a queued search is still worth running by
// the time its turn comes. Its series must be monitored and nothing may
// be downloading for it already: for an episode, that episode or a pack
// of its season; for a season pack, anything of that season. An episode
// must also still be monitored and without a file.
func stillWanted(ctx context.Context, q db.Querier, p autoSearchParams) bool {
	wholeSeason := p.EpisodeID == ""
	if !wholeSeason {
		ep, err := q.GetEpisode(ctx, p.EpisodeID)
		if err != nil || !ep.Monitored || ep.HasFile || ep.HeldSince != nil {
			return false
		}
	}
	series, err := q.GetSeries(ctx, p.SeriesID)
	if err != nil || !series.Monitored {
		return false
	}
	grabs, err := q.ListActiveGrabs(ctx)
	if err != nil {
		return true // can't tell; the search itself skips a release already grabbed
	}
	for _, g := range grabs {
		if g.SeriesID != p.SeriesID {
			continue
		}
		sameSeason := g.SeasonNumber != nil && int(*g.SeasonNumber) == p.Season
		pack := g.EpisodeID == nil || *g.EpisodeID == ""
		switch {
		case wholeSeason && sameSeason:
			return false
		case !wholeSeason && pack && sameSeason:
			return false
		case !wholeSeason && !pack && *g.EpisodeID == p.EpisodeID:
			return false
		}
	}
	return true
}

// searchItem is one entry in the search queue: a search, and the
// searches to run instead when it finds nothing to grab.
type searchItem struct {
	target   autoSearchParams
	fallback []autoSearchParams
}

// queuedSearch is a searchItem waiting its turn, with the log fields of
// whatever asked for it.
type queuedSearch struct {
	searchItem
	ctx context.Context
}

// searchQueue runs searches one at a time in the background. A search
// already waiting is not queued twice.
type searchQueue struct {
	mu      sync.Mutex
	pending []queuedSearch
	queued  map[string]bool // keys of pending searches and the one running
	running bool

	search func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error)
	// wanted is asked just before each search; one that is no longer
	// wanted (its file arrived, it was unmonitored) is dropped.
	wanted func(ctx context.Context, p autoSearchParams) bool
	logger *slog.Logger
	idle   func() // test hook, called when the queue drains; nil in production
}

func newSearchQueue(
	search func(context.Context, autoSearchParams) (*autoSearchResultBody, error),
	wanted func(context.Context, autoSearchParams) bool,
	logger *slog.Logger,
) *searchQueue {
	return &searchQueue{queued: make(map[string]bool), search: search, wanted: wanted, logger: logger}
}

func searchKey(p autoSearchParams) string {
	return p.SeriesID + "/" + strconv.Itoa(p.Season) + "/" + strconv.Itoa(p.Episode)
}

// add queues the items not already waiting and returns how many it took.
// Their searches keep the log fields of ctx, but not its deadline.
func (q *searchQueue) add(ctx context.Context, items []searchItem) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	added := 0
	for _, it := range items {
		key := searchKey(it.target)
		if q.queued[key] {
			continue
		}
		q.queued[key] = true
		q.pending = append(q.pending, queuedSearch{searchItem: it, ctx: beaconlog.Detach(ctx)})
		added++
	}
	if added > 0 && !q.running {
		q.running = true
		go q.run()
	}
	return added
}

func (q *searchQueue) run() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.mu.Unlock()
			if q.idle != nil {
				q.idle()
			}
			return
		}
		it := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()

		if !q.searchOne(it.ctx, it.target) {
			for _, f := range it.fallback {
				q.searchOne(it.ctx, f)
			}
		}

		q.mu.Lock()
		delete(q.queued, searchKey(it.target))
		q.mu.Unlock()
	}
}

// searchOne runs one search if it is still wanted and reports whether it
// grabbed a release.
func (q *searchQueue) searchOne(ctx context.Context, t autoSearchParams) bool {
	if !q.wanted(ctx, t) {
		q.logger.DebugContext(ctx, "queued search dropped: no longer wanted",
			"series_id", t.SeriesID, "season", t.Season, "episode", t.Episode)
		return false
	}
	res, err := q.search(ctx, t)
	if err != nil {
		q.logger.WarnContext(ctx, "queued search failed",
			"series_id", t.SeriesID, "season", t.Season, "episode", t.Episode, "error", err)
		return false
	}
	q.logger.DebugContext(ctx, "queued search finished",
		"series_id", t.SeriesID, "season", t.Season, "episode", t.Episode,
		"result", res.Result, "release", res.ReleaseTitle, "reason", res.Reason)
	return res.Result == "grabbed"
}
