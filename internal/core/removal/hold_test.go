package removal

import (
	"context"
	"path/filepath"
	"testing"
)

func (e *env) held() bool {
	e.t.Helper()
	return e.episodeNow().HeldSince != nil
}

// Removing the episode's last file holds it, keeping it monitored;
// removing one of its two files holds nothing, and the episode keeps
// "has file". Restoring ends the hold.
func TestApprove_HoldsTheEpisodeOnlyWhenItsLastFileGoes(t *testing.T) {
	e := newEnv(t)
	a := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "a.mkv"), "12345")
	b := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "b.mkv"), "12345")

	e.removeOne(a)
	if e.held() {
		t.Fatal("episode held after one of its two files was removed")
	}
	if !e.episodeNow().HasFile {
		t.Fatal("episode lost \"has file\" although its other file is still there")
	}
	rf := e.removeOne(b)
	if !e.held() {
		t.Fatal("episode not held after its last file was removed")
	}
	ep := e.episodeNow()
	if !ep.Monitored || ep.HasFile {
		t.Errorf("monitored %v has_file %v; a hold must not unmonitor, and the episode has no file", ep.Monitored, ep.HasFile)
	}
	if ep.Wanted("2026-12-13") {
		t.Error("a held episode counts as wanted")
	}

	// Restoring the file is a person asking for the episode: the hold ends.
	if _, err := e.restore(rf.ID); err != nil {
		t.Fatal(err)
	}
	if e.held() {
		t.Error("episode still held after its file was restored")
	}
}

// EndHold, the episode page's way to end it, and EndSeasonHolds, for a
// season a person asked for.
func TestHold_EndHold(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.removeOne(e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345"))
	ep, err := e.shows.EndHold(ctx, e.episode)
	if err != nil || ep.HeldSince != nil || e.held() {
		t.Fatalf("EndHold = %+v, %v; held after = %v", ep.HeldSince, err, e.held())
	}
	if _, err := e.shows.EndHold(ctx, "no-such-episode"); err == nil {
		t.Error("EndHold of an unknown episode: no error")
	}

	e.removeOne(e.writeTracked(filepath.Join(e.lib, "b.mkv"), "12345"))
	if n, _ := e.shows.HeldInSeason(ctx, "series-1", 1); n != 1 {
		t.Fatalf("held in season = %d; want 1", n)
	}
	if err := e.shows.EndSeasonHolds(ctx, "series-1", 1); err != nil || e.held() {
		t.Fatalf("EndSeasonHolds: %v; held after = %v", err, e.held())
	}
}
