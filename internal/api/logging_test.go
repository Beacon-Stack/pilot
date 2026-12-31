package api

// Drives a search, its grab, the download and the import through the real
// router, plugins and services, and reads what was logged on the way.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/auth"
	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/firstrun"
	"github.com/beacon-stack/pilot/internal/core/importer"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/library"
	"github.com/beacon-stack/pilot/internal/core/mediamanagement"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/queue"
	"github.com/beacon-stack/pilot/internal/core/show"
	pilotdb "github.com/beacon-stack/pilot/internal/db"
	dbgen "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/ratelimit"
	"github.com/beacon-stack/pilot/internal/redact"
	"github.com/beacon-stack/pilot/internal/registry"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/haul"
	_ "github.com/beacon-stack/pilot/plugins/indexers/torznab"
)

const (
	fakeIndexerKey = "INDEXERSECRET1234567890"
	fakeClientKey  = "HAULSECRET1234567890"
	fakePasskey    = "PASSKEYSECRET1234567890"
	fakeHash       = "0123456789abcdef0123456789abcdef01234567"
	fakeRelease    = "Show.S01E01.1080p.WEB-DL.x264-GRP"
)

// logEnv is an app whose log is captured at DEBUG the way main sets it up.
type logEnv struct {
	*testEnv
	t        *testing.T
	sql      *sql.DB
	logs     *beaconlog.System
	queue    *queue.Service
	indexers *indexer.Service
	broken   atomic.Bool // the second indexer refuses connections' answers while set
	path     string      // what Haul downloaded
}

