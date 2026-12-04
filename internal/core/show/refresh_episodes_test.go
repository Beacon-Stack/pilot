package show

import (
	"context"
	"errors"
	"testing"
	"time"

	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/metadata/tmdbtv"
)

// seasonsMeta is a MetadataProvider whose seasons and episodes a test can
// change between an Add and a refresh, the way TMDB changes under a
// series that is still airing.
type seasonsMeta struct {
	stubMeta
	seasons   map[int][]tmdbtv.EpisodeDetail
	failing   map[int]bool // seasons whose episode fetch fails
	seriesErr error
}

func (m *seasonsMeta) GetSeries(context.Context, int) (*tmdbtv.SeriesDetail, error) {
	if m.seriesErr != nil {
		return nil, m.seriesErr
	}
	d := &tmdbtv.SeriesDetail{ID: 42, Title: "Test Series", Year: 2024, Status: "continuing"}
	// Deliberately unordered: the refresh must not depend on TMDB's order.
	for n := range m.seasons {
		d.Seasons = append(d.Seasons, tmdbtv.SeasonSummary{SeasonNumber: n, EpisodeCount: len(m.seasons[n])})
	}
	return d, nil
}

func (m *seasonsMeta) GetAlternativeTitles(context.Context, int) ([]string, error) {
	return []string{}, nil
}

func (m *seasonsMeta) GetSeasonEpisodes(_ context.Context, _ int, season int) ([]tmdbtv.EpisodeDetail, error) {
	if m.failing[season] {
		return nil, errors.New("tmdb unavailable")
	}
	return m.seasons[season], nil
}

// episodes builds n episodes of a season, all aired on the same day.
func episodes(season, n int) []tmdbtv.EpisodeDetail {
	out := make([]tmdbtv.EpisodeDetail, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, tmdbtv.EpisodeDetail{SeasonNumber: season, EpisodeNumber: i, Title: "Episode", AirDate: "2024-01-01"})
	}
	return out
}

// addTestSeries adds the series meta describes to a fresh database.
func addTestSeries(t *testing.T, meta *seasonsMeta, anime AnimeLookup, monitorType string) (*Service, *db.Queries, Series) {
	t.Helper()
	q := openTestDB(t)
	libraryID, _ := seedLibraryWithProfile(t, q)
	svc := NewService(q, meta, anime, nil, discardLogger())
	series, err := svc.Add(context.Background(), AddRequest{
		TMDBID: 42, LibraryID: libraryID, Monitored: true, MonitorType: monitorType,
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	return svc, q, series
}

// storedEpisodes maps "season/episode" to the stored row.
func storedEpisodes(t *testing.T, q *db.Queries, seriesID string) map[[2]int]db.Episode {
	t.Helper()
	rows, err := q.ListEpisodesBySeriesID(context.Background(), seriesID)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[[2]int]db.Episode, len(rows))
	for _, r := range rows {
		out[[2]int{int(r.SeasonNumber), int(r.EpisodeNumber)}] = r
	}
	return out
}

func storedSeasons(t *testing.T, q *db.Queries, seriesID string) map[int]db.Season {
	t.Helper()
	rows, err := q.ListSeasonsBySeriesID(context.Background(), seriesID)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[int]db.Season, len(rows))
	for _, r := range rows {
		out[int(r.SeasonNumber)] = r
	}
	return out
}

func TestRefreshEpisodes_UpdatesStoredEpisodes(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{
		// Added before it aired: placeholder title, no overview or date.
		1: {{SeasonNumber: 1, EpisodeNumber: 1, Title: "Episode 1"}},
	}}
	svc, q, series := addTestSeries(t, meta, nil, "all")
	ctx := context.Background()

	stored := storedEpisodes(t, q, series.ID)[[2]int{1, 1}]
	if err := q.UpdateEpisodeHasFile(ctx, db.UpdateEpisodeHasFileParams{HasFile: true, ID: stored.ID}); err != nil {
		t.Fatal(err)
	}

	meta.seasons[1] = []tmdbtv.EpisodeDetail{
		{SeasonNumber: 1, EpisodeNumber: 1, Title: "The Engineer", Overview: "o1", AirDate: "2026-07-04", StillPath: "/s1.jpg", RuntimeMinutes: 52},
	}
	added, err := svc.RefreshEpisodes(ctx, series.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 0 {
		t.Errorf("added %d episodes, want 0", len(added))
	}
	got := storedEpisodes(t, q, series.ID)[[2]int{1, 1}]
	if got.ID != stored.ID || got.Title != "The Engineer" || got.Overview != "o1" ||
		got.AirDate == nil || *got.AirDate != "2026-07-04" || got.StillPath != "/s1.jpg" || got.RuntimeMinutes != 52 {
		t.Errorf("episode = %+v, want TMDB's title, overview, air date, still and runtime on the same row", got)
	}
	if !got.HasFile || !got.Monitored {
		t.Errorf("has_file=%v monitored=%v, want both kept as stored", got.HasFile, got.Monitored)
	}
}

