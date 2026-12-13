package v1

// Regression tests for episode holds: an episode whose last file was
// removed through a removal request must not be fetched again by any
// automatic search. Every automatic path that ends in a grab goes through
// runAutoSearchAndGrab, so the guard there covers them all; a search a
// person asked for ends the hold instead.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/show"
	dbpkg "github.com/beacon-stack/pilot/internal/db"
	db "github.com/beacon-stack/pilot/internal/db/generated"
)

type holdFixture struct {
	t    *testing.T
	q    db.Querier
	exec func(string, ...any)
	show *show.Service
}

func newHoldFixture(t *testing.T) *holdFixture {
	t.Helper()
	d, err := dbpkg.Open(config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "pilot.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := dbpkg.Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	f := &holdFixture{t: t, q: db.New(d.SQL)}
	f.exec = func(query string, args ...any) {
		t.Helper()
		if _, err := d.SQL.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	const now = "2026-01-01T00:00:00Z"
	f.exec(`INSERT INTO quality_profiles (id, name, created_at, updated_at) VALUES ('qp', 'Any', ?, ?)`, now, now)
	f.exec(`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, created_at, updated_at) VALUES ('lib', 'TV', '/tv', 'qp', ?, ?)`, now, now)
	f.exec(`INSERT INTO series (id, tmdb_id, title, sort_title, year, library_id, quality_profile_id, added_at, updated_at)
	        VALUES ('s1', 1, 'Show', 'show', 2022, 'lib', 'qp', ?, ?)`, now, now)
	f.exec(`INSERT INTO seasons (id, series_id, season_number) VALUES ('season1', 's1', 1)`)
	for _, ep := range []struct {
		id string
		n  int
	}{{"e1", 1}, {"e2", 2}} {
		f.exec(`INSERT INTO episodes (id, series_id, season_id, season_number, episode_number, title, air_date, monitored)
		        VALUES (?, 's1', 'season1', 1, ?, 'Episode', '2025-01-01', TRUE)`, ep.id, ep.n)
	}
	f.exec(`UPDATE episodes SET held_since = ? WHERE id = 'e1'`, "2026-12-13T00:00:00Z")
	f.show = show.NewService(f.q, nil, nil, nil, nil)
	return f
}

func (f *holdFixture) held(id string) bool {
	f.t.Helper()
	ep, err := f.show.GetEpisode(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ep.HeldSince != nil
}

// runAutoSearchAndGrab skips a held episode before it looks at a single
// indexer: the deps here have none, so reaching the search would panic.
// RSS sync has its own guard (rss_select_test.go); everything else that
// grabs automatically (wanted search-all, search on add and on monitor,
// newly aired episodes, stalled-download replacement, Haul's re-search)
// comes through here.
func TestAutoSearch_SkipsHeldEpisodes(t *testing.T) {
	f := newHoldFixture(t)
	deps := autoSearchDeps{ShowSvc: f.show}
	for name, p := range map[string]autoSearchParams{
		"by episode id":                {SeriesID: "s1", Season: 1, Episode: 1, EpisodeID: "e1"},
		"by episode number":            {SeriesID: "s1", Season: 1, Episode: 1},
		"a season pack of its season":  {SeriesID: "s1", Season: 1, Packs: packsOnly},
		"a stalled download retry":     {SeriesID: "s1", Season: 1, Episode: 1, EpisodeID: "e1", Source: "auto_search"},
		"Haul's re-search of the grab": {SeriesID: "s1", Season: 1, Episode: 1, EpisodeID: "e1", Source: "manual_research"},
	} {
		res, err := runAutoSearchAndGrab(context.Background(), deps, p)
		if err != nil || res == nil || res.Result != "skipped" || res.Reason == "" {
			t.Errorf("%s: %+v, %v; want skipped with a reason", name, res, err)
		}
	}
	if !f.held("e1") {
		t.Fatal("an automatic search ended the hold")
	}
}

// A search a person asked for ends the holds it covers, and only those.
func TestAutoSearch_AskedEndsHolds(t *testing.T) {
	ctx := context.Background()
	f := newHoldFixture(t)
	if skip, err := checkHolds(ctx, f.show, autoSearchParams{SeriesID: "s1", Season: 1, Episode: 2, EpisodeID: "e2", Asked: true}); skip != nil || err != nil {
		t.Fatalf("asked search for E02 = %+v, %v", skip, err)
	}
	if !f.held("e1") {
		t.Fatal("a search for E02 ended E01's hold")
	}
	if skip, err := checkHolds(ctx, f.show, autoSearchParams{SeriesID: "s1", Season: 1, Episode: 1, Asked: true}); skip != nil || err != nil || f.held("e1") {
		t.Fatalf("asked search for S01E01 = %+v, %v; held after = %v", skip, err, f.held("e1"))
	}

	f.exec(`UPDATE episodes SET held_since = '2026-12-13T00:00:00Z'`)
	if skip, err := checkHolds(ctx, f.show, autoSearchParams{SeriesID: "s1", Season: 1, Asked: true}); skip != nil || err != nil {
		t.Fatalf("asked season search = %+v, %v", skip, err)
	}
	if f.held("e1") || f.held("e2") {
		t.Fatal("a season search a person asked for left holds in the season")
	}
	// Without holds, an automatic season search goes ahead.
	if skip, err := checkHolds(ctx, f.show, autoSearchParams{SeriesID: "s1", Season: 1, Packs: packsOnly}); skip != nil || err != nil {
		t.Fatalf("season search with nothing held = %+v, %v", skip, err)
	}
}

// A release a person grabs from a search ends the holds it covers: its
// episode, the episodes its title names, or its whole season for a pack.
func TestGrab_EndsHoldsItCovers(t *testing.T) {
	ctx := context.Background()
	f := newHoldFixture(t)
	endGrabbedHolds(ctx, f.show, "s1", grabReleaseBody{Title: "Show.S01E02.1080p.WEB", SeasonNumber: 1})
	if !f.held("e1") {
		t.Fatal("grabbing E02 ended E01's hold")
	}
	endGrabbedHolds(ctx, f.show, "s1", grabReleaseBody{Title: "Show.S01E01.1080p.WEB", SeasonNumber: 1})
	if f.held("e1") {
		t.Fatal("grabbing S01E01 by its title left it held")
	}
	f.exec(`UPDATE episodes SET held_since = '2026-12-13T00:00:00Z'`)
	endGrabbedHolds(ctx, f.show, "s1", grabReleaseBody{Title: "Show.S01.1080p.WEB", SeasonNumber: 1})
	if f.held("e1") || f.held("e2") {
		t.Fatal("grabbing a season pack left holds in its season")
	}
	f.exec(`UPDATE episodes SET held_since = '2026-12-13T00:00:00Z'`)
	endGrabbedHolds(ctx, f.show, "s1", grabReleaseBody{Title: "anything", EpisodeID: "e2"})
	if !f.held("e1") || f.held("e2") {
		t.Fatal("a grab for E02 by id ended the wrong hold")
	}
}

// Wanted > Search all missing skips held episodes.
func TestMissingTargets_SkipsHeldEpisodes(t *testing.T) {
	f := newHoldFixture(t)
	targets, err := missingTargets(context.Background(), f.q)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].EpisodeID != "e2" {
		t.Fatalf("targets = %+v; want only e2", targets)
	}
}
