package v1

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/ratelimit"
	"github.com/beacon-stack/pilot/internal/registry"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

const (
	deadHash = "e153b91ee97f0908aee5fd6b9ac1b77340543365"
	liveHash = "a253b91ee97f0908aee5fd6b9ac1b77340543399"
)

func strPtr(s string) *string { return &s }

// stalled is a grab of S01E02 that stalled.
func stalled() db.GrabHistory {
	season := int64(1)
	return db.GrabHistory{
		ID: "old", SeriesID: "s1", EpisodeID: strPtr("e2"), SeasonNumber: &season,
		ReleaseGuid: "guid-dead", ReleaseTitle: "Show.S01E02.1080p.WEB-DEAD", Protocol: "torrent",
		DownloadClientID: strPtr("client"), ClientItemID: strPtr(deadHash), InfoHash: strPtr(deadHash),
	}
}

// replaceFake records the steps of a swap in order.
type replaceFake struct {
	steps    []string
	searched autoSearchParams
	active   []db.GrabHistory
	answer   *autoSearchResultBody
	err      error
	blocked  blocklist.StallEntry
}

func (f *replaceFake) deps() replaceDeps {
	step := func(s string) { f.steps = append(f.steps, s) }
	return replaceDeps{
		activeGrabs: func(context.Context) ([]db.GrabHistory, error) { return f.active, nil },
		lookupEpisode: func(_ context.Context, id string) (int, int, error) {
			if id != "e2" {
				return 0, 0, errors.New("not found")
			}
			return 1, 2, nil
		},
		search: func(_ context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
			step("search")
			f.searched = p
			return f.answer, f.err
		},
		block:      func(_ context.Context, e blocklist.StallEntry) error { step("block"); f.blocked = e; return nil },
		remove:     func(context.Context, string, string) error { step("remove"); return nil },
		markFailed: func(context.Context, string) error { step("close"); return nil },
		logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestReplaceGrab_RemovesTheOldOnlyAfterTheNewIsDownloading(t *testing.T) {
	f := &replaceFake{answer: &autoSearchResultBody{Result: "grabbed", ReleaseTitle: "new"}}
	res, err := replaceGrab(context.Background(), f.deps(), stalled(), "manual_research")
	if err != nil || res.Result != "grabbed" {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if want := []string{"search", "block", "close", "remove"}; !reflect.DeepEqual(f.steps, want) {
		t.Errorf("steps = %v; want %v", f.steps, want)
	}
	if f.blocked.InfoHash != deadHash {
		t.Errorf("blocklisted without its info hash: %+v", f.blocked)
	}
}

func TestReplaceGrab_NothingFoundChangesNothing(t *testing.T) {
	for name, f := range map[string]*replaceFake{
		"no match": {answer: &autoSearchResultBody{Result: "no_match"}},
		"held":     {answer: &autoSearchResultBody{Result: "skipped"}},
		"error":    {err: errors.New("indexers down")},
	} {
		_, _ = replaceGrab(context.Background(), f.deps(), stalled(), "manual_research")
		if !reflect.DeepEqual(f.steps, []string{"search"}) {
			t.Errorf("%s: steps = %v; want only the search", name, f.steps)
		}
	}
}

// The stall watcher may already have replaced it, leaving the torrent.
func TestReplaceGrab_AlreadyReplaced(t *testing.T) {
	newer := stalled()
	newer.ID, newer.ReleaseTitle = "new", "Show.S01E02.1080p.WEB-LIVE"
	f := &replaceFake{active: []db.GrabHistory{newer}}
	res, err := replaceGrab(context.Background(), f.deps(), stalled(), "manual_research")
	if err != nil || res.Result != "skipped" || len(f.steps) != 0 {
		t.Fatalf("res = %+v, %v, steps %v; want skipped with nothing done", res, err, f.steps)
	}
}

func TestReplacementSearch_LooksForTheSameThing(t *testing.T) {
	season := int64(2)
	pack := db.GrabHistory{SeriesID: "s1", SeasonNumber: &season, ReleaseTitle: "Show.S02.1080p.WEB-DL-GRP"}
	packForEpisode := stalled()
	packForEpisode.ReleaseTitle = "Show.S01.1080p.WEB-DL-GRP"
	noID := db.GrabHistory{SeriesID: "s1", ReleaseTitle: "Show.S03E04.1080p.WEB-GRP"}
	special := db.GrabHistory{SeriesID: "s1", ReleaseTitle: "Show.S00E01.1080p.WEB-GRP"}
	for name, c := range map[string]struct {
		grab            db.GrabHistory
		season, episode int
		packs           packMode
		refused         bool
	}{
		"an episode":            {grab: stalled(), season: 1, episode: 2, packs: packsNever},
		"a season pack":         {grab: pack, season: 2, packs: packsOnly},
		"a pack for an episode": {grab: packForEpisode, season: 1, episode: 2, packs: packsAllowed},
		"an episode with no id": {grab: noID, season: 3, episode: 4, packs: packsNever},
		"a special":             {grab: special, refused: true},
	} {
		p, reason, err := replacementSearch(context.Background(), (&replaceFake{}).deps(), c.grab)
		if err != nil || (reason != "") != c.refused {
			t.Errorf("%s: reason %q, err %v", name, reason, err)
			continue
		}
		if !c.refused && (p.Season != c.season || p.Episode != c.episode || p.Packs != c.packs || p.Replaces == nil) {
			t.Errorf("%s: searched %+v", name, p)
		}
	}
}

// listIndexer lists fixed releases; addClient takes any and answers with
// a fixed id. Methods the search does not use are left out.
type listIndexer struct {
	plugin.Indexer
	releases []plugin.Release
}

func (l *listIndexer) Name() string              { return "list" }
func (l *listIndexer) Protocol() plugin.Protocol { return plugin.ProtocolTorrent }
func (l *listIndexer) Capabilities(context.Context) (plugin.Capabilities, error) {
	return plugin.Capabilities{}, nil
}
func (l *listIndexer) Search(context.Context, plugin.SearchQuery) ([]plugin.Release, error) {
	return l.releases, nil
}

type addClient struct {
	plugin.DownloadClient
	id    string
	added []string
}

func (a *addClient) Protocol() plugin.Protocol { return plugin.ProtocolTorrent }
func (a *addClient) Add(_ context.Context, r plugin.Release) (string, error) {
	a.added = append(a.added, r.Title)
	return a.id, nil
}

// The whole search, against a real database: a torrent blocked by info
// hash, or the one being replaced, is not picked from another indexer.
func TestAutoSearch_NeverPicksTheDeadTorrentAgain(t *testing.T) {
	magnet := func(hash string) string { return "magnet:?xt=urn:btih:" + hash }
	rel := func(guid, title, url string) plugin.Release {
		return plugin.Release{GUID: guid, Title: title, Protocol: plugin.ProtocolTorrent, DownloadURL: url, Seeds: 100,
			Quality: plugin.Quality{Resolution: "1080p", Source: "webdl", Codec: "x264"}}
	}
	live := rel("guid-live", "Show.S01E02.1080p.WEB-LIVE", magnet(liveHash))
	live.Seeds = 20 // ranked below the dead one
	for name, c := range map[string]struct {
		releases []plugin.Release
		replaces bool
		block    bool
		clientID string
		want     string
	}{
		"blocked by hash, listed elsewhere": {releases: []plugin.Release{rel("other", "Show.S01E02.1080p.WEB-RENAMED", magnet(deadHash)), live}, block: true, clientID: liveHash, want: "grabbed"},
		"being replaced, listed elsewhere":  {releases: []plugin.Release{rel("other", "Show.S01E02.1080p.WEB-RENAMED", magnet(deadHash)), live}, replaces: true, clientID: liveHash, want: "grabbed"},
		"same torrent behind a link":        {releases: []plugin.Release{rel("other", "Show.S01E02.1080p.WEB-RENAMED", "http://x/1")}, replaces: true, clientID: deadHash, want: "no_match"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newHoldFixture(t)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			bus := events.New(logger)
			client := &addClient{id: c.clientID}
			reg := registry.New()
			reg.RegisterIndexer("list", func(json.RawMessage) (plugin.Indexer, error) { return &listIndexer{releases: c.releases}, nil })
			reg.RegisterDownloader("add", func(json.RawMessage) (plugin.DownloadClient, error) { return client, nil })
			f.exec(`INSERT INTO indexer_configs (id, name, kind, enabled, priority, settings, created_at, updated_at) VALUES ('i', 'i', 'list', TRUE, 1, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
			f.exec(`INSERT INTO download_client_configs (id, name, kind, enabled, priority, settings, created_at, updated_at) VALUES ('client', 'c', 'add', TRUE, 1, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
			bl := blocklist.NewService(f.q, nil)
			deps := autoSearchDeps{
				ShowSvc: f.show, IndexerSvc: indexer.NewService(f.q, reg, bus, ratelimit.New(), logger),
				DownloaderSvc: downloader.NewService(f.q, reg, bus, nil), BlocklistSvc: bl,
			}
			if c.block {
				if err := bl.AddUserMarked(ctx, blocklist.StallEntry{SeriesID: "s1", ReleaseGUID: "guid-dead", ReleaseTitle: "x", Protocol: "torrent", InfoHash: deadHash}); err != nil {
					t.Fatal(err)
				}
			}
			p := autoSearchParams{SeriesID: "s1", Season: 1, Episode: 2, EpisodeID: "e2", Packs: packsNever}
			if c.replaces {
				old := stalled()
				p.Replaces = &old
			}
			res, err := runAutoSearchAndGrab(ctx, deps, p)
			if err != nil || res.Result != c.want {
				t.Fatalf("res = %+v, %v; want %s", res, err, c.want)
			}
			if c.want == "grabbed" && res.ReleaseTitle != live.Title {
				t.Errorf("grabbed %s; want the live release", res.ReleaseTitle)
			}
			active, _ := f.q.ListActiveGrabs(ctx)
			if want := map[string]int{"grabbed": 1, "no_match": 0}[c.want]; len(active) != want {
				t.Errorf("%d active grabs; want %d", len(active), want)
			}
		})
	}
}
