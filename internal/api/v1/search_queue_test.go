package v1

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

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
	return episodeTarget("series-1", episodeID, int64(season), int64(episode))
}

func TestSearchQueue_SearchesInOrderOneAtATime(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)

	if got := q.add([]autoSearchParams{target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3)}); got != 3 {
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

	q.add([]autoSearchParams{target("e1", 1, 1), target("e2", 1, 2)})
	// e1 is being searched (held at the gate) and e2 is waiting: neither is taken again.
	if got := q.add([]autoSearchParams{target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3)}); got != 1 {
		t.Errorf("queued %d, want only the 1 new episode", got)
	}
	close(rec.gate)
	waitIdle(t, idle)
	if got := len(rec.searched()); got != 3 {
		t.Errorf("ran %d searches, want 3", got)
	}

	// Once searched, an episode can be queued again.
	if got := q.add([]autoSearchParams{target("e1", 1, 1)}); got != 1 {
		t.Errorf("queued %d after the queue drained, want 1", got)
	}
	waitIdle(t, idle)
}

func TestSearchQueue_SkipsEpisodesNoLongerWanted(t *testing.T) {
	rec := &queueRecorder{unwanted: map[string]bool{"e2": true}}
	q, idle := newTestQueue(rec)

	q.add([]autoSearchParams{target("e1", 1, 1), target("e2", 1, 2), target("e3", 1, 3)})
	waitIdle(t, idle)

	calls := rec.searched()
	if len(calls) != 2 || calls[0].EpisodeID != "e1" || calls[1].EpisodeID != "e3" {
		t.Errorf("searched %+v, want e1 and e3 (e2 is no longer wanted)", calls)
	}
}

func TestSearchQueue_AFailedSearchDoesNotStopTheQueue(t *testing.T) {
	rec := &queueRecorder{}
	q, idle := newTestQueue(rec)

	q.add([]autoSearchParams{target("bad", 1, 99), target("e1", 1, 1)})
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
	want := autoSearchParams{SeriesID: "series-1", EpisodeID: "e1", Season: 3, Episode: 7, Source: "auto_search"}
	if calls[0] != want {
		t.Errorf("first search = %+v, want %+v", calls[0], want)
	}
	if calls[1].EpisodeID != "e2" || calls[1].Episode != 8 {
		t.Errorf("second search = %+v, want S03E08", calls[1])
	}
}

// wantedQuerier answers the three queries episodeStillWanted makes.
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

func TestEpisodeStillWanted(t *testing.T) {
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
			got := episodeStillWanted(context.Background(), tc.q, target("e1", 2, 5))
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
