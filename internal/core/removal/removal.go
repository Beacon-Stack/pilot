// Package removal holds requests to remove a file from a library, made
// by another Beacon app (Atlas) and decided by a person in Pilot.
//
// A request never removes anything by itself. It waits until someone
// approves it, and even then the file goes only if Pilot tracks it, it
// still lies inside a library folder and is still the file the request
// described. An approved file is moved to the recycle bin, never deleted,
// and a record of it is kept so it can be put back or downloaded again.
package removal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/pilot/internal/core/dbutil"
	"github.com/beacon-stack/pilot/internal/core/recyclebin"
	"github.com/beacon-stack/pilot/internal/core/show"
	dbgen "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/parser"
)

// Statuses of a request. StatusChecking is not stored: it is a pending
// request whose removal is under way.
const (
	StatusPending   = "pending"
	StatusChecking  = "checking"
	StatusRemoved   = "removed"
	StatusDismissed = "dismissed"
)

// Reasons a file was marked.
const (
	ReasonDuplicateTitle     = "duplicate_title"     // another file is the same episode
	ReasonDuplicateIdentical = "duplicate_identical" // another file has the same bytes
	ReasonOther              = "other"
)

var (
	// ErrNotFound is returned for an unknown request or record id.
	ErrNotFound = errors.New("not found")
	// ErrNotPending is returned when a request was already decided.
	ErrNotPending = errors.New("this request was already decided")
	// ErrBusy is returned while the file of a request or record is being
	// moved.
	ErrBusy = errors.New("this file is being moved right now; wait for it to finish")
	// ErrRestored is returned for a record whose file was already put back.
	ErrRestored = errors.New("this file was already put back")
)

// MaxAlsoPaths caps how many other names of a file one request removes.
const MaxAlsoPaths = 8

// noBin is the refusal when there is nowhere to move a file to.
const noBin = "no recycle bin folder is set. Set one in Settings > Media Management first: Pilot moves removed files there and never deletes them outright"

// RefusedError says why a request was not accepted, or why an approved
// one was not carried out. Its text is meant for a person.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(format string, args ...any) error {
	return &RefusedError{Reason: fmt.Sprintf(format, args...)}
}

// Request is one file marked for removal.
type Request struct {
	ID           string
	Path         string
	SizeBytes    int64
	ModifiedAtNs int64
	Reason       string
	Note         string
	KeepPath     string
	// AlsoPaths are other names of the file (hard links) inside the
	// libraries, removed with it.
	AlsoPaths   []string
	RequestedBy string
	Status      string // StatusPending, StatusChecking, StatusRemoved or StatusDismissed
	LastError   string
	CreatedAt   time.Time
	ResolvedAt  *time.Time

	// What Pilot knows of the file now. OnlyFile is true when it is the
	// episode's one file: removing it leaves the episode without any.
	EpisodeFileID string
	EpisodeID     string
	SeriesID      string
	SeriesTitle   string
	SeasonNumber  int
	EpisodeNumber int
	EpisodeTitle  string
	OnlyFile      bool
	// LinkCount is how many names the file has on disk (hard links); 0
	// when it could not be read.
	LinkCount int64
	// NamesElsewhere is how many of those names the request does not
	// remove (LinkCount - 1 - len(AlsoPaths), never below 0): usually the
	// download still being seeded. Above 0, removing the file frees no
	// space until those names are gone too.
	NamesElsewhere int64
	// RemovedFileID is the record of the removed file, once removed.
	RemovedFileID string
}

// NewRequest is what a requester sends.
type NewRequest struct {
	Path         string
	SizeBytes    int64
	ModifiedAtNs int64 // 0 when not known
	Reason       string
	Note         string
	KeepPath     string
	AlsoPaths    []string // other names of the file inside the libraries, removed with it
	RequestedBy  string
}

