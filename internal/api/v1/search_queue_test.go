package v1

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/show"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
)

// queueRecorder records the searches a searchQueue runs.
type queueRecorder struct {
	mu       sync.Mutex
	calls    []autoSearchParams
	active   int
	maxAtOne int
	gate     chan struct{} // when set, each search blocks until it is closed
	unwanted map[string]bool
	noMatch  map[string]bool // search keys that find nothing to grab
}

func (r *queueRecorder) search(_ context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
	r.mu.Lock()
	r.active++
	if r.active > r.maxAtOne {
		r.maxAtOne = r.active
	}
	r.mu.Unlock()
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active--
	r.calls = append(r.calls, p)
	if p.Episode == 99 {
		return nil, errors.New("indexers unreachable")
	}
	if r.noMatch[searchKey(p)] {
		return &autoSearchResultBody{Result: "no_match"}, nil
	}
	return &autoSearchResultBody{Result: "grabbed"}, nil
}

func (r *queueRecorder) wanted(_ context.Context, p autoSearchParams) bool {
	return !r.unwanted[p.EpisodeID]
}

func (r *queueRecorder) searched() []autoSearchParams {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]autoSearchParams(nil), r.calls...)
}

// newTestQueue returns a queue and a channel that receives each time it drains.
func newTestQueue(rec *queueRecorder) (*searchQueue, chan struct{}) {
	q := newSearchQueue(rec.search, rec.wanted, slog.New(slog.NewTextHandler(io.Discard, nil)))
	idle := make(chan struct{}, 8)
	q.idle = func() { idle <- struct{}{} }
	return q, idle
}

func waitIdle(t *testing.T, idle chan struct{}) {
	t.Helper()
	select {
	case <-idle:
	case <-time.After(5 * time.Second):
		t.Fatal("search queue did not drain")
	}
}

func target(episodeID string, season, episode int) autoSearchParams {
	return queuedEpisode("series-1", episodeID, season, episode)
}

// items wraps targets as queue entries without fallbacks.
func items(targets ...autoSearchParams) []searchItem {
	out := make([]searchItem, len(targets))
	for i, t := range targets {
		out[i] = searchItem{target: t}
	}
	return out
}

func TestSearchQueue_SearchesInOrderOneAtATime(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)

	if got := q.add(context.Background(), items(target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3))); got != 3 {
		t.Fatalf("queued %d, want 3", got)
	}
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 3 || calls[0].EpisodeID != "e1" || calls[1].EpisodeID != "e2" || calls[2].EpisodeID != "e3" {
		t.Errorf("searched %+v, want e1, e2, e3 in order", calls)
	}
	if rec.maxAtOne != 1 {
		t.Errorf("%d searches ran at once, want 1", rec.maxAtOne)
	}
	if calls[0].Source != "auto_search" {
		t.Errorf("source = %q, want auto_search so a dead grab is searched again", calls[0].Source)
	}
}

func TestSearchQueue_DoesNotQueueAnEpisodeTwice(t *testing.T) {
	rec := &queueRecorder{gate: make(chan struct{})}
	q, idle := newTestQueue(rec)

	q.add(context.Background(), items(target("e1", 1, 1), target("e2", 1, 2)))
	// e1 is being searched (held at the gate) and e2 is waiting: neither is taken again.
	if got := q.add(context.Background(), items(target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3))); got != 1 {
		t.Errorf("queued %d, want only the 1 new episode", got)
	}
	close(rec.gate)
	waitIdle(t, idle)
	if got := len(rec.searched()); got != 3 {
		t.Errorf("ran %d searches, want 3", got)
	}

	// Once searched, an episode can be queued again.
	if got := q.add(context.Background(), items(target("e1", 1, 1))); got != 1 {
		t.Errorf("queued %d after the queue drained, want 1", got)
	}
	waitIdle(t, idle)
}

func TestSearchQueue_SkipsEpisodesNoLongerWanted(t *testing.T) {
	rec := &queueRecorder{unwanted: map[string]bool{"e2": true}}
	q, idle := newTestQueue(rec)

	q.add(context.Background(), items(target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3)))
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 2 || calls[0].EpisodeID != "e1" || calls[1].EpisodeID != "e3" {
		t.Errorf("searched %+v, want e1 and e3 (e2 is no longer wanted)", calls)
	}
}

func TestSearchQueue_AFailedSearchDoesNotStopTheQueue(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)

	q.add(context.Background(), items(target("bad", 1, 99), target("e1", 1, 1)))
	waitIdle(t, idle)
	if got := len(rec.searched()); got != 2 {
		t.Errorf("ran %d searches, want 2", got)
	}
}