func TestRefreshEpisodes_AddsEpisodesToAnExistingSeason(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 2), 2: episodes(2, 2)}}
	svc, q, series := addTestSeries(t, meta, nil, "all")
	ctx := context.Background()

	// Season 2 is switched off by the user; season 1 stays monitored.
	if err := svc.UpdateSeasonMonitored(ctx, storedSeasons(t, q, series.ID)[2].ID, false); err != nil {
		t.Fatal(err)
	}

	meta.seasons[1] = episodes(1, 3)
	meta.seasons[2] = episodes(2, 3)
	added, err := svc.RefreshEpisodes(ctx, series.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 {
		t.Fatalf("added %d episodes, want 2", len(added))
	}
	got := storedEpisodes(t, q, series.ID)
	if len(got) != 6 {
		t.Fatalf("stored %d episodes, want 6", len(got))
	}
	if ep := got[[2]int{1, 3}]; !ep.Monitored || ep.HasFile || ep.SeasonID != storedSeasons(t, q, series.ID)[1].ID {
		t.Errorf("S01E03 = %+v, want monitored like its season, without a file, in season 1's row", ep)
	}
	if ep := got[[2]int{2, 3}]; ep.Monitored {
		t.Error("S02E03 is monitored, want unmonitored like its season")
	}

	// A second refresh with nothing new on TMDB adds nothing.
	added, err = svc.RefreshEpisodes(ctx, series.ID)
	if err != nil || len(added) != 0 {
		t.Errorf("second refresh added %d episodes (err %v), want 0", len(added), err)
	}
}

func TestRefreshEpisodes_NewSeasonFollowsTheSeriesSetting(t *testing.T) {
	for _, tc := range []struct {
		monitorType string
		want        bool
	}{
		{"all", true},
		{"future", true},
		{"first_season", false},
		{"none", false},
	} {
		t.Run(tc.monitorType, func(t *testing.T) {
			meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 2)}}
			svc, q, series := addTestSeries(t, meta, nil, tc.monitorType)
			if series.MonitorNewSeasons != tc.want {
				t.Fatalf("monitor_new_seasons = %v after add, want %v", series.MonitorNewSeasons, tc.want)
			}

			meta.seasons[2] = episodes(2, 2)
			meta.seasons[0] = episodes(0, 1)
			added, err := svc.RefreshEpisodes(context.Background(), series.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(added) != 3 {
				t.Fatalf("added %d episodes, want 3", len(added))
			}
			seasons := storedSeasons(t, q, series.ID)
			eps := storedEpisodes(t, q, series.ID)
			if seasons[2].Monitored != tc.want || eps[[2]int{2, 1}].Monitored != tc.want || eps[[2]int{2, 2}].Monitored != tc.want {
				t.Errorf("season 2 monitored=%v, episodes %v/%v, want all %v",
					seasons[2].Monitored, eps[[2]int{2, 1}].Monitored, eps[[2]int{2, 2}].Monitored, tc.want)
			}
			if s0, ok := seasons[0]; !ok || s0.Monitored || eps[[2]int{0, 1}].Monitored {
				t.Errorf("specials: created=%v, season monitored=%v, episode monitored=%v, want created and unmonitored",
					ok, s0.Monitored, eps[[2]int{0, 1}].Monitored)
			}
		})
	}
}