// Bin is the recycle bin.
type Bin interface {
	Folder(ctx context.Context) (string, error)
	Recycle(ctx context.Context, path, libraryRoot string) (string, error)
	Restore(ctx context.Context, binPath, dest string) error
}

// Files drops and remakes Pilot's records of episode files.
type Files interface {
	DeleteFileWith(ctx context.Context, fileID string, opts show.DeleteFileOptions) error
	RestoreFile(ctx context.Context, f show.RestoredFile) (string, error)
}

// Config is what the service needs.
type Config struct {
	Queries dbgen.Querier
	// Roots returns the library folders; a file outside all of them is
	// never accepted, removed or put back.
	Roots  func(ctx context.Context) ([]string, error)
	Bin    Bin
	Files  Files
	Logger *slog.Logger
}

// Service stores requests and carries out the approved ones.
type Service struct {
	q      dbgen.Querier
	roots  func(ctx context.Context) ([]string, error)
	bin    Bin
	files  Files
	logger *slog.Logger
	now    func() time.Time
	// running counts moves under way, which outlive the request that
	// started them.
	running sync.WaitGroup
}

// NewService builds the service.
func NewService(c Config) *Service {
	logger := c.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Service{q: c.Queries, roots: c.Roots, bin: c.Bin, files: c.Files, logger: logger, now: time.Now}
}

// ClearInterrupted puts back to waiting any removal or restore that was
// under way when Pilot stopped. Call it once at startup.
func (s *Service) ClearInterrupted(ctx context.Context) error {
	if err := s.q.ClearRemovalChecks(ctx); err != nil {
		return err
	}
	return s.q.ClearRestores(ctx)
}