func TestSearchRequest_QueuesTheEpisodes(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)
	h := &searchRequestHandler{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		queue:  q,
		lookupEpisode: func(_ context.Context, id string) (int, int, error) {
			switch id {
			case "e1":
				return 3, 7, nil
			case "e2":
				return 3, 8, nil
			}
			return 0, 0, errors.New("not found")
		},
	}

	// Other events are not this handler's business.
	h.handle(context.Background(), events.Event{Type: events.TypeShowAdded, ShowID: "series-1"})
	// A request without a series or without episodes queues nothing.
	h.handle(context.Background(), events.Event{Type: events.TypeSearchRequested, Data: map[string]any{"episode_ids": []string{"e1"}}})
	h.handle(context.Background(), events.Event{Type: events.TypeSearchRequested, ShowID: "series-1"})
	if got := len(rec.searched()); got != 0 {
		t.Fatalf("ran %d searches before any valid request, want 0", got)
	}

	h.handle(context.Background(), events.Event{
		Type:   events.TypeSearchRequested,
		ShowID: "series-1",
		Data:   map[string]any{"episode_ids": []string{"e1", "gone", "e2"}},
	})
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 2 {
		t.Fatalf("ran %d searches, want 2 (the unknown episode is skipped)", len(calls))
	}
	want := autoSearchParams{SeriesID: "series-1", EpisodeID: "e1", Season: 3, Episode: 7, Source: "auto_search", Packs: packsNever}
	if calls[0] != want {
		t.Errorf("first search = %+v, want %+v", calls[0], want)
	}
	if calls[1].EpisodeID != "e2" || calls[1].Episode != 8 {
		t.Errorf("second search = %+v, want S03E08", calls[1])
	}
}

// wantedQuerier answers the three queries stillWanted makes.
type wantedQuerier struct {
	db.Querier
	episode  db.Episode
	series   db.Series
	grabs    []db.GrabHistory
	grabsErr error
}

func (w *wantedQuerier) GetEpisode(context.Context, string) (db.Episode, error) {
	if w.episode.ID == "" {
		return db.Episode{}, errors.New("not found")
	}
	return w.episode, nil
}
func (w *wantedQuerier) GetSeries(context.Context, string) (db.Series, error) { return w.series, nil }
func (w *wantedQuerier) ListActiveGrabs(context.Context) ([]db.GrabHistory, error) {
	return w.grabs, w.grabsErr
}