func TestRefreshEpisodes_SettingCanBeChangedAfterAdd(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 1)}}
	svc, q, series := addTestSeries(t, meta, nil, "all")
	ctx := context.Background()

	off := false
	updated, err := svc.Update(ctx, series.ID, UpdateRequest{Monitored: true, MonitorNewSeasons: &off})
	if err != nil {
		t.Fatal(err)
	}
	if updated.MonitorNewSeasons {
		t.Fatal("monitor_new_seasons still on after update")
	}
	// An update that doesn't mention the setting leaves it alone.
	if updated, err = svc.Update(ctx, series.ID, UpdateRequest{Monitored: true}); err != nil || updated.MonitorNewSeasons {
		t.Fatalf("monitor_new_seasons = %v (err %v) after an update without it, want still off", updated.MonitorNewSeasons, err)
	}

	meta.seasons[2] = episodes(2, 1)
	if _, err := svc.RefreshEpisodes(ctx, series.ID); err != nil {
		t.Fatal(err)
	}
	if storedSeasons(t, q, series.ID)[2].Monitored {
		t.Error("season 2 is monitored, want unmonitored")
	}
}

func TestRefreshEpisodes_AnimeEpisodesGetAbsoluteNumbers(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 2)}}
	svc, q, series := addTestSeries(t, meta, fakeAnimeLookup{hits: map[int]bool{42: true}}, "all")
	if series.SeriesType != "anime" {
		t.Fatalf("series type = %q, want anime", series.SeriesType)
	}

	meta.seasons[1] = episodes(1, 3)
	meta.seasons[2] = episodes(2, 1)
	if _, err := svc.RefreshEpisodes(context.Background(), series.ID); err != nil {
		t.Fatal(err)
	}
	eps := storedEpisodes(t, q, series.ID)
	for key, want := range map[[2]int]int64{{1, 3}: 3, {2, 1}: 4} {
		if got := eps[key].AbsoluteNumber; got == nil || *got != want {
			t.Errorf("S%02dE%02d absolute number = %v, want %d", key[0], key[1], got, want)
		}
	}
}

func TestRefreshEpisodes_FailedSeasonFetchIsLeftForNextTime(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 1)}}
	svc, q, series := addTestSeries(t, meta, nil, "all")
	ctx := context.Background()

	meta.seasons[1] = episodes(1, 2)
	meta.seasons[2] = episodes(2, 2)
	meta.failing = map[int]bool{2: true}
	added, err := svc.RefreshEpisodes(ctx, series.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].SeasonNumber != 1 || added[0].EpisodeNumber != 2 {
		t.Errorf("added %+v, want only S01E02", added)
	}
	if _, ok := storedSeasons(t, q, series.ID)[2]; ok {
		t.Error("season 2 was created although its episodes could not be fetched")
	}

	meta.failing = nil
	added, err = svc.RefreshEpisodes(ctx, series.ID)
	if err != nil || len(added) != 2 {
		t.Errorf("retry added %d episodes (err %v), want season 2's 2", len(added), err)
	}
}

func TestRefreshEpisodes_Errors(t *testing.T) {
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 1)}}
	svc, q, series := addTestSeries(t, meta, nil, "all")
	ctx := context.Background()

	if _, err := svc.RefreshEpisodes(ctx, "no-such-series"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown series: err = %v, want ErrNotFound", err)
	}
	if _, err := NewService(q, nil, nil, nil, discardLogger()).RefreshEpisodes(ctx, series.ID); !errors.Is(err, ErrMetadataNotConfigured) {
		t.Errorf("no metadata provider: err = %v, want ErrMetadataNotConfigured", err)
	}
	meta.seriesErr = errors.New("tmdb unavailable")
	if _, err := svc.RefreshEpisodes(ctx, series.ID); err == nil {
		t.Error("TMDB series fetch failed: err = nil, want an error")
	}
	if got := len(storedEpisodes(t, q, series.ID)); got != 1 {
		t.Errorf("stored %d episodes after failed refreshes, want the original 1", got)
	}
}