// Create accepts a request after checking it. Marking a file that
// already waits updates the waiting request with the new details.
func (s *Service) Create(ctx context.Context, in NewRequest) (Request, error) {
	switch in.Reason {
	case "":
		in.Reason = ReasonOther
	case ReasonDuplicateTitle, ReasonDuplicateIdentical, ReasonOther:
	default:
		return Request{}, refuse("unknown reason %q", in.Reason)
	}
	if in.Reason == ReasonDuplicateIdentical && in.KeepPath == "" {
		return Request{}, refuse("an identical copy needs the path of the copy that is kept")
	}
	real, err := s.check(ctx, in.Path, in.SizeBytes, in.ModifiedAtNs)
	if err != nil {
		return Request{}, err
	}
	if _, err := s.tracked(ctx, in.Path, real); err != nil {
		return Request{}, err
	}
	var keepReal string
	if in.KeepPath != "" {
		if keepReal, err = s.checkKeep(ctx, in.Path, real, in.KeepPath); err != nil {
			return Request{}, err
		}
	}
	if _, err := s.checkAlso(ctx, in.Path, real, keepReal, in.AlsoPaths); err != nil {
		return Request{}, err
	}

	if row, err := s.q.GetPendingRemovalRequestByPath(ctx, in.Path); err == nil {
		return s.update(ctx, row, in)
	}
	row, err := s.q.CreateRemovalRequest(ctx, dbgen.CreateRemovalRequestParams{
		ID: uuid.NewString(), Path: in.Path, SizeBytes: in.SizeBytes, ModifiedAtNs: in.ModifiedAtNs,
		Reason: in.Reason, Note: in.Note, KeepPath: in.KeepPath, AlsoPaths: encodePaths(in.AlsoPaths),
		RequestedBy: in.RequestedBy, CreatedAt: s.now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		if dbutil.IsUniqueViolation(err) {
			if row, err := s.q.GetPendingRemovalRequestByPath(ctx, in.Path); err == nil {
				return s.update(ctx, row, in)
			}
		}
		return Request{}, fmt.Errorf("storing removal request: %w", err)
	}
	return s.describe(ctx, row), nil
}

// update replaces a waiting request's details with a new request's.
func (s *Service) update(ctx context.Context, row dbgen.RemovalRequest, in NewRequest) (Request, error) {
	if row.CheckingSince != nil {
		return Request{}, ErrBusy
	}
	updated, err := s.q.UpdatePendingRemovalRequest(ctx, dbgen.UpdatePendingRemovalRequestParams{
		SizeBytes: in.SizeBytes, ModifiedAtNs: in.ModifiedAtNs, Reason: in.Reason, Note: in.Note,
		KeepPath: in.KeepPath, AlsoPaths: encodePaths(in.AlsoPaths), RequestedBy: in.RequestedBy, ID: row.ID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrBusy // claimed for removal, or decided, just now
	}
	if err != nil {
		return Request{}, fmt.Errorf("updating removal request: %w", err)
	}
	return s.describe(ctx, updated), nil
}

// Get returns one request.
func (s *Service) Get(ctx context.Context, id string) (Request, error) {
	row, err := s.q.GetRemovalRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, fmt.Errorf("reading removal request: %w", err)
	}
	return s.describe(ctx, row), nil
}

// List returns the requests with one stored status, newest first. Pending
// includes the ones being removed.
func (s *Service) List(ctx context.Context, status string, limit int) ([]Request, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.q.ListRemovalRequestsByStatus(ctx, dbgen.ListRemovalRequestsByStatusParams{Status: status, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("listing removal requests: %w", err)
	}
	out := make([]Request, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.describe(ctx, row))
	}
	return out, nil
}

// CountPending returns how many requests wait for a decision.
func (s *Service) CountPending(ctx context.Context) (int64, error) {
	return s.q.CountPendingRemovalRequests(ctx)
}

// Dismiss closes a request without touching the file.
func (s *Service) Dismiss(ctx context.Context, id string) error {
	row, err := s.pending(ctx, id)
	if err != nil {
		return err
	}
	if row.CheckingSince != nil {
		return ErrBusy
	}
	return s.resolve(ctx, id, StatusDismissed)
}

// Approve starts carrying out a request: the file is checked again and
// moved to the recycle bin. What can be checked quickly is checked
// before it returns, and a *RefusedError says why the file was left
// alone. The rest (comparing an identical copy in full, and the move,
// which copies when the bin is on another filesystem) runs after it
// returns and does not depend on ctx staying alive; meanwhile the
// request's status is StatusChecking, and it ends removed, or pending
// with LastError saying why not.
func (s *Service) Approve(ctx context.Context, id string) (Request, error) {
	row, err := s.pending(ctx, id)
	if err != nil {
		return Request{}, err
	}
	if row.CheckingSince != nil {
		return Request{}, ErrBusy
	}
	if err := s.precheck(ctx, row); err != nil {
		s.recordRefusal(ctx, id, err)
		return Request{}, err
	}
	n, err := s.q.StartRemovalCheck(ctx, dbgen.StartRemovalCheckParams{CheckingSince: ptr(s.stamp()), ID: id})
	if err != nil {
		return Request{}, fmt.Errorf("starting the removal: %w", err)
	}
	if n == 0 {
		return Request{}, ErrBusy
	}
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		s.carryOut(context.WithoutCancel(ctx), id)
	}()
	return s.Get(ctx, id)
}

func (s *Service) recordRefusal(ctx context.Context, id string, err error) {
	var refused *RefusedError
	if errors.As(err, &refused) {
		_ = s.q.SetRemovalRequestError(ctx, dbgen.SetRemovalRequestErrorParams{LastError: refused.Reason, ID: id})
	}
}

// carryOut finishes an approved request and records how it ended.
func (s *Service) carryOut(ctx context.Context, id string) {
	row, err := s.q.GetRemovalRequest(ctx, id)
	if err == nil {
		err = s.remove(ctx, row)
	}
	if err == nil {
		return
	}
	reason := err.Error()
	var refused *RefusedError
	if !errors.As(err, &refused) {
		s.logger.ErrorContext(ctx, "removal request failed", "id", id, "error", err)
		reason = "something went wrong: " + reason
	}
	if ferr := s.q.FailRemovalCheck(ctx, dbgen.FailRemovalCheckParams{LastError: reason, ID: id}); ferr != nil {
		s.logger.ErrorContext(ctx, "could not record why a removal failed", "id", id, "error", ferr)
	}
}

