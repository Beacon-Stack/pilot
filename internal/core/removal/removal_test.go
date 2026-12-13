package removal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/mediamanagement"
	"github.com/beacon-stack/pilot/internal/core/recyclebin"
	"github.com/beacon-stack/pilot/internal/core/show"
	dbpkg "github.com/beacon-stack/pilot/internal/db"
	dbgen "github.com/beacon-stack/pilot/internal/db/generated"
)

type settings struct{ st mediamanagement.Settings }

func (f *settings) Get(context.Context) (mediamanagement.Settings, error) { return f.st, nil }

type env struct {
	t       *testing.T
	sql     *sql.DB
	q       *dbgen.Queries
	svc     *Service
	shows   *show.Service
	mm      *settings
	lib     string // the library folder
	bin     string // the recycle bin
	outside string // a folder that is not a library
	episode string // the episode files are tracked for (S01E01)
	n       int
}

const seriesTitle = "Show"

func newEnv(t *testing.T) *env {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d, err := dbpkg.Open(config.DatabaseConfig{Path: filepath.Join(base, "pilot.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := dbpkg.Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &env{
		t: t, sql: d.SQL, q: dbgen.New(d.SQL), lib: filepath.Join(base, "tv"),
		bin: filepath.Join(base, "recycle"), outside: filepath.Join(base, "elsewhere"), episode: "ep-1",
	}
	for _, dir := range []string{e.lib, e.outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const now = "2026-01-01T00:00:00Z"
	e.exec(`INSERT INTO quality_profiles (id, name, created_at, updated_at) VALUES ('qp', 'Any', ?, ?)`, now, now)
	e.exec(`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, created_at, updated_at) VALUES ('lib', 'TV', ?, 'qp', ?, ?)`, e.lib, now, now)
	e.exec(`INSERT INTO series (id, tmdb_id, title, sort_title, year, library_id, quality_profile_id, added_at, updated_at)
	        VALUES ('series-1', 1, ?, 'show', 2022, 'lib', 'qp', ?, ?)`, seriesTitle, now, now)
	e.exec(`INSERT INTO seasons (id, series_id, season_number) VALUES ('season-1', 'series-1', 1)`)
	for n := 1; n <= 2; n++ {
		e.exec(`INSERT INTO episodes (id, series_id, season_id, season_number, episode_number, title, air_date, monitored)
		        VALUES (?, 'series-1', 'season-1', 1, ?, ?, '2025-01-01', TRUE)`, fmt.Sprintf("ep-%d", n), n, fmt.Sprintf("Episode %d", n))
	}
	e.mm = &settings{st: mediamanagement.Settings{RecycleBinPath: e.bin, RecycleBinCleanupDays: 7}}
	e.shows = show.NewService(e.q, nil, nil, nil, logger)
	e.svc = NewService(Config{
		Queries: e.q,
		Roots:   func(context.Context) ([]string, error) { return []string{e.lib}, nil },
		Bin:     recyclebin.New(e.mm, logger),
		Files:   e.shows,
		Logger:  logger,
	})
	return e
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.sql.Exec(query, args...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

func (e *env) write(path, content string) string {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
		e.t.Fatal(err)
	}
	return path
}

// track records path as a file of the env's episode, as an import would,
// and marks the episode as having a file.
func (e *env) track(path string, grabID *string) dbgen.EpisodeFile {
	e.t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		e.t.Fatal(err)
	}
	e.n++
	ef, err := e.q.CreateEpisodeFile(context.Background(), dbgen.CreateEpisodeFileParams{
		ID: fmt.Sprintf("ef%d", e.n), EpisodeID: e.episode, SeriesID: "series-1", Path: path, SizeBytes: info.Size(),
		QualityJson: `{"resolution":"1080p"}`,
		ImportedAt:  "2026-06-01T00:00:00Z", IndexedAt: "2026-06-01T00:00:00Z", GrabID: grabID,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.q.UpdateEpisodeHasFile(context.Background(), dbgen.UpdateEpisodeHasFileParams{HasFile: true, ID: e.episode}); err != nil {
		e.t.Fatal(err)
	}
	return ef
}

// episodeNow reads the env's episode.
func (e *env) episodeNow() show.Episode {
	e.t.Helper()
	ep, err := e.shows.GetEpisode(context.Background(), e.episode)
	if err != nil {
		e.t.Fatal(err)
	}
	return ep
}

// filesOf lists the records of the env's episode.
func (e *env) filesOf() []dbgen.EpisodeFile {
	e.t.Helper()
	files, err := e.q.ListEpisodeFilesByEpisodeID(context.Background(), e.episode)
	if err != nil {
		e.t.Fatal(err)
	}
	return files
}

// writeTracked writes a file and tracks it.
func (e *env) writeTracked(path, content string) string {
	e.write(path, content)
	e.track(path, nil)
	return path
}

// approve approves a request and waits for the work it starts.
func (e *env) approve(id string) (Request, error) {
	e.t.Helper()
	r, err := e.svc.Approve(context.Background(), id)
	e.svc.running.Wait()
	if err != nil {
		return r, err
	}
	return e.svc.Get(context.Background(), id)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func refused(err error) string {
	var r *RefusedError
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

func TestCreate_AcceptsOnlyATrackedFileInsideALibraryThatMatches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	good := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01.mkv"), "12345")
	untracked := e.write(filepath.Join(e.lib, "Show.S01E01.720p", "Show - S01E01.mkv"), "12345")
	stray := e.write(filepath.Join(e.outside, "secret.txt"), "12345")
	link := filepath.Join(e.lib, "link.mkv")
	if err := os.Symlink(stray, link); err != nil {
		t.Fatal(err)
	}
	sneaky := filepath.Join(e.lib, "sneaky")
	if err := os.Symlink(e.outside, sneaky); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		in   NewRequest
		want string // part of the refusal
	}{
		"not tracked by Pilot":         {NewRequest{Path: untracked, SizeBytes: 5}, "does not track this file"},
		"outside every library":        {NewRequest{Path: stray, SizeBytes: 5}, "not inside"},
		"a symlink":                    {NewRequest{Path: link, SizeBytes: 5}, "not an ordinary file"},
		"through a symlinked folder":   {NewRequest{Path: filepath.Join(sneaky, "secret.txt"), SizeBytes: 5}, "not inside"},
		"dot-dot out of the library":   {NewRequest{Path: e.lib + "/../elsewhere/secret.txt", SizeBytes: 5}, "plain absolute path"},
		"a relative path":              {NewRequest{Path: "Show - S01E01.mkv", SizeBytes: 5}, "plain absolute path"},
		"a folder":                     {NewRequest{Path: filepath.Dir(good), SizeBytes: 5}, "not an ordinary file"},
		"a file that is not there":     {NewRequest{Path: filepath.Join(e.lib, "nope.mkv"), SizeBytes: 5}, "not there"},
		"another size":                 {NewRequest{Path: good, SizeBytes: 6}, "changed"},
		"another modification time":    {NewRequest{Path: good, SizeBytes: 5, ModifiedAtNs: 1}, "changed"},
		"an unknown reason":            {NewRequest{Path: good, SizeBytes: 5, Reason: "because"}, "unknown reason"},
		"identical without the keeper": {NewRequest{Path: good, SizeBytes: 5, Reason: ReasonDuplicateIdentical}, "needs the path"},
		"keeping the file itself":      {NewRequest{Path: good, SizeBytes: 5, KeepPath: good}, "the file itself"},
		"a keeper outside the library": {NewRequest{Path: good, SizeBytes: 5, KeepPath: stray}, "copy to keep"},
	} {
		_, err := e.svc.Create(ctx, tc.in)
		if got := refused(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: refusal = %q (%v); want it to say %q", name, got, err, tc.want)
		}
	}
	if n, _ := e.svc.CountPending(ctx); n != 0 {
		t.Fatalf("%d requests stored by refused calls", n)
	}

	r, err := e.svc.Create(ctx, NewRequest{Path: good, SizeBytes: 5, Reason: ReasonDuplicateTitle, RequestedBy: "atlas"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusPending || r.EpisodeFileID == "" || r.EpisodeID != e.episode || r.SeriesTitle != seriesTitle ||
		r.SeasonNumber != 1 || r.EpisodeNumber != 1 || r.EpisodeTitle != "Episode 1" || !r.OnlyFile || r.LinkCount != 1 {
		t.Errorf("request = %+v; want pending, tied to S01E01 as its only file, one name", r)
	}
	if !exists(good) {
		t.Fatal("marking a file removed it")
	}
}

// Marking a waiting file again: the new request's details replace the
// old ones.
func TestCreate_MarkingAgainReplacesTheDetails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	keep := e.writeTracked(filepath.Join(e.lib, "b.mkv"), "12345")
	first, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, Reason: ReasonOther, Note: "old note", RequestedBy: "atlas"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, Reason: ReasonDuplicateIdentical, Note: "new note", KeepPath: keep, RequestedBy: "atlas"})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID {
		t.Errorf("marking again made request %q; want the waiting one, %q", again.ID, first.ID)
	}
	got, _ := e.svc.Get(ctx, first.ID)
	if got.Reason != ReasonDuplicateIdentical || got.Note != "new note" || got.KeepPath != keep {
		t.Errorf("request after marking again = reason %q note %q keep %q; want the new details", got.Reason, got.Note, got.KeepPath)
	}
	if n, _ := e.svc.CountPending(ctx); n != 1 {
		t.Errorf("pending = %d; want 1", n)
	}
}

// The copy to keep must be another file. A path that reaches the file
// itself through a symlinked folder would make "identical" true and
// remove the only copy.
func TestKeepPathThroughASymlinkIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	real := e.writeTracked(filepath.Join(e.lib, "A", "Show - S01E01.mkv"), "the only copy")
	if err := os.Symlink(filepath.Join(e.lib, "A"), filepath.Join(e.lib, "B")); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Create(ctx, NewRequest{
		Path: real, SizeBytes: 13, Reason: ReasonDuplicateIdentical, KeepPath: filepath.Join(e.lib, "B", "Show - S01E01.mkv"),
	})
	if got := refused(err); !strings.Contains(got, "same file") {
		t.Fatalf("refusal = %q (%v); want it refused as the same file", got, err)
	}

	// The same, when the folder turns into a symlink after marking.
	copyPath := e.writeTracked(filepath.Join(e.lib, "C", "Show - S01E01.mkv"), "the only copy")
	e.write(filepath.Join(e.lib, "D", "Show - S01E01.mkv"), "the only copy")
	r, err := e.svc.Create(ctx, NewRequest{
		Path: real, SizeBytes: 13, Reason: ReasonDuplicateIdentical, KeepPath: filepath.Join(e.lib, "D", "Show - S01E01.mkv"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(e.lib, "D")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.lib, "A"), filepath.Join(e.lib, "D")); err != nil {
		t.Fatal(err)
	}
	_, err = e.approve(r.ID)
	if got := refused(err); !strings.Contains(got, "same file") {
		t.Errorf("approval refusal = %q (%v); want it refused as the same file", got, err)
	}
	if !exists(real) || !exists(copyPath) {
		t.Fatal("a file was removed")
	}
}

// Two names of one file (hard links) are not refused: removing one name
// loses nothing. The request says how many names the file has.
func TestHardLinkedKeeperIsAllowed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a", "Show - S01E01.mkv"), "12345")
	keep := filepath.Join(e.lib, "b", "Show - S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, keep); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, Reason: ReasonDuplicateIdentical, KeepPath: keep})
	if err != nil {
		t.Fatal(err)
	}
	if r.LinkCount != 2 {
		t.Errorf("link count = %d; want 2", r.LinkCount)
	}
	got, err := e.approve(r.ID)
	if err != nil || got.Status != StatusRemoved {
		t.Fatalf("approve = %+v, %v", got, err)
	}
	if exists(path) || !exists(keep) {
		t.Errorf("file there = %v, keeper there = %v", exists(path), exists(keep))
	}
}

// With no recycle bin, nothing is removed, and the person is told to set
// one.
func TestApprove_NoRecycleBinIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.mm.st.RecycleBinPath = ""
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.approve(r.ID)
	if got := refused(err); !strings.Contains(got, "Settings") || !strings.Contains(got, "recycle bin") {
		t.Errorf("refusal = %q (%v); want it to point at the recycle bin setting", got, err)
	}
	if !exists(path) {
		t.Fatal("the file was removed with no recycle bin set")
	}
	got, _ := e.svc.Get(ctx, r.ID)
	if got.Status != StatusPending || !strings.Contains(got.LastError, "recycle bin") {
		t.Errorf("request = %+v; want pending, saying why", got)
	}
}

// An approved file goes to the bin, its record goes, the episode stays
// monitored, and what was removed is recorded with its release.
func TestApprove_MovesToBinAndRecordsIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	idx := "idx1"
	hash := "ABCDEF0123"
	grab, err := e.q.CreateGrabHistory(ctx, dbgen.CreateGrabHistoryParams{
		ID: "g1", SeriesID: "series-1", EpisodeID: &e.episode, SeasonNumber: ptr(int64(1)), IndexerID: &idx, ReleaseGuid: "guid-1", ReleaseTitle: "Show.S01E01.1080p.BluRay",
		Protocol: "torrent", Size: 999, ClientItemID: &hash, GrabbedAt: "2026-05-01T00:00:00Z", DownloadStatus: "completed",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := e.write(filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01.mkv"), "12345")
	e.track(path, &grab.ID)

	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, Reason: ReasonDuplicateTitle, Note: "worse copy", RequestedBy: "atlas"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.approve(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusRemoved || got.RemovedFileID == "" {
		t.Fatalf("request = %+v; want removed, with its record", got)
	}
	binPath := filepath.Join(e.bin, "Show (2022)", "Season 01", "Show - S01E01.mkv")
	if exists(path) || !exists(binPath) {
		t.Fatalf("file in library = %v, in bin = %v", exists(path), exists(binPath))
	}
	if files := e.filesOf(); len(files) != 0 {
		t.Errorf("episode still has %d file records", len(files))
	}
	if ep := e.episodeNow(); ep.HasFile || !ep.Monitored || ep.HeldSince == nil {
		t.Errorf("episode = has_file %v, monitored %v, held %v; want no file, still monitored, held", ep.HasFile, ep.Monitored, ep.HeldSince != nil)
	}

	rf, err := e.svc.GetRemoved(ctx, got.RemovedFileID)
	if err != nil {
		t.Fatal(err)
	}
	want := Release{Link: LinkRecorded, GrabID: "g1", Title: "Show.S01E01.1080p.BluRay", GUID: "guid-1", IndexerID: "idx1", Protocol: "torrent", Size: 999, ClientItemID: hash}
	if rf.Release != want {
		t.Errorf("release = %+v; want %+v", rf.Release, want)
	}
	if rf.State != StateInBin || rf.BinPath != binPath || rf.Path != path || rf.SeriesTitle != seriesTitle ||
		rf.SeriesID != "series-1" || rf.EpisodeID != e.episode || rf.SeasonNumber != 1 || rf.EpisodeNumber != 1 ||
		rf.EpisodeTitle != "Episode 1" || !strings.Contains(rf.QualityJSON, "1080p") || rf.RequestedBy != "atlas" ||
		rf.Note != "worse copy" || rf.Reason != ReasonDuplicateTitle {
		t.Errorf("removed file = %+v", rf)
	}

	if _, err := e.svc.Approve(ctx, r.ID); !errors.Is(err, ErrNotPending) {
		t.Errorf("approving twice: %v; want ErrNotPending", err)
	}
}

// A file whose import did not record its grab is tied to the last
// finished grab of its episode, or of a season pack of its season, before
// it was imported, and says it is a guess. Grabs of other episodes or
// seasons are not taken.
func TestApprove_GuessesTheRelease(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other := "ep-2"
	for _, g := range []dbgen.CreateGrabHistoryParams{
		{ID: "old", ReleaseTitle: "Show.S01E01.old", EpisodeID: &e.episode, GrabbedAt: "2026-01-01T00:00:00Z", DownloadStatus: "completed"},
		{ID: "used", ReleaseTitle: "Show.S01.1080p.WEB", GrabbedAt: "2026-05-01T00:00:00Z", DownloadStatus: "completed"}, // a season pack
		{ID: "neighbour", ReleaseTitle: "Show.S01E02", EpisodeID: &other, GrabbedAt: "2026-05-10T00:00:00Z", DownloadStatus: "completed"},
		{ID: "failed", ReleaseTitle: "Show.S01E01.failed", EpisodeID: &e.episode, GrabbedAt: "2026-05-15T00:00:00Z", DownloadStatus: "failed"},
		{ID: "season2", ReleaseTitle: "Show.S02.1080p", SeasonNumber: ptr(int64(2)), GrabbedAt: "2026-05-20T00:00:00Z", DownloadStatus: "completed"},
		{ID: "later", ReleaseTitle: "Show.S01E01.later", EpisodeID: &e.episode, GrabbedAt: "2026-07-01T00:00:00Z", DownloadStatus: "completed"},
	} {
		g.SeriesID, g.ReleaseGuid = "series-1", g.ID
		if g.SeasonNumber == nil {
			g.SeasonNumber = ptr(int64(1))
		}
		if _, err := e.q.CreateGrabHistory(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345") // imported 2026-06-01
	r, _ := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	got, err := e.approve(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	rf, _ := e.svc.GetRemoved(ctx, got.RemovedFileID)
	if rf.Release.Link != LinkGuessed || rf.Release.GrabID != "used" || !rf.Release.SeasonPack {
		t.Errorf("release = %+v; want a guess at grab \"used\", a season pack", rf.Release)
	}
}

// Approval does not depend on the request that started it: the HTTP
// request ends long before a large file is compared or moved.
func TestApprove_OutlivesTheCaller(t *testing.T) {
	e := newEnv(t)
	big := strings.Repeat("x", 3<<20)
	copyPath := e.writeTracked(filepath.Join(e.lib, "copy.mkv"), big)
	keep := e.writeTracked(filepath.Join(e.lib, "keep.mkv"), big)
	r, err := e.svc.Create(context.Background(), NewRequest{Path: copyPath, SizeBytes: int64(len(big)), Reason: ReasonDuplicateIdentical, KeepPath: keep})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	started, err := e.svc.Approve(ctx, r.ID)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != StatusChecking && started.Status != StatusRemoved {
		t.Errorf("status right after approval = %q; want checking", started.Status)
	}
	e.svc.running.Wait()

	got, _ := e.svc.Get(context.Background(), r.ID)
	if got.Status != StatusRemoved || got.LastError != "" {
		t.Fatalf("request = %+v; want removed", got)
	}
	if exists(copyPath) || !exists(keep) {
		t.Fatalf("copy there = %v, keeper there = %v; want only the keeper", exists(copyPath), exists(keep))
	}
}

// While a removal is under way the request can't be dismissed, approved
// again or replaced.
func TestApprove_BusyWhileChecking(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	r, _ := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if _, err := e.q.StartRemovalCheck(ctx, dbgen.StartRemovalCheckParams{CheckingSince: ptr("2026-12-13T00:00:00Z"), ID: r.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(ctx, r.ID); got.Status != StatusChecking {
		t.Errorf("status = %q; want checking", got.Status)
	}
	if err := e.svc.Dismiss(ctx, r.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("dismiss: %v; want ErrBusy", err)
	}
	if _, err := e.svc.Approve(ctx, r.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("approve: %v; want ErrBusy", err)
	}
	if _, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, Note: "again"}); !errors.Is(err, ErrBusy) {
		t.Errorf("mark again: %v; want ErrBusy", err)
	}

	// After a restart the request waits again, saying why.
	if err := e.svc.ClearInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(ctx, r.ID); got.Status != StatusPending || !strings.Contains(got.LastError, "stopped") {
		t.Errorf("after restart = %+v; want pending, saying Pilot stopped", got)
	}
}

// The request may be days old. What it says is checked again before
// anything is removed, and a refusal leaves the request open.
func TestApprove_ChecksAgain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	changed := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	r1, _ := e.svc.Create(ctx, NewRequest{Path: changed, SizeBytes: 5})
	e.write(changed, "a longer file")

	copyPath := e.writeTracked(filepath.Join(e.lib, "copy.mkv"), "same bytes")
	keep := e.writeTracked(filepath.Join(e.lib, "keep.mkv"), "same bytes")
	r2, _ := e.svc.Create(ctx, NewRequest{Path: copyPath, SizeBytes: 10, Reason: ReasonDuplicateIdentical, KeepPath: keep})
	e.write(keep, "SAME bytes") // same size, other content

	orphan := e.writeTracked(filepath.Join(e.lib, "orphan.mkv"), "12345")
	kept := e.write(filepath.Join(e.lib, "kept.mkv"), "abc")
	r3, _ := e.svc.Create(ctx, NewRequest{Path: orphan, SizeBytes: 5, Reason: ReasonDuplicateTitle, KeepPath: kept})
	if err := os.Remove(kept); err != nil {
		t.Fatal(err)
	}

	forgotten := e.writeTracked(filepath.Join(e.lib, "forgotten.mkv"), "12345")
	r4, _ := e.svc.Create(ctx, NewRequest{Path: forgotten, SizeBytes: 5})
	ef, _ := e.q.GetEpisodeFileByPath(ctx, forgotten)
	if err := e.q.DeleteEpisodeFile(ctx, ef.ID); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		id, path, want string
	}{
		"the file changed":            {r1.ID, changed, "changed"},
		"the copies are not the same": {r2.ID, copyPath, "not identical"},
		"the copy to keep is gone":    {r3.ID, orphan, "copy to keep is not usable"},
		"no longer tracked":           {r4.ID, forgotten, "does not track"},
	} {
		_, err := e.approve(tc.id)
		got, _ := e.svc.Get(ctx, tc.id)
		reason := refused(err)
		if reason == "" {
			reason = got.LastError // refused after the approval returned
		}
		if !strings.Contains(reason, tc.want) {
			t.Errorf("%s: refusal = %q (%v); want it to say %q", name, reason, err, tc.want)
		}
		if !exists(tc.path) {
			t.Errorf("%s: the file was removed", name)
		}
		if got.Status != StatusPending || got.LastError == "" {
			t.Errorf("%s: request = %+v; want still pending, with the reason", name, got)
		}
	}
}

func TestDismiss_KeepsTheFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	r, _ := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err := e.svc.Dismiss(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(ctx, r.ID); got.Status != StatusDismissed || !exists(path) {
		t.Errorf("request = %+v, file there = %v", got, exists(path))
	}
	if n, _ := e.svc.CountPending(ctx); n != 0 {
		t.Errorf("pending = %d; want 0", n)
	}
	// It can be marked afresh later.
	if again, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5}); err != nil || again.ID == r.ID {
		t.Errorf("marking again: %q, %v; want a new request", again.ID, err)
	}
	if _, err := e.svc.Approve(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

// removeOne marks and removes a tracked file and returns its record.
func (e *env) removeOne(path string) RemovedFile {
	e.t.Helper()
	ctx := context.Background()
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err != nil {
		e.t.Fatal(err)
	}
	got, err := e.approve(r.ID)
	if err != nil || got.Status != StatusRemoved {
		e.t.Fatalf("approve = %+v, %v", got, err)
	}
	rf, err := e.svc.GetRemoved(ctx, got.RemovedFileID)
	if err != nil {
		e.t.Fatal(err)
	}
	return rf
}

func (e *env) restore(id string) (RemovedFile, error) {
	e.t.Helper()
	_, err := e.svc.Restore(context.Background(), id)
	e.svc.running.Wait()
	if err != nil {
		return RemovedFile{}, err
	}
	return e.svc.GetRemoved(context.Background(), id)
}

func TestRestore_PutsTheFileAndItsRecordBack(t *testing.T) {
	e := newEnv(t)
	path := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01.mkv"), "12345")
	rf := e.removeOne(path)

	// Something new at the old place is never overwritten.
	e.write(path, "other")
	if _, err := e.restore(rf.ID); !strings.Contains(refused(err), "already at") {
		t.Fatalf("restore over a file: %v; want refused", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "other" { //nolint:gosec // test file
		t.Fatal("the file in the way was overwritten")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	got, err := e.restore(rf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateRestored || got.RestoredAt == nil || got.LastError != "" {
		t.Errorf("record = %+v; want restored", got)
	}
	if b, _ := os.ReadFile(path); string(b) != "12345" || exists(rf.BinPath) { //nolint:gosec // test file
		t.Errorf("content back = %q, still in bin = %v", b, exists(rf.BinPath))
	}
	files := e.filesOf()
	if len(files) != 1 || files[0].Path != path || !strings.Contains(files[0].QualityJson, "1080p") || files[0].ImportedAt != "2026-06-01T00:00:00Z" {
		t.Errorf("records after restore = %+v", files)
	}
	// Putting the file back is a person asking for the episode.
	if ep := e.episodeNow(); !ep.HasFile || ep.HeldSince != nil {
		t.Errorf("episode after restore = has_file %v, held %v; want a file, not held", ep.HasFile, ep.HeldSince != nil)
	}
	if _, err := e.restore(rf.ID); !errors.Is(err, ErrRestored) {
		t.Errorf("restoring twice: %v; want ErrRestored", err)
	}
}

func TestRestore_GoneFromTheBin(t *testing.T) {
	e := newEnv(t)
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	rf := e.removeOne(path)
	if err := os.Remove(rf.BinPath); err != nil {
		t.Fatal(err)
	}
	got, _ := e.svc.GetRemoved(context.Background(), rf.ID)
	if got.State != StateGone {
		t.Errorf("state = %q; want gone", got.State)
	}
	if _, err := e.restore(rf.ID); !strings.Contains(refused(err), "no longer in the recycle bin") {
		t.Errorf("restore: %v; want refused", err)
	}
}

func TestListRemoved_NewestFirst(t *testing.T) {
	e := newEnv(t)
	clock := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	a := e.removeOne(e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345"))
	b := e.removeOne(e.writeTracked(filepath.Join(e.lib, "b.mkv"), "12345"))
	list, err := e.svc.ListRemoved(context.Background(), 0)
	if err != nil || len(list) != 2 || list[0].ID != b.ID || list[1].ID != a.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
}