func TestRecentlyAired(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	eps := []Episode{
		{ID: "today", AirDate: "2026-12-04", Monitored: true},
		{ID: "tomorrow", AirDate: "2026-12-05", Monitored: true},
		{ID: "two-weeks", AirDate: "2026-11-21", Monitored: true},
		{ID: "too-old", AirDate: "2026-11-19", Monitored: true},
		{ID: "next-week", AirDate: "2026-12-11", Monitored: true},
		{ID: "unmonitored", AirDate: "2026-12-04", Monitored: false},
		{ID: "no-date", Monitored: true},
		{ID: "bad-date", AirDate: "soon", Monitored: true},
	}
	var got []string
	for _, ep := range recentlyAired(eps, now) {
		got = append(got, ep.ID)
	}
	want := []string{"today", "tomorrow", "two-weeks"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// searchRequests collects the TypeSearchRequested events a bus publishes.
func searchRequests(bus *events.Bus) chan events.Event {
	ch := make(chan events.Event, 8)
	bus.Subscribe(func(_ context.Context, e events.Event) {
		if e.Type == events.TypeSearchRequested {
			ch <- e
		}
	})
	return ch
}

func TestRefreshEpisodes_RequestsASearchForRecentlyAiredEpisodes(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 1)}}
	q := openTestDB(t)
	libraryID, _ := seedLibraryWithProfile(t, q)
	bus := events.New(discardLogger())
	requests := searchRequests(bus)
	svc := NewService(q, meta, nil, bus, discardLogger())
	ctx := context.Background()
	series, err := svc.Add(ctx, AddRequest{TMDBID: 42, LibraryID: libraryID, Monitored: true, MonitorType: "all"})
	if err != nil {
		t.Fatal(err)
	}

	// TMDB now has an old episode, one that aired today and one for next year.
	meta.seasons[1] = []tmdbtv.EpisodeDetail{
		{SeasonNumber: 1, EpisodeNumber: 1, Title: "Episode", AirDate: "2024-01-01"},
		{SeasonNumber: 1, EpisodeNumber: 2, Title: "Old", AirDate: "2024-01-08"},
		{SeasonNumber: 1, EpisodeNumber: 3, Title: "Fresh", AirDate: today},
		{SeasonNumber: 1, EpisodeNumber: 4, Title: "Upcoming", AirDate: "2099-01-01"},
	}
	if _, err := svc.RefreshEpisodes(ctx, series.ID); err != nil {
		t.Fatal(err)
	}
	fresh := storedEpisodes(t, q, series.ID)[[2]int{1, 3}]

	select {
	case e := <-requests:
		ids, _ := e.Data["episode_ids"].([]string)
		if e.ShowID != series.ID || len(ids) != 1 || ids[0] != fresh.ID {
			t.Errorf("request = series %q episodes %v, want series %q and only S01E03 (%s)", e.ShowID, ids, series.ID, fresh.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no search was requested for the episode that aired today")
	}
}

func TestRefreshEpisodes_RequestsNoSearchWhenNothingIsWanted(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	fresh := tmdbtv.EpisodeDetail{SeasonNumber: 1, EpisodeNumber: 2, Title: "Fresh", AirDate: today}

	for name, prepare := range map[string]func(t *testing.T, svc *Service, q *db.Queries, series Series){
		"series unmonitored": func(t *testing.T, svc *Service, _ *db.Queries, series Series) {
			if _, err := svc.Update(context.Background(), series.ID, UpdateRequest{Monitored: false}); err != nil {
				t.Fatal(err)
			}
		},
		"season unmonitored": func(t *testing.T, svc *Service, q *db.Queries, series Series) {
			if err := svc.UpdateSeasonMonitored(context.Background(), storedSeasons(t, q, series.ID)[1].ID, false); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 1)}}
			q := openTestDB(t)
			libraryID, _ := seedLibraryWithProfile(t, q)
			bus := events.New(discardLogger())
			requests := searchRequests(bus)
			svc := NewService(q, meta, nil, bus, discardLogger())
			ctx := context.Background()
			series, err := svc.Add(ctx, AddRequest{TMDBID: 42, LibraryID: libraryID, Monitored: true, MonitorType: "all"})
			if err != nil {
				t.Fatal(err)
			}
			prepare(t, svc, q, series)

			meta.seasons[1] = append(episodes(1, 1), fresh)
			added, err := svc.RefreshEpisodes(ctx, series.ID)
			if err != nil || len(added) != 1 {
				t.Fatalf("added %d episodes (err %v), want 1", len(added), err)
			}
			select {
			case e := <-requests:
				t.Errorf("a search was requested: %+v", e)
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

func TestAdd_SearchForMissingRequestsASeriesSearch(t *testing.T) {
	for _, tc := range []struct {
		name             string
		monitored        bool
		searchForMissing bool
		want             bool
	}{
		{"monitored, search asked for", true, true, true},
		{"search not asked for", true, false, false},
		{"added unmonitored", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{1: episodes(1, 2)}}
			q := openTestDB(t)
			libraryID, _ := seedLibraryWithProfile(t, q)
			bus := events.New(discardLogger())
			requests := searchRequests(bus)
			svc := NewService(q, meta, nil, bus, discardLogger())

			series, err := svc.Add(context.Background(), AddRequest{
				TMDBID: 42, LibraryID: libraryID, Monitored: tc.monitored, MonitorType: "all",
				SearchForMissing: tc.searchForMissing,
			})
			if err != nil {
				t.Fatal(err)
			}

			select {
			case e := <-requests:
				if !tc.want {
					t.Fatalf("a search was requested: %+v", e)
				}
				if all, _ := e.Data["all_missing"].(bool); e.ShowID != series.ID || !all {
					t.Errorf("request = %+v, want all missing episodes of series %s", e, series.ID)
				}
			case <-time.After(200 * time.Millisecond):
				if tc.want {
					t.Fatal("no search was requested")
				}
			}
		})
	}
}