// precheck is everything about a request that can be checked quickly.
func (s *Service) precheck(ctx context.Context, row dbgen.RemovalRequest) error {
	_, err := s.checked(ctx, row)
	return err
}

// target is a request's file as found on disk and in Pilot.
type target struct {
	real     string // real path of the file
	root     string // real path of its library folder
	keepReal string // real path of the copy kept, when there is one
	file     dbgen.EpisodeFile
	also     []otherName
}

// otherName is another name of a request's file (a hard link) inside the
// libraries, removed with it.
type otherName struct {
	path string
	real string
}

// checked checks everything about a request but the content of an
// identical copy. The request may be days old, so nothing it says is
// taken on trust.
func (s *Service) checked(ctx context.Context, row dbgen.RemovalRequest) (target, error) {
	var t target
	folder, err := s.bin.Folder(ctx)
	if err != nil {
		return t, err
	}
	if folder == "" {
		return t, refuse("%s", noBin)
	}
	if t.real, err = s.check(ctx, row.Path, row.SizeBytes, row.ModifiedAtNs); err != nil {
		return t, err
	}
	if t.file, err = s.tracked(ctx, row.Path, t.real); err != nil {
		return t, err
	}
	if row.KeepPath != "" {
		if t.keepReal, err = s.checkKeep(ctx, row.Path, t.real, row.KeepPath); err != nil {
			return t, err
		}
	}
	if t.also, err = s.checkAlso(ctx, row.Path, t.real, t.keepReal, decodePaths(row.AlsoPaths)); err != nil {
		return t, err
	}
	if t.root, err = s.rootOf(ctx, t.real); err != nil {
		return t, refuse("%s", err)
	}
	return t, nil
}

// remove carries out a request: the file goes to the recycle bin, then
// its other names go, its records are dropped (the episode keeps its
// monitored flag, and is held when this was its last file) and what was
// removed is recorded.
func (s *Service) remove(ctx context.Context, row dbgen.RemovalRequest) error {
	t, err := s.checked(ctx, row)
	if err != nil {
		return err
	}
	// The file as it is now: its other names are removed only while they
	// are still this file. A move within one filesystem keeps it; a copy
	// to another leaves it to the other names.
	orig, err := os.Stat(t.real)
	if err != nil {
		return refuse("the file could not be examined: %s", reasonOf(err))
	}
	if row.Reason == ReasonDuplicateIdentical {
		same, err := sameContent(ctx, t.real, t.keepReal)
		if err != nil {
			return refuse("the two files could not be compared: %s", err)
		}
		if !same {
			return refuse("the two files are not identical after all, so nothing was removed")
		}
		// Comparing a large file takes a while; it must still be the
		// file that was compared.
		if _, err := s.check(ctx, row.Path, row.SizeBytes, row.ModifiedAtNs); err != nil {
			return err
		}
	}

	binPath, err := s.bin.Recycle(ctx, t.real, t.root)
	if errors.Is(err, recyclebin.ErrNoBin) {
		return refuse("%s", noBin)
	}
	if err != nil {
		return refuse("the file could not be moved to the recycle bin: %s", reasonOf(err))
	}
	s.logger.InfoContext(ctx, "file moved to the recycle bin on request",
		"path", row.Path, "recycled_to", binPath, "requested_by", row.RequestedBy, "reason", row.Reason)

	// The file has moved: from here on nothing is refused, so the request
	// is closed whatever happens to the other names and the records.
	removed, warnings := s.removeOtherNames(ctx, t.also, orig)
	if err := s.record(ctx, row, t.file, binPath, removed, strings.Join(warnings, "; ")); err != nil {
		s.logger.ErrorContext(ctx, "file moved to the recycle bin, but the record of it could not be stored",
			"path", row.Path, "recycled_to", binPath, "error", err)
	}
	// The file is gone from the library already; only the records go.
	opts := show.DeleteFileOptions{Hold: true}
	if err := s.files.DeleteFileWith(ctx, t.file.ID, opts); err != nil {
		// The next library scan finds the file missing.
		s.logger.WarnContext(ctx, "file moved to the recycle bin, but its record could not be dropped",
			"path", row.Path, "error", err)
	}
	for _, p := range removed {
		mf, err := s.recordOf(ctx, p)
		if err != nil {
			continue // most other names have no record
		}
		if err := s.files.DeleteFileWith(ctx, mf.ID, opts); err != nil {
			s.logger.WarnContext(ctx, "other name removed, but its record could not be dropped", "path", p, "error", err)
		}
	}
	return s.resolve(ctx, row.ID, StatusRemoved)
}