func TestStillWanted_Episode(t *testing.T) {
	str := func(s string) *string { return &s }
	num := func(n int64) *int64 { return &n }
	wantedEp := db.Episode{ID: "e1", Monitored: true}
	monitored := db.Series{ID: "series-1", Monitored: true}

	for _, tc := range []struct {
		name string
		q    *wantedQuerier
		want bool
	}{
		{"missing and monitored", &wantedQuerier{episode: wantedEp, series: monitored}, true},
		{"episode deleted", &wantedQuerier{series: monitored}, false},
		{"episode unmonitored", &wantedQuerier{episode: db.Episode{ID: "e1"}, series: monitored}, false},
		{"file arrived", &wantedQuerier{episode: db.Episode{ID: "e1", Monitored: true, HasFile: true}, series: monitored}, false},
		{"held after its file was removed", &wantedQuerier{episode: db.Episode{ID: "e1", Monitored: true, HeldSince: str("2026-12-13T00:00:00Z")}, series: monitored}, false},
		{"series unmonitored", &wantedQuerier{episode: wantedEp, series: db.Series{ID: "series-1"}}, false},
		{"already downloading", &wantedQuerier{episode: wantedEp, series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", EpisodeID: str("e1")}}}, false},
		{"its season pack is downloading", &wantedQuerier{episode: wantedEp, series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", SeasonNumber: num(2)}}}, false},
		{"another episode is downloading", &wantedQuerier{episode: wantedEp, series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", EpisodeID: str("e9"), SeasonNumber: num(2)}}}, true},
		{"another season's pack is downloading", &wantedQuerier{episode: wantedEp, series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", SeasonNumber: num(1)}}}, true},
		{"another series is downloading", &wantedQuerier{episode: wantedEp, series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-2", EpisodeID: str("e1")}}}, true},
		{"grabs unreadable", &wantedQuerier{episode: wantedEp, series: monitored, grabsErr: errors.New("db locked")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := stillWanted(context.Background(), tc.q, target("e1", 2, 5))
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStillWanted_SeasonPack(t *testing.T) {
	str := func(s string) *string { return &s }
	num := func(n int64) *int64 { return &n }
	monitored := db.Series{ID: "series-1", Monitored: true}
	pack := autoSearchParams{SeriesID: "series-1", Season: 2, Source: "auto_search", Packs: packsOnly}

	for _, tc := range []struct {
		name string
		q    *wantedQuerier
		want bool
	}{
		{"nothing downloading", &wantedQuerier{series: monitored}, true},
		{"series unmonitored", &wantedQuerier{series: db.Series{ID: "series-1"}}, false},
		{"one of its episodes is downloading", &wantedQuerier{series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", EpisodeID: str("e9"), SeasonNumber: num(2)}}}, false},
		{"a pack of it is downloading", &wantedQuerier{series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", SeasonNumber: num(2)}}}, false},
		{"another season is downloading", &wantedQuerier{series: monitored,
			grabs: []db.GrabHistory{{SeriesID: "series-1", SeasonNumber: num(1)}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stillWanted(context.Background(), tc.q, pack); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSearchQueue_FallsBackToEpisodesWhenNoPackIsGrabbed(t *testing.T) {
	pack := func(season int) autoSearchParams {
		return autoSearchParams{SeriesID: "series-1", Season: season, Source: "auto_search", Packs: packsOnly}
	}
	rec := &queueRecorder{noMatch: map[string]bool{searchKey(pack(2)): true}}
	q, idle := newTestQueue(rec)

	q.add(context.Background(), []searchItem{
		{target: pack(1), fallback: []autoSearchParams{target("s1e1", 1, 1), target("s1e2", 1, 2)}},
		{target: pack(2), fallback: []autoSearchParams{target("s2e1", 2, 1), target("s2e2", 2, 2)}},
	})
	waitIdle(t, idle)

	var got []string
	for _, c := range rec.searched() {
		got = append(got, searchKey(c))
	}
	// Season 1's pack is grabbed, so its episodes are never searched.
	// Season 2 has no pack, so its episodes are.
	want := []string{"series-1/1/0", "series-1/2/0", "series-1/2/1", "series-1/2/2"}
	if len(got) != len(want) {
		t.Fatalf("searched %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("searched %v, want %v", got, want)
		}
	}
}

func TestPlanSeriesSearch(t *testing.T) {
	const today = "2026-12-04"
	ep := func(id string, season, number int, airDate string, monitored, hasFile bool) show.Episode {
		return show.Episode{ID: id, SeasonNumber: season, EpisodeNumber: number, AirDate: airDate, Monitored: monitored, HasFile: hasFile}
	}
	episodes := []show.Episode{
		// Season 2 comes first to check the plan is in season order.
		// It is still airing: its aired episodes are searched one by one.
		ep("s2e1", 2, 1, "2026-11-27", true, false),
		ep("s2e2", 2, 2, "2026-12-04", true, false),
		ep("s2e3", 2, 3, "2026-12-11", true, false),
		ep("s2e4", 2, 4, "", true, false),
		// Season 1 is wanted in full: one pack search, episodes as the fallback.
		ep("s1e1", 1, 1, "2025-01-01", true, false),
		ep("s1e2", 1, 2, "2025-01-08", true, false),
		// Season 3 is partly on disk and partly unmonitored.
		ep("s3e1", 3, 1, "2026-01-01", true, true),
		ep("s3e2", 3, 2, "2026-01-08", false, false),
		ep("s3e3", 3, 3, "2026-01-15", true, false),
		// Specials are never searched as a pack, even when all are wanted.
		ep("s0e1", 0, 1, "2025-06-01", true, false),
		ep("s0e2", 0, 2, "2025-06-02", true, false),
		// Season 4 is unmonitored, season 5 a single wanted episode.
		ep("s4e1", 4, 1, "2026-02-01", false, false),
		ep("s5e1", 5, 1, "2026-03-01", true, false),
	}

	plan := planSeriesSearch("series-1", episodes, today)

	type entry struct {
		key      string
		packs    packMode
		fallback int
	}
	var got []entry
	for _, it := range plan {
		got = append(got, entry{searchKey(it.target), it.target.Packs, len(it.fallback)})
	}
	want := []entry{
		{"series-1/0/1", packsNever, 0},
		{"series-1/0/2", packsNever, 0},
		{"series-1/1/0", packsOnly, 2},
		{"series-1/2/1", packsNever, 0},
		{"series-1/2/2", packsNever, 0},
		{"series-1/3/3", packsNever, 0},
		{"series-1/5/1", packsNever, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("plan = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("plan[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, it := range plan {
		if it.target.Source != "auto_search" {
			t.Errorf("%s: source = %q, want auto_search", searchKey(it.target), it.target.Source)
		}
		for _, f := range it.fallback {
			if f.Packs != packsNever || f.EpisodeID == "" {
				t.Errorf("fallback %+v, want a single-episode search", f)
			}
		}
	}
}

func TestSearchRequest_AllMissingPlansTheSeries(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)
	h := &searchRequestHandler{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		queue:  q,
		listEpisodes: func(_ context.Context, seriesID string) ([]show.Episode, error) {
			if seriesID != "series-1" {
				return nil, errors.New("not found")
			}
			return []show.Episode{
				{ID: "e1", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2020-01-01", Monitored: true},
				{ID: "e2", SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2020-01-08", Monitored: true},
			}, nil
		},
	}

	h.handle(context.Background(), events.Event{Type: events.TypeSearchRequested, ShowID: "gone", Data: map[string]any{"all_missing": true}})
	h.handle(context.Background(), events.Event{Type: events.TypeSearchRequested, ShowID: "series-1", Data: map[string]any{"all_missing": true}})
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 1 || calls[0].Season != 1 || calls[0].Episode != 0 || calls[0].Packs != packsOnly {
		t.Errorf("searched %+v, want one pack search for season 1", calls)
	}
}

func TestSearchRequest_AllMissingOfOneSeason(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)
	h := &searchRequestHandler{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		queue:  q,
		listEpisodes: func(context.Context, string) ([]show.Episode, error) {
			return []show.Episode{
				{ID: "s1e1", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2020-01-01", Monitored: true},
				{ID: "s1e2", SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2020-01-08", Monitored: true},
				{ID: "s2e1", SeasonNumber: 2, EpisodeNumber: 1, AirDate: "2021-01-01", Monitored: true},
				{ID: "s2e2", SeasonNumber: 2, EpisodeNumber: 2, AirDate: "2021-01-08", Monitored: true, HasFile: true},
			}, nil
		},
	}

	h.handle(context.Background(), events.Event{
		Type: events.TypeSearchRequested, ShowID: "series-1",
		Data: map[string]any{"all_missing": true, "season": 2},
	})
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 1 || calls[0].EpisodeID != "s2e1" || calls[0].Packs != packsNever {
		t.Errorf("searched %+v, want only S02E01, as a single episode", calls)
	}
}

func TestFilterPacks(t *testing.T) {
	results := make([]indexer.SearchResult, 2)
	results[0].Title = "Show.S01.1080p.WEB-DL.x264-GRP"
	results[1].Title = "Show.S01E02.1080p.WEB-DL.x264-GRP"
	titles := func(rs []indexer.SearchResult) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Title)
		}
		return out
	}
	if got := titles(filterPacks(results, packsAllowed)); len(got) != 2 {
		t.Errorf("packsAllowed kept %v, want both", got)
	}
	if got := titles(filterPacks(results, packsOnly)); len(got) != 1 || got[0] != results[0].Title {
		t.Errorf("packsOnly kept %v, want the season pack", got)
	}
	if got := titles(filterPacks(results, packsNever)); len(got) != 1 || got[0] != results[1].Title {
		t.Errorf("packsNever kept %v, want the single episode", got)
	}
}

// A season with an episode held after its file was removed is not wanted
// in full, so it is never searched as a pack (which would fetch the held
// episode again), and the held episode is not searched at all.
func TestPlanSeriesSearch_SkipsHeldEpisodes(t *testing.T) {
	held := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	episodes := []show.Episode{
		{ID: "e1", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2025-01-01", Monitored: true, HeldSince: &held},
		{ID: "e2", SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2025-01-08", Monitored: true},
		{ID: "e3", SeasonNumber: 1, EpisodeNumber: 3, AirDate: "2025-01-15", Monitored: true},
	}
	plan := planSeriesSearch("series-1", episodes, "2026-12-13")
	var keys []string
	for _, it := range plan {
		keys = append(keys, searchKey(it.target))
		if it.target.Packs != packsNever {
			t.Errorf("%s may take a pack", searchKey(it.target))
		}
	}
	if len(keys) != 2 || keys[0] != "series-1/1/2" || keys[1] != "series-1/1/3" {
		t.Fatalf("plan = %v; want E02 and E03 alone", keys)
	}
}