func TestSearchMissing(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	meta := &seasonsMeta{seasons: map[int][]tmdbtv.EpisodeDetail{
		1: episodes(1, 3),
		2: {
			{SeasonNumber: 2, EpisodeNumber: 1, Title: "Aired", AirDate: today},
			{SeasonNumber: 2, EpisodeNumber: 2, Title: "Upcoming", AirDate: "2099-01-01"},
		},
	}}
	q := openTestDB(t)
	libraryID, _ := seedLibraryWithProfile(t, q)
	bus := events.New(discardLogger())
	requests := searchRequests(bus)
	svc := NewService(q, meta, nil, bus, discardLogger())
	ctx := context.Background()
	series, err := svc.Add(ctx, AddRequest{TMDBID: 42, LibraryID: libraryID, Monitored: true, MonitorType: "all"})
	if err != nil {
		t.Fatal(err)
	}
	// S01E01 is on disk and S01E02 is unmonitored: only S01E03 is wanted in season 1.
	eps := storedEpisodes(t, q, series.ID)
	if err := q.UpdateEpisodeHasFile(ctx, db.UpdateEpisodeHasFileParams{HasFile: true, ID: eps[[2]int{1, 1}].ID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateEpisodeMonitored(ctx, eps[[2]int{1, 2}].ID, false); err != nil {
		t.Fatal(err)
	}

	expect := func(t *testing.T, wantSeason any) {
		t.Helper()
		select {
		case e := <-requests:
			all, _ := e.Data["all_missing"].(bool)
			if e.ShowID != series.ID || !all || e.Data["season"] != wantSeason {
				t.Errorf("request = %+v, want all missing of series %s, season %v", e, series.ID, wantSeason)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no search was requested")
		}
	}
	expectNone := func(t *testing.T) {
		t.Helper()
		select {
		case e := <-requests:
			t.Errorf("a search was requested: %+v", e)
		case <-time.After(200 * time.Millisecond):
		}
	}

	t.Run("whole series", func(t *testing.T) {
		got, err := svc.SearchMissing(ctx, series.ID, nil)
		if err != nil || got != 2 {
			t.Fatalf("got %d (err %v), want 2: S01E03 and S02E01", got, err)
		}
		expect(t, nil)
	})
	t.Run("one season", func(t *testing.T) {
		season := 2
		got, err := svc.SearchMissing(ctx, series.ID, &season)
		if err != nil || got != 1 {
			t.Fatalf("got %d (err %v), want 1: S02E01", got, err)
		}
		expect(t, 2)
	})
	t.Run("season with nothing wanted", func(t *testing.T) {
		season := 7
		got, err := svc.SearchMissing(ctx, series.ID, &season)
		if err != nil || got != 0 {
			t.Fatalf("got %d (err %v), want 0", got, err)
		}
		expectNone(t)
	})
	t.Run("unknown series", func(t *testing.T) {
		if _, err := svc.SearchMissing(ctx, "no-such-series", nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})
	t.Run("unmonitored series", func(t *testing.T) {
		if _, err := svc.Update(ctx, series.ID, UpdateRequest{Monitored: false}); err != nil {
			t.Fatal(err)
		}
		got, err := svc.SearchMissing(ctx, series.ID, nil)
		if err != nil || got != 0 {
			t.Fatalf("got %d (err %v), want 0", got, err)
		}
		expectNone(t)
	})
}