// removeOtherNames removes the other names of a file that is now in the
// recycle bin. A name that is no longer that file, or cannot be removed,
// is left and reported. It returns the names removed.
func (s *Service) removeOtherNames(ctx context.Context, also []otherName, orig os.FileInfo) ([]string, []string) {
	var removed, warnings []string
	for _, a := range also {
		info, err := os.Lstat(a.real)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(orig, info) {
			warnings = append(warnings, a.path+" was left: it is no longer the same file")
			continue
		}
		if err := os.Remove(a.real); err != nil {
			warnings = append(warnings, a.path+" could not be removed: "+reasonOf(err))
			continue
		}
		s.logger.InfoContext(ctx, "other name of a removed file removed", "path", a.path)
		removed = append(removed, a.path)
	}
	return removed, warnings
}

// recordOf returns Pilot's record of a file by its path or real path.
func (s *Service) recordOf(ctx context.Context, path string) (dbgen.EpisodeFile, error) {
	ef, err := s.q.GetEpisodeFileByPath(ctx, path)
	if err == nil {
		return ef, nil
	}
	if real, rerr := filepath.EvalSymlinks(path); rerr == nil && real != path {
		return s.q.GetEpisodeFileByPath(ctx, real)
	}
	return ef, err
}

// record stores what was removed, with the release it came from where
// that can be told.
func (s *Service) record(ctx context.Context, row dbgen.RemovalRequest, f dbgen.EpisodeFile, binPath string, also []string, warning string) error {
	p := dbgen.CreateRemovedFileParams{
		ID: uuid.NewString(), RemovalRequestID: row.ID, Path: row.Path, SizeBytes: f.SizeBytes,
		SeriesID: ptr(f.SeriesID), EpisodeID: ptr(f.EpisodeID), QualityJson: f.QualityJson,
		ImportedAt: f.ImportedAt, BinPath: binPath, RemovedAt: s.stamp(), RequestedBy: row.RequestedBy,
		Reason: row.Reason, Note: row.Note, AlsoPaths: encodePaths(also), Warning: warning,
	}
	if sr, err := s.q.GetSeries(ctx, f.SeriesID); err == nil {
		p.SeriesTitle = sr.Title
	}
	if ep, err := s.q.GetEpisode(ctx, f.EpisodeID); err == nil {
		p.SeasonNumber, p.EpisodeNumber, p.EpisodeTitle = ep.SeasonNumber, ep.EpisodeNumber, ep.Title
	}
	if link, g, ok := s.releaseOf(ctx, f); ok {
		p.ReleaseLink, p.GrabID = link, ptr(g.ID)
		p.ReleaseTitle, p.ReleaseGuid, p.IndexerID = g.ReleaseTitle, g.ReleaseGuid, g.IndexerID
		p.Protocol, p.ReleaseSize = g.Protocol, g.Size
		p.ClientItemID = dbutil.NullStringValue(g.ClientItemID)
		p.ReleaseSeasonPack = IsSeasonPack(g)
	}
	_, err := s.q.CreateRemovedFile(ctx, p)
	return err
}

