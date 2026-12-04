package v1

import (
	"context"
	"log/slog"
	"strconv"
	"sync"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/show"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
)

// NewSearchRequestHandler returns an event-bus handler for
// TypeSearchRequested: episodes that have just become wanted (a refresh
// found them on TMDB after they aired) are searched for and the best
// release each one's quality profile accepts is grabbed.
//
// Searches go through one queue and run one at a time, so a refresh that
// turns up many episodes doesn't hit the indexers all at once.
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
			return episodeStillWanted(ctx, q, p)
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
	}
	return h.handle
}

type searchRequestHandler struct {
	logger        *slog.Logger
	queue         *searchQueue
	lookupEpisode func(ctx context.Context, episodeID string) (season, episode int, err error)
}

func (h *searchRequestHandler) handle(ctx context.Context, e events.Event) {
	if e.Type != events.TypeSearchRequested {
		return
	}
	if e.ShowID == "" {
		h.logger.Warn("search request: event has no series")
		return
	}
	ids, _ := e.Data["episode_ids"].([]string)
	targets := make([]autoSearchParams, 0, len(ids))
	for _, id := range ids {
		season, episode, err := h.lookupEpisode(ctx, id)
		if err != nil {
			h.logger.Warn("search request: episode lookup failed",
				"series_id", e.ShowID, "episode_id", id, "error", err)
			continue
		}
		targets = append(targets, episodeTarget(e.ShowID, id, int64(season), int64(episode)))
	}
	if queued := h.queue.add(targets); queued > 0 {
		h.logger.Info("search request: episodes queued", "series_id", e.ShowID, "episodes", queued)
	}
}

// episodeStillWanted reports whether the episode is still worth
// searching for by the time its turn in the queue comes: monitored (it
// and its series), without a file, and without a download already under
// way for it or for its whole season.
func episodeStillWanted(ctx context.Context, q db.Querier, p autoSearchParams) bool {
	ep, err := q.GetEpisode(ctx, p.EpisodeID)
	if err != nil || !ep.Monitored || ep.HasFile {
		return false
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
		if g.EpisodeID != nil && *g.EpisodeID == p.EpisodeID {
			return false
		}
		seasonPack := g.EpisodeID == nil || *g.EpisodeID == ""
		if seasonPack && g.SeasonNumber != nil && int(*g.SeasonNumber) == p.Season {
			return false
		}
	}
	return true
}

// searchQueue searches for episodes one at a time in the background. An
// episode already waiting is not queued twice.
type searchQueue struct {
	mu      sync.Mutex
	pending []autoSearchParams
	queued  map[string]bool // keys of pending targets and the one being searched
	running bool

	search func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error)
	// wanted is asked just before each search; a target that is no longer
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

// add queues the targets not already waiting and returns how many it took.
func (q *searchQueue) add(targets []autoSearchParams) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	added := 0
	for _, t := range targets {
		key := searchKey(t)
		if q.queued[key] {
			continue
		}
		q.queued[key] = true
		q.pending = append(q.pending, t)
		added++
	}
	if added > 0 && !q.running {
		q.running = true
		go q.run()
	}
	return added
}

func (q *searchQueue) run() {
	ctx := context.Background()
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
		t := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()

		q.searchOne(ctx, t)

		q.mu.Lock()
		delete(q.queued, searchKey(t))
		q.mu.Unlock()
	}
}

func (q *searchQueue) searchOne(ctx context.Context, t autoSearchParams) {
	if !q.wanted(ctx, t) {
		return
	}
	res, err := q.search(ctx, t)
	if err != nil {
		q.logger.Warn("queued search failed",
			"series_id", t.SeriesID, "season", t.Season, "episode", t.Episode, "error", err)
		return
	}
	q.logger.Info("queued search finished",
		"series_id", t.SeriesID, "season", t.Season, "episode", t.Episode,
		"result", res.Result, "release", res.ReleaseTitle, "reason", res.Reason)
}
