package appmetrics_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/pilot/internal/api"
	"github.com/beacon-stack/pilot/internal/api/ws"
	"github.com/beacon-stack/pilot/internal/appmetrics"
	"github.com/beacon-stack/pilot/internal/availability"
	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/backup"
	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/health"
	"github.com/beacon-stack/pilot/internal/core/importer"
	"github.com/beacon-stack/pilot/internal/core/importlist"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/mediamanagement"
	"github.com/beacon-stack/pilot/internal/core/mediaserver"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/queue"
	"github.com/beacon-stack/pilot/internal/db"
	dbgen "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/ratelimit"
	"github.com/beacon-stack/pilot/internal/registry"
	"github.com/beacon-stack/pilot/internal/scheduler"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

const (
	apiKey = "test-api-key-12345"
	// secret is in every seeded settings blob; no scrape may show it.
	secret = "s3cret-token"
)

// Plugins that answer without a network. Settings of {"down":true} make
// one fail everything.
type fake struct {
	plugin.Indexer
	Down bool `json:"down"`
}

func (f fake) err() error {
	if f.Down {
		return errors.New("connection refused")
	}
	return nil
}
func (f fake) Name() string                                           { return "fake" }
func (f fake) Protocol() plugin.Protocol                              { return plugin.ProtocolTorrent }
func (f fake) Test(context.Context) error                             { return f.err() }
func (f fake) releases() []plugin.Release                             { return []plugin.Release{{GUID: "a"}, {GUID: "b"}} }
func (f fake) Fetch(context.Context) ([]plugin.ImportListItem, error) { return nil, f.err() }
func (f fake) RefreshLibrary(context.Context, string) error           { return f.err() }
func (f fake) Search(context.Context, plugin.SearchQuery) ([]plugin.Release, error) {
	if f.Down {
		return nil, f.err()
	}
	return f.releases(), nil
}
func (f fake) GetRecent(ctx context.Context) ([]plugin.Release, error) {
	return f.Search(ctx, plugin.SearchQuery{})
}
func (f fake) ListShowItems(context.Context) ([]plugin.ShowItem, error) {
	return []plugin.ShowItem{{TMDBID: 1, Episodes: []plugin.EpisodeNumber{{Season: 1, Episode: 1}, {Season: 1, Episode: 2}}}}, f.err()
}

type fakeClient struct {
	plugin.DownloadClient
	fake
}

func (f fakeClient) Name() string               { return "fake" }
func (f fakeClient) Protocol() plugin.Protocol  { return plugin.ProtocolTorrent }
func (f fakeClient) Test(context.Context) error { return f.err() }
func (f fakeClient) Add(context.Context, plugin.Release) (string, error) {
	return "item", f.err()
}

func plugins() *registry.Registry {
	reg := registry.New()
	parse := func(raw json.RawMessage) (f fake, err error) { err = json.Unmarshal(raw, &f); return f, err }
	reg.RegisterIndexer("torznab", func(raw json.RawMessage) (plugin.Indexer, error) { return parse(raw) })
	reg.RegisterMediaServer("plex", func(raw json.RawMessage) (plugin.MediaServer, error) { return parse(raw) })
	reg.RegisterImportList("custom_list", func(raw json.RawMessage) (plugin.ImportList, error) { return parse(raw) })
	reg.RegisterDownloader("haul", func(raw json.RawMessage) (plugin.DownloadClient, error) {
		f, err := parse(raw)
		return fakeClient{fake: f}, err
	})
	return reg
}

// app is Pilot with a small seeded library, served the way main wires it.
type app struct {
	*httptest.Server
	bus          *events.Bus
	sched        *scheduler.Scheduler
	indexers     *indexer.Service
	clients      *downloader.Service
	lists        *importlist.Service
	health       *health.Service
	availability *availability.Service
	dir          string
}

func newApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "pilot.db")
	database, err := db.Open(config.DatabaseConfig{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(database.SQL); err != nil {
		t.Fatal(err)
	}
	tv := filepath.Join(dir, "tv")
	if err := os.Mkdir(tv, 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		q1080 = `{"resolution":"1080p","source":"webdl","codec":"x264"}`
		q720  = `{"resolution":"720p","source":"webdl","codec":"x264"}`
	)
	for _, stmt := range []string{
		`INSERT INTO quality_profiles (id, name, cutoff_json, created_at, updated_at) VALUES ('qp', 'HD', '` + q1080 + `', '', '')`,
		`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, min_free_space_gb, created_at, updated_at) VALUES
			('l1', 'TV', '` + tv + `', 'qp', 0, '', ''),
			('l2', 'Gone', '` + filepath.Join(dir, "not-mounted") + `', 'qp', 7, '', '')`,
		`INSERT INTO series (id, tmdb_id, title, sort_title, year, status, series_type, monitored, library_id, quality_profile_id, added_at, updated_at) VALUES
			('s1', 1, 'Secret Show', 'secret show', 2020, 'continuing', 'standard', TRUE, 'l1', 'qp', '', ''),
			('s2', 2, 'Other', 'other', 2021, 'ended', 'anime', FALSE, 'l1', 'qp', '', ''),
			('s3', 3, 'Odd', 'odd', 2022, 'made-up', 'standard', TRUE, 'l2', 'qp', '', '')`,
		`INSERT INTO seasons (id, series_id, season_number, monitored) VALUES ('n1', 's1', 1, TRUE), ('n2', 's1', 2, FALSE), ('n3', 's2', 1, TRUE)`,
		// s1: a 1080p file, a 720p file (cutoff unmet), one missing, one not
		// aired, one held. s2 is not monitored, so its episode is not missing.
		`INSERT INTO episodes (id, series_id, season_id, season_number, episode_number, air_date, monitored, has_file, held_since) VALUES
			('e1', 's1', 'n1', 1, 1, '2020-01-01', TRUE, TRUE, NULL),
			('e2', 's1', 'n1', 1, 2, '2020-01-02', TRUE, TRUE, NULL),
			('e3', 's1', 'n1', 1, 3, '2020-01-03', TRUE, FALSE, NULL),
			('e4', 's1', 'n1', 1, 4, '2999-01-01', TRUE, FALSE, NULL),
			('e5', 's1', 'n2', 2, 1, NULL, FALSE, FALSE, '2026-01-01T00:00:00Z'),
			('e6', 's2', 'n3', 1, 1, '2021-01-01', TRUE, FALSE, NULL)`,
		`INSERT INTO episode_files (id, episode_id, series_id, path, size_bytes, quality_json, imported_at, indexed_at) VALUES
			('f1', 'e1', 's1', '/a', 1000, '` + q1080 + `', '', ''),
			('f2', 'e2', 's1', '/b', 500, '` + q720 + `', '', ''),
			('f3', 'e2', 's1', '/c', 20, 'not json', '', '')`,
		`INSERT INTO grab_history (id, series_id, episode_id, release_guid, release_title, size, downloaded_bytes, download_status, import_status, source, grabbed_at) VALUES
			('g1', 's1', 'e3', 'x1', 'T1', 100, 40, 'downloading', '', 'auto_search', '2026-01-01T00:00:00Z'),
			('g2', 's1', 'e1', 'x2', 'T2', 100, 100, 'completed', 'imported', 'interactive', '2026-01-01T00:00:00Z'),
			('g3', 's1', 'e2', 'x3', 'T3', 100, 100, 'completed', '', 'interactive', '2026-01-01T00:00:00Z'),
			('g4', 's1', 'e2', 'x4', 'T4', 100, 0, 'stalled', '', 'auto_search', '2026-01-01T00:00:00Z')`,
		`INSERT INTO blocklist (id, series_id, release_guid, release_title, added_at, reason) VALUES
			('b1', 's1', 'x4', 'T4', '', 'stall_no_peers_ever'), ('b2', 's1', 'x5', 'T5', '', 'user_marked')`,
		`INSERT INTO unmapped_folders (id, library_id, path, name, ignored, first_seen_at) VALUES ('u1', 'l1', '/u1', 'u1', FALSE, ''), ('u2', 'l1', '/u2', 'u2', TRUE, '')`,
		`INSERT INTO removal_requests (id, path, size_bytes, status, created_at) VALUES ('r1', '/r', 1, 'pending', '')`,
		`INSERT INTO indexer_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES
			('i1', 'Alpha', 'torznab', TRUE, '{"api_key":"` + secret + `"}', '', ''),
			('i2', 'Beta', 'torznab', TRUE, '{"down":true}', '', '')`,
		`INSERT INTO indexer_seed_checks (indexer_id, release_guid, advertised, verified, checked_at) VALUES ('i1', 'x', 100, 25, '2999-01-01T00:00:00Z')`,
		`INSERT INTO download_client_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES ('d1', 'Haul', 'haul', TRUE, '{"api_key":"` + secret + `"}', '', '')`,
		`INSERT INTO media_server_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES ('m1', 'Plex', 'plex', TRUE, '{"token":"` + secret + `"}', '', '')`,
		`INSERT INTO import_list_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES
			('il1', 'Mine', 'custom_list', TRUE, '{}', '', ''), ('il2', 'Broken', 'custom_list', TRUE, '{"down":true}', '', '')`,
	} {
		if _, err := database.SQL.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	m := metrics.New(metrics.Options{App: "pilot", Version: "test", BuildTime: "now"})
	logger := m.WrapLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	bus := events.New(logger)
	appmetrics.CountEvents(bus, m.Registerer())
	m.DB(database.SQL, "main")
	q := dbgen.New(database.SQL)
	reg := plugins()
	a := &app{bus: bus, dir: dir}

	a.indexers = indexer.NewService(q, reg, bus, ratelimit.New(), logger)
	a.indexers.Instrument(m.Registerer())
	a.clients = downloader.NewService(q, reg, bus, nil)
	a.clients.Instrument(m.Registerer())
	a.lists = importlist.NewService(q, reg, nil, nil, nil, logger)
	a.lists.Instrument(m.Registerer())
	a.health = health.NewService(q, a.clients, a.indexers)
	queueSvc := queue.NewService(q, a.clients, bus, logger)
	a.availability = availability.NewService(mediaserver.NewService(q, reg), queueSvc, nil, logger)
	a.availability.Instrument(m.Registerer())
	imports := importer.NewService(q, bus, logger, mediamanagement.NewService(q), nil, blocklist.NewService(q, nil))
	imports.Instrument(m.Registerer())
	imports.Subscribe()
	a.sched = scheduler.New(logger)
	a.sched.Add(scheduler.Job{Name: "good", Interval: time.Hour, Fn: func(context.Context) {}})
	a.sched.Add(scheduler.Job{Name: "bad", Interval: time.Minute, Fn: scheduler.Fail})
	a.sched.Instrument(m.Registerer())
	hub := ws.NewHub(logger)
	appmetrics.Register(m, appmetrics.Deps{
		DB:              database.SQL,
		Queries:         q,
		Profiles:        quality.NewService(q, bus),
		Queue:           queueSvc,
		Indexers:        a.indexers,
		Health:          a.health,
		Backups:         backup.NewService(database.SQL, q, dbPath),
		WSClients:       hub.Clients,
		AnimeListLoaded: func() time.Time { return time.Unix(1700000000, 0) },
	})

	a.Server = httptest.NewServer(api.NewRouter(api.RouterConfig{
		Auth:      config.Secret(apiKey),
		Logger:    logger,
		StartTime: time.Now(),
		WSHub:     hub,
		Metrics:   m,
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *app) get(t *testing.T, path string, hdr ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, a.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// scrape returns /metrics once every line in want is there. What happens
// on the event bus and in RunNow happens in the background, so live
// counters may take a moment.
func (a *app) scrape(t *testing.T, want ...string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, body := a.get(t, "/metrics", "X-Api-Key", apiKey)
		if code != http.StatusOK {
			t.Fatalf("/metrics = %d %s", code, body)
		}
		missing := absent(body, want)
		if len(missing) == 0 {
			return body
		}
		if time.Now().After(deadline) {
			for _, line := range missing {
				name, _, _ := strings.Cut(line, "{")
				var near []string
				for _, have := range strings.Split(body, "\n") {
					if strings.HasPrefix(have, name) {
						near = append(near, "  "+have)
					}
				}
				t.Errorf("the scrape has no line\n  %s\nlines about it:\n%s", line, strings.Join(near, "\n"))
			}
			return body
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func absent(body string, want []string) []string {
	have := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		have[line] = true
	}
	var missing []string
	for _, line := range want {
		if !have[line] {
			missing = append(missing, line)
		}
	}
	return missing
}

func TestMetrics_PilotFigures(t *testing.T) {
	a := newApp(t)
	a.health.CheckConnectivity(context.Background())
	a.get(t, "/health") // so the shared HTTP figures have something to show

	body := a.scrape(t,
		`pilot_series{app="pilot",monitored="true",status="continuing"} 1`,
		`pilot_series{app="pilot",monitored="false",status="ended"} 1`,
		`pilot_series{app="pilot",monitored="true",status="upcoming"} 0`,
		`pilot_series{app="pilot",monitored="true",status="other"} 1`,
		`pilot_series_by_type{app="pilot",type="standard"} 2`,
		`pilot_series_by_type{app="pilot",type="anime"} 1`,
		`pilot_seasons{app="pilot",monitored="true"} 2`,
		`pilot_seasons{app="pilot",monitored="false"} 1`,
		`pilot_episodes{app="pilot"} 6`,
		`pilot_episodes_monitored{app="pilot"} 5`,
		`pilot_episodes_with_file{app="pilot"} 2`,
		`pilot_episodes_aired{app="pilot"} 4`,
		`pilot_episodes_missing{app="pilot"} 1`,
		`pilot_episodes_held{app="pilot"} 1`,
		`pilot_episodes_cutoff_unmet{app="pilot"} 1`,
		`pilot_episode_files{app="pilot",resolution="1080p"} 1`,
		`pilot_episode_files{app="pilot",resolution="unknown"} 1`,
		`pilot_episode_files_bytes{app="pilot",resolution="720p"} 500`,
		`pilot_library_info{app="pilot",library="TV",library_id="l1"} 1`,
		`pilot_library_series{app="pilot",library_id="l1"} 2`,
		`pilot_library_size_bytes{app="pilot",library_id="l1"} 1520`,
		`pilot_library_min_free_bytes{app="pilot",library_id="l2"} 7e+09`,
		`pilot_library_accessible{app="pilot",library_id="l1"} 1`,
		`pilot_library_accessible{app="pilot",library_id="l2"} 0`,
		`pilot_queue_downloads{app="pilot",status="downloading"} 1`,
		`pilot_queue_downloads{app="pilot",status="queued"} 0`,
		`pilot_queue_size_bytes{app="pilot"} 100`,
		`pilot_queue_downloaded_bytes{app="pilot"} 40`,
		`pilot_history_grabs{app="pilot",source="interactive",status="completed"} 2`,
		`pilot_history_grabs{app="pilot",source="auto_search",status="stalled"} 1`,
		`pilot_history_imports{app="pilot",outcome="imported"} 1`,
		`pilot_history_imports{app="pilot",outcome="none"} 1`,
		`pilot_blocklist_entries{app="pilot",reason="stall_no_peers_ever"} 1`,
		`pilot_blocklist_entries{app="pilot",reason="import_failed"} 0`,
		`pilot_removal_requests{app="pilot",status="pending"} 1`,
		`pilot_pending_releases{app="pilot"} 0`,
		`pilot_unmapped_folders{app="pilot"} 1`,
		`pilot_indexer_info{app="pilot",enabled="true",indexer="Alpha",indexer_id="i1",kind="torznab"} 1`,
		`pilot_indexer_up{app="pilot",indexer_id="i1"} 1`,
		`pilot_indexer_up{app="pilot",indexer_id="i2"} 0`,
		`pilot_indexer_seed_accuracy_ratio{app="pilot",indexer_id="i1"} 0.25`,
		`pilot_indexer_seed_accuracy_samples{app="pilot",indexer_id="i1"} 1`,
		`pilot_download_client_info{app="pilot",client="Haul",client_id="d1",enabled="true",kind="haul"} 1`,
		`pilot_download_client_up{app="pilot",client_id="d1"} 1`,
		`pilot_media_server_info{app="pilot",enabled="true",kind="plex",server="Plex",server_id="m1"} 1`,
		`pilot_import_list_info{app="pilot",enabled="true",kind="custom_list",list="Mine",list_id="il1"} 1`,
		`pilot_health_check_ok{app="pilot",check="library"} 0`,
		`pilot_health_check_ok{app="pilot",check="download_client"} 1`,
		`pilot_health_check_ok{app="pilot",check="indexer"} 0`,
		`pilot_health_issues{app="pilot",check="library",level="error"} 1`,
		`pilot_health_issues{app="pilot",check="indexer",level="warning"} 1`,
		`pilot_quality_profiles{app="pilot"} 1`,
		`pilot_import_exclusions{app="pilot"} 0`,
		`pilot_backups{app="pilot"} 0`,
		`pilot_websocket_clients{app="pilot"} 0`,
		`pilot_anime_list_loaded_timestamp_seconds{app="pilot"} 1.7e+09`,
		`beacon_http_requests_total{app="pilot",method="GET",route="/health",status="200"} 1`,
		`beacon_db_open_connections{app="pilot",db_name="main"} 1`,
	)
	if !strings.Contains(body, `pilot_library_free_bytes{app="pilot",library_id="l1"}`) {
		t.Error("the free space of a library that is there is missing")
	}
	// The space of the disk its missing folder would be on is not its own.
	if strings.Contains(body, `pilot_library_free_bytes{app="pilot",library_id="l2"}`) {
		t.Error("free space is shown for a library whose folder is missing")
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "beacon_metrics_collect_success{") && !strings.HasSuffix(line, " 1") {
			t.Errorf("a group of figures could not be read: %s", line)
		}
	}
	for _, private := range []string{apiKey, secret, "Secret Show", a.dir} {
		if strings.Contains(body, private) {
			t.Errorf("%q is in the scrape", private)
		}
	}
}

// Before the first test of the clients and indexers nothing is known
// about them, and a scrape does not set one off.
func TestMetrics_ConnectivityNotCheckedYet(t *testing.T) {
	a := newApp(t)
	body := a.scrape(t, `pilot_health_check_ok{app="pilot",check="library"} 0`)
	for _, name := range []string{"pilot_indexer_up{", "pilot_download_client_up{", `check="indexer"`} {
		if strings.Contains(body, name) {
			t.Errorf("%s is shown before any check ran", name)
		}
	}
}

func TestMetrics_CountsWhatHappens(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()

	_, _ = a.indexers.Search(ctx, plugin.SearchQuery{Query: "x"})
	_, _ = a.indexers.Search(ctx, plugin.SearchQuery{Query: "x"})
	_, _, _ = a.indexers.GetRecent(ctx)
	if _, _, err := a.clients.Add(ctx, plugin.Release{Protocol: plugin.ProtocolTorrent}, nil); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []plugin.Protocol{plugin.ProtocolTorrent, "whatever a client sent"} {
		if _, err := a.indexers.CreateGrab(ctx, indexer.GrabRequest{
			SeriesID: "s1", Source: "auto_search", Release: plugin.Release{GUID: string(protocol), Protocol: protocol},
		}); err != nil {
			t.Fatal(err)
		}
	}
	a.lists.Sync(ctx)
	if err := a.availability.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"good", "bad", "bad"} {
		if err := a.sched.RunNow(ctx, task); err != nil {
			t.Fatal(err)
		}
	}

	// One download with nothing on disk (tried again later), one that is
	// not a video at all.
	exe := filepath.Join(a.dir, "video.exe")
	if err := os.WriteFile(exe, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	for grab, path := range map[string]string{"g2": filepath.Join(a.dir, "gone.mkv"), "g3": exe} {
		a.bus.Publish(ctx, events.Event{Type: events.TypeDownloadDone, Data: map[string]any{"grab_id": grab, "content_path": path}})
	}
	for _, e := range []events.Event{
		{Type: events.TypeGrabFailed},
		{Type: events.TypeAutoSearchRetry},
		{Type: events.TypeGrabStalledGaveUp},
		{Type: events.TypeImportComplete, Data: map[string]any{"grab_id": "g9"}},
		{Type: events.TypeImportComplete, Data: map[string]any{"manual": true}},
		{Type: events.TypeShowAdded},
		{Type: events.TypeShowDeleted},
	} {
		a.bus.Publish(ctx, e)
	}

	body := a.scrape(t,
		`pilot_indexer_searches_total{app="pilot",indexer_id="i1",outcome="ok",type="search"} 2`,
		`pilot_indexer_searches_total{app="pilot",indexer_id="i1",outcome="ok",type="rss"} 1`,
		`pilot_indexer_searches_total{app="pilot",indexer_id="i2",outcome="failed",type="search"} 2`,
		`pilot_indexer_search_results_total{app="pilot",indexer_id="i1"} 6`,
		`pilot_indexer_search_duration_seconds_count{app="pilot",indexer_id="i1"} 3`,
		`pilot_grabs_total{app="pilot",protocol="torrent",source="auto_search"} 1`,
		`pilot_grabs_total{app="pilot",protocol="unknown",source="auto_search"} 1`,
		`pilot_grabs_total{app="pilot",protocol="nzb",source="interactive"} 0`,
		`pilot_download_client_adds_total{app="pilot",client_id="d1",outcome="ok"} 1`,
		`pilot_import_list_syncs_total{app="pilot",list_id="il1",outcome="ok"} 1`,
		`pilot_import_list_syncs_total{app="pilot",list_id="il2",outcome="failed"} 1`,
		`pilot_media_server_syncs_total{app="pilot",outcome="ok"} 1`,
		`pilot_media_server_episodes{app="pilot"} 2`,
		`pilot_task_runs_total{app="pilot",outcome="ok",task="good"} 1`,
		`pilot_task_runs_total{app="pilot",outcome="failed",task="bad"} 2`,
		`pilot_task_runs_total{app="pilot",outcome="ok",task="bad"} 0`,
		`pilot_task_running{app="pilot",task="bad"} 0`,
		`pilot_task_interval_seconds{app="pilot",task="good"} 3600`,
		`pilot_imports_total{app="pilot",outcome="failed"} 1`,
		`pilot_imports_total{app="pilot",outcome="unimportable"} 1`,
		`pilot_downloads_finished_total{app="pilot",outcome="completed"} 2`,
		`pilot_downloads_finished_total{app="pilot",outcome="failed"} 1`,
		`pilot_auto_search_retries_total{app="pilot"} 1`,
		`pilot_auto_search_gave_up_total{app="pilot"} 1`,
		`pilot_manual_imports_total{app="pilot"} 1`,
		`pilot_series_added_total{app="pilot"} 1`,
		`pilot_series_deleted_total{app="pilot"} 1`,
	)
	if !strings.Contains(body, `pilot_task_last_success_timestamp_seconds{app="pilot",task="good"}`) {
		t.Error("a good run left no success time")
	}
	if strings.Contains(body, `pilot_task_last_success_timestamp_seconds{app="pilot",task="bad"}`) {
		t.Error("a task that only ever failed has a success time")
	}
}

// How an indexer did in its last searches is what the next searches wait
// by. Read in an app of its own: a scrape's answer is kept ten seconds.
func TestMetrics_IndexerHealth(t *testing.T) {
	a := newApp(t)
	for range 2 {
		_, _ = a.indexers.Search(context.Background(), plugin.SearchQuery{Query: "x"})
	}
	a.scrape(t,
		`pilot_indexer_recent_misses{app="pilot",indexer_id="i1"} 0`,
		`pilot_indexer_struggling{app="pilot",indexer_id="i1"} 0`,
		`pilot_indexer_recent_misses{app="pilot",indexer_id="i2"} 2`,
		`pilot_indexer_struggling{app="pilot",indexer_id="i2"} 1`,
	)
}

// /metrics describes the library and names the indexers in use, so it is
// behind the gate like the rest of the API: an address that is not local
// gets nothing without the key.
func TestMetrics_NeedsTheSameAccessAsTheAPI(t *testing.T) {
	a := newApp(t)
	outside := []string{"X-Forwarded-For", "203.0.113.9"}
	if code, body := a.get(t, "/metrics", outside...); code != http.StatusUnauthorized || strings.Contains(body, "pilot_") {
		t.Errorf("a stranger got %d from /metrics: %.80s", code, body)
	}
	if code, _ := a.get(t, "/metrics", append(outside, "X-Api-Key", "wrong")...); code != http.StatusUnauthorized {
		t.Errorf("a wrong key got %d from /metrics", code)
	}
	if code, body := a.get(t, "/metrics", append(outside, "X-Api-Key", apiKey)...); code != http.StatusOK || strings.Contains(body, apiKey) {
		t.Errorf("the right key got %d from /metrics (key in body: %v)", code, strings.Contains(body, apiKey))
	}
	// What Prometheus can send without custom headers: params: {apikey: [...]}.
	if code, body := a.get(t, "/metrics?apikey="+apiKey, outside...); code != http.StatusOK || strings.Contains(body, apiKey) {
		t.Errorf("?apikey= got %d from /metrics (key in body: %v)", code, strings.Contains(body, apiKey))
	}
	// A scraper on the same machine or network needs no key.
	if code, _ := a.get(t, "/metrics"); code != http.StatusOK {
		t.Errorf("a local scraper got %d from /metrics", code)
	}
}