// IsSeasonPack reports whether a grab was of a season pack: one release
// holding many episodes. Grabbed again, it would bring them all back.
func IsSeasonPack(g dbgen.GrabHistory) bool {
	info := parser.Parse(g.ReleaseTitle).EpisodeInfo
	if info.IsSeasonPack {
		return true
	}
	// A grab for a whole season records no episode. One whose title names
	// no episode is taken for a pack: grabbing it again could bring back
	// more than one episode.
	return (g.EpisodeID == nil || *g.EpisodeID == "") && len(info.Episodes) == 0
}

// Release links.
const (
	LinkRecorded = "recorded" // the import recorded the grab
	LinkGuessed  = "guessed"  // the episode's last finished grab before the import
)

// releaseOf finds the grab a file was downloaded by. Imports record it;
// for a file imported before they did, or found by a library scan, the
// last finished grab of the episode, or of a season pack of its season,
// before the file was imported is taken, which is a guess: the file may
// have come from somewhere else.
func (s *Service) releaseOf(ctx context.Context, f dbgen.EpisodeFile) (string, dbgen.GrabHistory, bool) {
	if f.GrabID != nil {
		if g, err := s.q.GetGrabByID(ctx, *f.GrabID); err == nil {
			return LinkRecorded, g, true
		}
	}
	ep, err := s.q.GetEpisode(ctx, f.EpisodeID)
	if err != nil {
		return "", dbgen.GrabHistory{}, false
	}
	g, err := s.q.GetLastCompletedGrabForEpisodeBefore(ctx, dbgen.GetLastCompletedGrabForEpisodeBeforeParams{
		SeriesID: f.SeriesID, Before: f.ImportedAt, EpisodeID: ptr(f.EpisodeID), SeasonNumber: ptr(ep.SeasonNumber),
	})
	if err != nil {
		return "", g, false
	}
	return LinkGuessed, g, true
}

func (s *Service) pending(ctx context.Context, id string) (dbgen.RemovalRequest, error) {
	row, err := s.q.GetRemovalRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("reading removal request: %w", err)
	}
	if row.Status != StatusPending {
		return row, ErrNotPending
	}
	return row, nil
}

func (s *Service) resolve(ctx context.Context, id, status string) error {
	n, err := s.q.ResolveRemovalRequest(ctx, dbgen.ResolveRemovalRequestParams{Status: status, ResolvedAt: ptr(s.stamp()), ID: id})
	if err != nil {
		return fmt.Errorf("closing removal request: %w", err)
	}
	if n == 0 {
		return ErrNotPending
	}
	return nil
}

// check refuses a path that is not a plain file inside a library folder,
// or that is no longer the file a request described. It returns the
// file's real path.
func (s *Service) check(ctx context.Context, path string, size, mtimeNs int64) (string, error) {
	real, err := s.inLibrary(ctx, path)
	if err != nil {
		return "", refuse("%s", err)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return "", refuse("the file could not be examined: %s", reasonOf(err))
	}
	if info.Size() != size || (mtimeNs != 0 && info.ModTime().UnixNano() != mtimeNs) {
		return "", refuse("the file has changed since it was marked")
	}
	return real, nil
}

// tracked returns Pilot's record of a file, looked up by the path given
// and by its real path. Pilot removes only files it tracks.
func (s *Service) tracked(ctx context.Context, path, real string) (dbgen.EpisodeFile, error) {
	for _, p := range []string{path, real} {
		ef, err := s.q.GetEpisodeFileByPath(ctx, p)
		if err == nil {
			return ef, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return ef, fmt.Errorf("looking up the file: %w", err)
		}
	}
	return dbgen.EpisodeFile{}, refuse("Pilot does not track this file, so it does not remove it")
}