func newLogEnv(t *testing.T) *logEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	e := &logEnv{t: t, path: filepath.Join(dir, "downloads", fakeRelease+".mkv")}
	tv := filepath.Join(dir, "tv")
	for _, p := range []string{tv, filepath.Dir(e.path)} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(e.path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw, logs := beaconlog.New(beaconlog.Config{Service: "pilot", Level: "debug", BufferSize: 5000})
	base := redact.Logger(raw)
	old := slog.Default()
	slog.SetDefault(base)
	t.Cleanup(func() { slog.SetDefault(old) })
	e.logs = logs
	part := func(name string) *slog.Logger { return beaconlog.Component(base, name) }

	d, err := pilotdb.Open(config.DatabaseConfig{Path: filepath.Join(dir, "pilot.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := pilotdb.Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	e.sql = d.SQL
	q := dbgen.New(d.SQL)

	bus := events.New(part("events"))
	mm := mediamanagement.NewService(q)
	profiles := quality.NewService(q, bus)
	libs := library.NewService(q, bus)
	shows := show.NewService(q, nil, nil, bus, part("show"))
	e.indexers = indexer.NewService(q, registry.Default, bus, ratelimit.New(), part("indexer"))
	clients := downloader.NewService(q, registry.Default, bus, part("downloader"))
	blocks := blocklist.NewService(q, part("blocklist"))
	e.queue = queue.NewService(q, clients, bus, part("queue"))
	imports := importer.NewService(q, bus, part("importer"), mm, nil, blocks)
	imports.Subscribe()

	profile, err := profiles.Create(ctx, firstrun.DefaultProfiles()[0])
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	e.exec(`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, created_at, updated_at) VALUES ('lib', 'TV', ?, ?, ?, ?)`, tv, profile.ID, now, now)
	e.exec(`INSERT INTO series (id, tmdb_id, title, sort_title, year, library_id, quality_profile_id, monitored, added_at, updated_at)
	        VALUES ('series-1', 1, 'Show', 'show', 2022, 'lib', ?, 1, ?, ?)`, profile.ID, now, now)
	e.exec(`INSERT INTO seasons (id, series_id, season_number) VALUES ('season-1', 'series-1', 1)`)
	e.exec(`INSERT INTO episodes (id, series_id, season_id, season_number, episode_number, title, air_date) VALUES ('ep-1', 'series-1', 'season-1', 1, 1, 'Pilot', '2022-01-01')`)

	good := httptest.NewServer(http.HandlerFunc(e.serveIndexer))
	t.Cleanup(good.Close)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.broken.Load() {
			http.Error(w, "down for "+r.URL.String(), http.StatusBadGateway)
			return
		}
		emptyFeed(w)
	}))
	t.Cleanup(flaky.Close)
	haul := httptest.NewServer(http.HandlerFunc(e.serveHaul))
	t.Cleanup(haul.Close)

	for name, url := range map[string]string{"Good": good.URL, "Flaky": flaky.URL} {
		if _, err := e.indexers.Create(ctx, indexer.CreateRequest{Name: name, Kind: "torznab", Enabled: true, Priority: 1,
			Settings: settings(t, map[string]any{"url": url, "api_key": fakeIndexerKey})}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := clients.Create(ctx, downloader.CreateRequest{Name: "Haul", Kind: "haul", Enabled: true, Priority: 1,
		Settings: settings(t, map[string]any{"url": haul.URL, "api_key": fakeClientKey})}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewRouter(RouterConfig{
		Logger: part("api"), Gate: auth.New(auth.Options{App: "Pilot", APIKey: routerTestKey}, auth.Settings{}),
		ShowService: shows, QualityService: profiles, LibraryService: libs, IndexerService: e.indexers,
		DownloaderService: clients, BlocklistService: blocks, MediaManagementService: mm, QueueService: e.queue, Queries: q,
	}))
	t.Cleanup(srv.Close)
	e.testEnv = &testEnv{srv: srv}
	return e
}

func (e *logEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.sql.Exec(query, args...); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}

func settings(t *testing.T, m map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func emptyFeed(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(`<?xml version="1.0"?><rss><channel></channel></rss>`))
}

func (e *logEnv) serveIndexer(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/dl"):
		http.Redirect(w, r, "magnet:?xt=urn:btih:"+fakeHash+"&tr=http://tracker/"+fakePasskey+"/announce", http.StatusFound)
	case r.URL.Query().Get("t") == "caps":
		emptyFeed(w)
	default:
		w.Header().Set("Content-Type", "application/xml")
		item := func(title string) string {
			return fmt.Sprintf(`<item><title>%s</title><guid>guid-%s</guid><size>1500000000</size><pubDate>%s</pubDate>
				<enclosure url="http://%s/dl?apikey=%s&amp;passkey=%s" length="1500000000" type="application/x-bittorrent"/>
				<torznab:attr name="seeders" value="50"/></item>`,
				title, title, time.Now().UTC().Format(time.RFC1123Z), r.Host, fakeIndexerKey, fakePasskey)
		}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>%s%s</channel></rss>`,
			item(fakeRelease), item("Show.S01E02.1080p.WEB-DL.x264-GRP"))
	}
}

func (e *logEnv) serveHaul(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	torrent := map[string]any{"info_hash": fakeHash, "name": fakeRelease, "status": "completed",
		"size": 5, "downloaded": 5, "content_path": e.path, "added_at": time.Now().UTC().Format(time.RFC3339Nano)}
	switch {
	case r.Method == http.MethodPost, strings.HasSuffix(r.URL.Path, "/"+fakeHash):
		_ = json.NewEncoder(w).Encode(torrent)
	default:
		_ = json.NewEncoder(w).Encode([]any{torrent})
	}
}

// search asks for the episode over the API and returns the answer.
func (e *logEnv) search() string {
	e.t.Helper()
	res, body := e.do(e.t, http.MethodPost, "/api/v1/series/series-1/auto-search",
		map[string]string{"X-Api-Key": routerTestKey, "Content-Type": "application/json"}, `{"season":1,"episode":1,"episode_id":"ep-1"}`)
	if res.StatusCode != http.StatusOK {
		e.t.Fatalf("auto-search answered %d: %s", res.StatusCode, body)
	}
	return body
}

// lines returns the logged lines with the message, oldest first.
func (e *logEnv) lines(msg string) []beaconlog.Entry {
	var out []beaconlog.Entry
	for _, l := range e.logs.Buffer.Entries() {
		if l.Message == msg {
			out = append(out, l)
		}
	}
	return out
}

func (e *logEnv) one(msg string) beaconlog.Entry {
	e.t.Helper()
	got := e.lines(msg)
	if len(got) != 1 {
		e.t.Fatalf("%q logged %d times, want once; the log:\n%s", msg, len(got), e.dump())
	}
	return got[0]
}

func (e *logEnv) dump() string {
	var b strings.Builder
	for _, l := range e.logs.Buffer.Entries() {
		j, _ := json.Marshal(l.Fields)
		fmt.Fprintf(&b, "%s %s %s\n", l.Level, l.Message, j)
	}
	return b.String()
}

// waitFor waits for a line: the import runs on the event bus.
func (e *logEnv) waitFor(msg string) {
	e.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if len(e.lines(msg)) > 0 {
			return
		}
	}
	e.t.Fatalf("%q never logged; the log:\n%s", msg, e.dump())
}

// grabAndImport runs the whole story: search, grab, download, import.
func (e *logEnv) grabAndImport() {
	e.t.Helper()
	if body := e.search(); !strings.Contains(body, "grabbed") {
		e.t.Fatalf("nothing grabbed: %s\n%s", body, e.dump())
	}
	if err := e.queue.PollAndUpdate(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.waitFor("import finished")
}

func TestLog_GrabToImportShareOneGrabID(t *testing.T) {
	e := newLogEnv(t)
	e.grabAndImport()

	var id string
	if err := e.sql.QueryRow(`SELECT id FROM grab_history`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"download completed", "import started", "import finished"} {
		l := e.one(msg)
		if l.Level != "INFO" || l.Fields["grab_id"] != id || l.Fields["series_id"] != "series-1" {
			t.Errorf("%q: level %s, fields %v; want INFO with grab_id %s", msg, l.Level, l.Fields, id)
		}
	}
	searched := e.one("search finished")
	if searched.Level != "INFO" || searched.Fields["component"] != "search" || searched.Fields["request_id"] == nil {
		t.Errorf("search finished: %s %v", searched.Level, searched.Fields)
	}
	grabbed := false
	for _, l := range e.logs.Buffer.Entries() {
		grabbed = grabbed || (l.Level == "INFO" && l.Fields["grab_id"] == id && l.Fields["request_id"] == searched.Fields["request_id"])
	}
	if !grabbed {
		t.Errorf("no line ties grab %s to request %v:\n%s", id, searched.Fields["request_id"], e.dump())
	}
}

func TestLog_FailingIndexerSaidOnceThenRecovery(t *testing.T) {
	e := newLogEnv(t)
	count := func(level string) (n int) {
		for _, l := range e.logs.Buffer.Entries() {
			if l.Level == level && l.Fields["component"] == "indexer" && l.Fields["indexer"] == "Flaky" {
				n++
			}
		}
		return n
	}
	e.broken.Store(true)
	for range 3 {
		if _, _, err := e.indexers.GetRecent(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := count("WARN"); got != 1 {
		t.Fatalf("failing indexer warned about %d times in 3 searches, want 1:\n%s", got, e.dump())
	}
	for _, l := range e.logs.Buffer.Entries() {
		if l.Level != "DEBUG" && l.Fields["indexer"] == "Good" {
			t.Errorf("the working indexer was logged at %s: %s", l.Level, l.Message)
		}
	}
	e.broken.Store(false)
	before := count("INFO")
	for range 2 {
		if _, _, err := e.indexers.GetRecent(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := count("INFO") - before; got != 1 {
		t.Errorf("recovery said %d times, want 1:\n%s", got, e.dump())
	}
}

func TestLog_APIChange(t *testing.T) {
	e := newLogEnv(t)
	res, body := e.do(t, http.MethodPut, "/api/v1/episodes/ep-1", map[string]string{"X-Api-Key": routerTestKey, "Content-Type": "application/json"}, `{"monitored":false}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d: %s", res.StatusCode, body)
	}
	l := e.one("episode monitoring changed")
	if l.Level != "INFO" || l.Fields["request_id"] == nil || l.Fields["caller"] != "api_key" ||
		l.Fields["component"] != "api" || l.Fields["series_id"] != "series-1" || l.Fields["monitored"] != false {
		t.Errorf("%s %v", l.Level, l.Fields)
	}

	// From a local address, with no key.
	if res, body = e.do(t, http.MethodPut, "/api/v1/series/series-1", map[string]string{"Content-Type": "application/json"}, `{"title":"Show","monitored":false}`); res.StatusCode != http.StatusOK {
		t.Fatalf("%d: %s", res.StatusCode, body)
	}
	if l := e.one("series edited"); l.Fields["caller"] != "local" || l.Fields["monitored"] != "true -> false" {
		t.Errorf("series edited: %v", l.Fields)
	}
}

func TestLog_NoSecretsAtDebug(t *testing.T) {
	e := newLogEnv(t)
	e.broken.Store(true)
	e.grabAndImport()
	log := e.dump()
	for _, secret := range []string{fakeIndexerKey, fakeClientKey, fakePasskey, routerTestKey, "apikey=", "magnet:?"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, "outbound call") {
		t.Error("no outbound call was logged, so this proves little")
	}
}
