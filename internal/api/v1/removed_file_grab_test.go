package v1

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/removal"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// regrabFake records which way a removed file was downloaded again.
type regrabFake struct {
	file     removal.RemovedFile
	results  []indexer.SearchResult
	findErr  error
	asked    int // release searches
	grabbed  []grabReleaseBody
	searched []autoSearchParams
}

func (f *regrabFake) deps() regrabDeps {
	return regrabDeps{
		removed: func(context.Context, string) (removal.RemovedFile, error) { return f.file, nil },
		releases: func(context.Context, string, int, int) ([]indexer.SearchResult, error) {
			f.asked++
			return f.results, f.findErr
		},
		grab: func(_ context.Context, _ string, b grabReleaseBody) (string, error) {
			f.grabbed = append(f.grabbed, b)
			return b.Title, nil
		},
		search: func(_ context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
			f.searched = append(f.searched, p)
			return &autoSearchResultBody{Result: "grabbed", ReleaseTitle: "Show.S01E02.Best.Other"}, nil
		},
	}
}

func listed(guid, title string) indexer.SearchResult {
	return indexer.SearchResult{Release: plugin.Release{GUID: guid, Title: title, Protocol: plugin.ProtocolTorrent, DownloadURL: "magnet:?" + guid}, IndexerID: "idx"}
}

func removedEpisode(rel removal.Release) removal.RemovedFile {
	return removal.RemovedFile{SeriesID: "s1", EpisodeID: "e2", SeasonNumber: 1, EpisodeNumber: 2, Release: rel}
}

func TestRegrab_SameReleaseByGUID(t *testing.T) {
	f := &regrabFake{
		file:    removedEpisode(removal.Release{GUID: "g2", Title: "Show.S01E02.1080p.WEB", Protocol: "torrent"}),
		results: []indexer.SearchResult{listed("g1", "Other"), listed("g2", "Show.S01E02.1080p.WEB")},
	}
	got, err := regrab(context.Background(), f.deps(), "rf")
	if err != nil {
		t.Fatal(err)
	}
	if !got.SameRelease || got.ReleaseTitle != "Show.S01E02.1080p.WEB" || len(f.searched) != 0 {
		t.Errorf("result = %+v, searched %d; want the same release grabbed", got, len(f.searched))
	}
	if len(f.grabbed) != 1 || f.grabbed[0].GUID != "g2" || f.grabbed[0].DownloadURL != "magnet:?g2" ||
		f.grabbed[0].IndexerID != "idx" || f.grabbed[0].EpisodeID != "e2" || f.grabbed[0].SeasonNumber != 1 {
		t.Errorf("grabbed %+v; want g2 for episode e2", f.grabbed)
	}
}

// A file from a season pack, or a release of several episodes, is never
// downloaded again by grabbing that release: it would bring back the
// other episodes and replace the files they have now. This episode is
// searched for alone, never as a pack, as a person's search.
func TestRegrab_PackIsNeverGrabbedAgainForOneEpisode(t *testing.T) {
	for name, rel := range map[string]removal.Release{
		"a season pack":        {GUID: "pack", Title: "Show.S01.1080p.WEB", SeasonPack: true},
		"a multi-episode file": {GUID: "multi", Title: "Show.S01E02E03.1080p.WEB"},
		"a pack by its title":  {GUID: "pack2", Title: "Show.Season.1.1080p.WEB", SeasonPack: true},
	} {
		f := &regrabFake{file: removedEpisode(rel), results: []indexer.SearchResult{listed(rel.GUID, rel.Title)}}
		got, err := regrab(context.Background(), f.deps(), "rf")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.grabbed) != 0 || f.asked != 0 || got.SameRelease {
			t.Errorf("%s: grabbed %+v; the release must not be grabbed again", name, f.grabbed)
		}
		if len(f.searched) != 1 {
			t.Fatalf("%s: searched %d times; want once", name, len(f.searched))
		}
		p := f.searched[0]
		if p.Packs != packsNever || p.EpisodeID != "e2" || p.Season != 1 || p.Episode != 2 || !p.Asked {
			t.Errorf("%s: search = %+v; want E02 alone, no packs, asked by a person", name, p)
		}
		if !strings.Contains(got.Reason, "other episodes") {
			t.Errorf("%s: reason = %q; want it to say why", name, got.Reason)
		}
	}
}

func TestRegrab_SearchesWhenTheReleaseIsGoneOrUnknown(t *testing.T) {
	for name, f := range map[string]*regrabFake{
		"no longer listed": {
			file:    removedEpisode(removal.Release{GUID: "g9", Title: "Show.S01E02.720p"}),
			results: []indexer.SearchResult{listed("g1", "Other")},
		},
		"indexers failed": {
			file:    removedEpisode(removal.Release{GUID: "g9", Title: "Show.S01E02.720p"}),
			findErr: errors.New("all indexers failed"),
		},
		"release unknown": {file: removedEpisode(removal.Release{})},
	} {
		got, err := regrab(context.Background(), f.deps(), "rf")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.SameRelease || len(f.searched) != 1 || len(f.grabbed) != 0 || got.ReleaseTitle != "Show.S01E02.Best.Other" || !strings.Contains(got.Reason, "searched") {
			t.Errorf("%s: result = %+v, searched %d, grabbed %d; want a search", name, got, len(f.searched), len(f.grabbed))
		}
		if p := f.searched[0]; p.Packs != packsNever || !p.Asked {
			t.Errorf("%s: search = %+v; want one episode, asked by a person", name, p)
		}
	}
}

func TestRegrab_EpisodeGone(t *testing.T) {
	f := &regrabFake{file: removal.RemovedFile{Release: removal.Release{GUID: "g"}}}
	if _, err := regrab(context.Background(), f.deps(), "rf"); err == nil || !strings.Contains(err.Error(), "no longer in Pilot") {
		t.Fatalf("err = %v; want the episode to be gone", err)
	}
	if len(f.searched) != 0 || len(f.grabbed) != 0 {
		t.Error("something was grabbed for an episode that is gone")
	}
}