// checkKeep checks the copy that is kept and returns its real path. It
// must be another file: a path that leads, through a symbolic link, to
// the file itself would leave no copy at all. Two names of one file
// (hard links) are allowed: removing one loses nothing.
func (s *Service) checkKeep(ctx context.Context, path, real, keep string) (string, error) {
	if filepath.Clean(keep) == filepath.Clean(path) {
		return "", refuse("the copy to keep is the file itself")
	}
	keepReal, err := s.inLibrary(ctx, keep)
	if err != nil {
		return "", refuse("the copy to keep is not usable (%s), so this one was not removed", err)
	}
	if keepReal == real {
		return "", refuse("the copy to keep is this same file, reached through a symbolic link, so removing it would leave no copy")
	}
	return keepReal, nil
}

// checkAlso checks the other names a request removes with its file: each
// must be a plain file inside a library folder, and the same file as the
// request's (the same inode, compared on real paths), but not the file's
// own name, nor the copy to keep.
func (s *Service) checkAlso(ctx context.Context, path, real, keepReal string, also []string) ([]otherName, error) {
	if len(also) > MaxAlsoPaths {
		return nil, refuse("at most %d other names can be removed with a file", MaxAlsoPaths)
	}
	if len(also) == 0 {
		return nil, nil
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, refuse("the file could not be examined: %s", reasonOf(err))
	}
	seen := map[string]bool{real: true}
	out := make([]otherName, 0, len(also))
	for _, a := range also {
		if filepath.Clean(a) == filepath.Clean(path) {
			return nil, refuse("%s is the file itself, not another name of it", a)
		}
		aReal, err := s.inLibrary(ctx, a)
		if err != nil {
			return nil, refuse("%s cannot be removed with the file: %s", a, err)
		}
		if keepReal != "" && aReal == keepReal {
			return nil, refuse("%s is the copy to keep", a)
		}
		if seen[aReal] {
			return nil, refuse("%s is named twice, or is the file itself reached through a symbolic link", a)
		}
		seen[aReal] = true
		aInfo, err := os.Lstat(aReal)
		if err != nil {
			return nil, refuse("%s could not be examined: %s", a, reasonOf(err))
		}
		if !os.SameFile(info, aInfo) {
			return nil, refuse("%s is not another name of the same file (a hard link), so nothing was removed", a)
		}
		out = append(out, otherName{path: a, real: aReal})
	}
	return out, nil
}

func encodePaths(paths []string) string {
	if len(paths) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(paths)
	return string(b)
}

func decodePaths(s string) []string {
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// inLibrary returns the real path of a plain file that lies inside a
// library folder, or an error saying why path is not one. The comparison
// is made on real paths, so a symlink cannot lead out of the library.
func (s *Service) inLibrary(ctx context.Context, path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("the path is not a plain absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("the file is not there: %s", reasonOf(err))
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the path is not an ordinary file")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("the path could not be followed: %s", reasonOf(err))
	}
	if _, err := s.rootOf(ctx, real); err != nil {
		return "", err
	}
	return real, nil
}

// rootOf returns the real path of the library folder a real path lies in.
func (s *Service) rootOf(ctx context.Context, real string) (string, error) {
	roots, err := s.roots(ctx)
	if err != nil {
		return "", fmt.Errorf("the library folders could not be read: %w", err)
	}
	for _, root := range roots {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil || realRoot == string(filepath.Separator) {
			continue
		}
		if strings.HasPrefix(real, realRoot+string(filepath.Separator)) {
			return realRoot, nil
		}
	}
	return "", errors.New("the file is not inside one of Pilot's library folders")
}

// describe adds what Pilot knows of the file now.
func (s *Service) describe(ctx context.Context, row dbgen.RemovalRequest) Request {
	r := Request{
		ID: row.ID, Path: row.Path, SizeBytes: row.SizeBytes, ModifiedAtNs: row.ModifiedAtNs, Reason: row.Reason,
		Note: row.Note, KeepPath: row.KeepPath, AlsoPaths: decodePaths(row.AlsoPaths), RequestedBy: row.RequestedBy,
		Status: row.Status, LastError: row.LastError,
	}
	if r.Status == StatusPending && row.CheckingSince != nil {
		r.Status = StatusChecking
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339, row.CreatedAt)
	if row.ResolvedAt != nil {
		if t, err := time.Parse(time.RFC3339, *row.ResolvedAt); err == nil {
			r.ResolvedAt = &t
		}
	}
	if row.Status == StatusRemoved {
		if rf, err := s.q.GetRemovedFileByRequest(ctx, row.ID); err == nil {
			r.RemovedFileID = rf.ID
			if rf.EpisodeID != nil {
				r.EpisodeID = *rf.EpisodeID
			}
			if rf.SeriesID != nil {
				r.SeriesID = *rf.SeriesID
			}
			r.SeriesTitle, r.EpisodeTitle = rf.SeriesTitle, rf.EpisodeTitle
			r.SeasonNumber, r.EpisodeNumber = int(rf.SeasonNumber), int(rf.EpisodeNumber)
		}
		return r
	}
	r.LinkCount = linkCount(row.Path)
	if n := r.LinkCount - 1 - int64(len(r.AlsoPaths)); n > 0 {
		r.NamesElsewhere = n
	}
	ef, err := s.q.GetEpisodeFileByPath(ctx, row.Path)
	if err != nil {
		return r
	}
	r.EpisodeFileID, r.EpisodeID, r.SeriesID = ef.ID, ef.EpisodeID, ef.SeriesID
	if sr, err := s.q.GetSeries(ctx, ef.SeriesID); err == nil {
		r.SeriesTitle = sr.Title
	}
	if ep, err := s.q.GetEpisode(ctx, ef.EpisodeID); err == nil {
		r.SeasonNumber, r.EpisodeNumber, r.EpisodeTitle = int(ep.SeasonNumber), int(ep.EpisodeNumber), ep.Title
	}
	if files, err := s.q.ListEpisodeFilesByEpisodeID(ctx, ef.EpisodeID); err == nil {
		r.OnlyFile = len(files) == 1
	}
	return r
}

// linkCount returns how many names the file at path has, or 0.
func linkCount(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Nlink) //nolint:gosec,unconvert // Nlink is uint16 on darwin, uint64 on linux
	}
	return 0
}

func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339) }

func ptr[T any](v T) *T { return &v }

// reasonOf returns a file-system error without the path.
func reasonOf(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err.Error()
	}
	return err.Error()
}

// sameContent reports whether two files hold the same bytes, reading
// both in full.
func sameContent(ctx context.Context, a, b string) (bool, error) {
	fa, err := os.Open(a) //nolint:gosec // both paths were checked to lie inside a library folder
	if err != nil {
		return false, errors.New(reasonOf(err))
	}
	defer fa.Close()
	fb, err := os.Open(b) //nolint:gosec // as above
	if err != nil {
		return false, errors.New(reasonOf(err))
	}
	defer fb.Close()
	ia, errA := fa.Stat()
	ib, errB := fb.Stat()
	if errA != nil || errB != nil {
		return false, errors.New("could not be examined")
	}
	if os.SameFile(ia, ib) {
		// Two names of one file (hard links): removing one frees nothing
		// and loses nothing. The same name reached through a symlink
		// never gets here; checkKeep refuses it.
		return true, nil
	}
	if ia.Size() != ib.Size() {
		return false, nil
	}
	const chunk = 1 << 20
	ba, bb := make([]byte, chunk), make([]byte, chunk)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		na, errA := io.ReadFull(fa, ba)
		nb, errB := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		endA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		endB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if endA && endB {
			return true, nil
		}
		if errA != nil && !endA {
			return false, errors.New(reasonOf(errA))
		}
		if errB != nil && !endB {
			return false, errors.New(reasonOf(errB))
		}
	}
}
