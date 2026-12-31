// Package health finds problems that stop Pilot from working: library
// folders that are missing or low on space, and download clients or
// indexers that are missing or unreachable. Like Sonarr's System > Status
// health list.
//
// Library checks are local and cheap, so they run on every Report.
// Connectivity checks call each enabled client and indexer, so they run on
// a schedule (and on demand) and Report returns the last result.
package health

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/diskspace"
	"github.com/beacon-stack/pilot/internal/failing"
)

// Level is how serious an issue is.
type Level string

const (
	// LevelWarning means something may go wrong soon or for some items.
	LevelWarning Level = "warning"
	// LevelError means something is broken now.
	LevelError Level = "error"
)

// Source groups issues by what they are about.
const (
	SourceLibrary        = "library"
	SourceDownloadClient = "download_client"
	SourceIndexer        = "indexer"
)

// Issue is one problem.
type Issue struct {
	Source  string `json:"source"`
	Level   Level  `json:"level"`
	Message string `json:"message"`
}

// Report is the current list of issues.
type Report struct {
	Issues []Issue
	// ConnectivityCheckedAt is when clients and indexers were last tested.
	ConnectivityCheckedAt time.Time
	// Targets is how each enabled client and indexer did in that test.
	Targets []Target
}

// Target is one download client or indexer that was tested.
type Target struct {
	Source    string // SourceDownloadClient or SourceIndexer
	ID        string
	Reachable bool
}

// Lister is the part of the downloader and indexer services health uses.
type Lister[T any] interface {
	List(ctx context.Context) ([]T, error)
	Test(ctx context.Context, id string) error
}

// testTimeout bounds one connectivity test.
const testTimeout = 15 * time.Second

// Service runs health checks.
type Service struct {
	q        db.Querier
	clients  Lister[downloader.Config]
	indexers Lister[indexer.Config]
	free     func(path string) (uint64, error)
	now      func() time.Time

	mu        sync.Mutex
	conn      []Issue
	targets   []Target
	checkedAt time.Time
	running   chan struct{} // closed when the running check ends; nil when idle

	failing *failing.Tracker // says when a check goes bad and when it recovers; nil until SetLogger
}

// NewService creates a Service.
func NewService(q db.Querier, clients Lister[downloader.Config], indexers Lister[indexer.Config]) *Service {
	return &Service{q: q, clients: clients, indexers: indexers, free: diskspace.Free, now: time.Now}
}

// SetLogger makes the checks log when something goes bad and when it
// recovers. A check that finds the same as before logs nothing new.
func (s *Service) SetLogger(logger *slog.Logger) { s.failing = failing.New(logger) }

// Report returns library issues (checked now) plus the last connectivity
// result. If connectivity was never checked, it is checked first.
func (s *Service) Report(ctx context.Context) Report {
	s.mu.Lock()
	never := s.checkedAt.IsZero()
	s.mu.Unlock()
	if never {
		s.CheckConnectivity(ctx)
	}
	return s.Latest(ctx)
}

// Latest is Report without the first connectivity check: when none has
// run yet, ConnectivityCheckedAt is zero.
func (s *Service) Latest(ctx context.Context) Report {
	s.mu.Lock()
	conn := append([]Issue(nil), s.conn...)
	targets := append([]Target(nil), s.targets...)
	at := s.checkedAt
	s.mu.Unlock()

	issues := append(s.libraryIssues(ctx), conn...)
	sortIssues(issues)
	return Report{Issues: issues, ConnectivityCheckedAt: at, Targets: targets}
}

// CheckConnectivity tests every enabled download client and indexer and
// stores the result. Concurrent calls share one run.
func (s *Service) CheckConnectivity(ctx context.Context) {
	s.mu.Lock()
	if s.running != nil {
		done := s.running
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	s.running = done
	s.mu.Unlock()

	clientIssues, targets := checkAll(ctx, s.failing, s.clients, SourceDownloadClient, "download client",
		func(c downloader.Config) (string, string, bool) { return c.ID, c.Name, c.Enabled },
		"No download client is enabled, so nothing can be downloaded.")
	indexerIssues, indexers := checkAll(ctx, s.failing, s.indexers, SourceIndexer, "indexer",
		func(c indexer.Config) (string, string, bool) { return c.ID, c.Name, c.Enabled },
		"No indexer is enabled, so Pilot can't find releases.")

	s.mu.Lock()
	s.conn = append(clientIssues, indexerIssues...)
	s.targets = append(targets, indexers...)
	s.checkedAt = s.now()
	s.running = nil
	s.mu.Unlock()
	close(done)
}

// checkAll lists the configs, reports none enabled, and tests the
// enabled ones in parallel.
func checkAll[T any](ctx context.Context, track *failing.Tracker, l Lister[T], source, noun string,
	ident func(T) (id, name string, enabled bool), noneMsg string) ([]Issue, []Target) {
	if l == nil {
		return nil, nil
	}
	cfgs, err := l.List(ctx)
	if err != nil {
		return []Issue{{Source: source, Level: LevelError, Message: fmt.Sprintf("Could not list %ss: %v", noun, err)}}, nil
	}
	type target struct{ id, name string }
	var enabled []target
	for _, c := range cfgs {
		if id, name, on := ident(c); on {
			enabled = append(enabled, target{id, name})
		}
	}
	if len(enabled) == 0 {
		track.Failed(ctx, source, errors.New(noneMsg), "health: nothing is enabled", "source", source)
		return []Issue{{Source: source, Level: LevelError, Message: noneMsg}}, nil
	}

	track.OK(ctx, source, "health: something is enabled again", "source", source)

	failed := make([]string, len(enabled))
	var wg sync.WaitGroup
	for i, t := range enabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tctx, cancel := context.WithTimeout(ctx, testTimeout)
			defer cancel()
			if err := l.Test(tctx, t.id); err != nil {
				failed[i] = fmt.Sprintf("Can't reach %s %q: %v", noun, t.name, err)
				if ctx.Err() == nil { // an abandoned run says nothing about the target
					track.Failed(ctx, source+":"+t.id, err, "health: "+noun+" does not answer", source, t.name, source+"_id", t.id)
				}
				return
			}
			track.OK(ctx, source+":"+t.id, "health: "+noun+" answers again", source, t.name, source+"_id", t.id)
		}()
	}
	wg.Wait()

	var issues []Issue
	nFailed := 0
	targets := make([]Target, 0, len(enabled))
	for i, msg := range failed {
		targets = append(targets, Target{Source: source, ID: enabled[i].id, Reachable: msg == ""})
		if msg != "" {
			nFailed++
			issues = append(issues, Issue{Source: source, Level: LevelWarning, Message: msg})
		}
	}
	if nFailed == len(enabled) {
		// Every one is down: nothing works, so it's an error.
		for i := range issues {
			issues[i].Level = LevelError
		}
	}
	return issues, targets
}

// libraryIssues checks every library's root folder and free space.
func (s *Service) libraryIssues(ctx context.Context) []Issue {
	libs, err := s.q.ListLibraries(ctx)
	if err != nil {
		return []Issue{{Source: SourceLibrary, Level: LevelError, Message: fmt.Sprintf("Could not list libraries: %v", err)}}
	}
	if len(libs) == 0 {
		msg := "No library is set up, so there is nowhere to import downloads."
		s.failing.Failed(ctx, SourceLibrary, errors.New(msg), "health: no library is set up")
		return []Issue{{Source: SourceLibrary, Level: LevelWarning, Message: msg}}
	}
	s.failing.OK(ctx, SourceLibrary, "health: a library is set up")
	var issues []Issue
	for _, lib := range libs {
		folder, space := SourceLibrary+":"+lib.ID, SourceLibrary+"_space:"+lib.ID
		about := []any{"library", lib.Name, "library_id", lib.ID, "path", lib.RootPath}
		info, err := os.Stat(lib.RootPath)
		switch {
		case err != nil:
			s.failing.FailedForGood(ctx, folder, err, "health: library folder is missing or unreadable", about...)
			issues = append(issues, Issue{Source: SourceLibrary, Level: LevelError,
				Message: fmt.Sprintf("Library %q: root folder %s is missing or unreadable (%v).", lib.Name, lib.RootPath, err)})
			continue
		case !info.IsDir():
			s.failing.FailedForGood(ctx, folder, errors.New("not a folder"), "health: library folder is not a folder", about...)
			issues = append(issues, Issue{Source: SourceLibrary, Level: LevelError,
				Message: fmt.Sprintf("Library %q: root folder %s is not a folder.", lib.Name, lib.RootPath)})
			continue
		}
		s.failing.OK(ctx, folder, "health: library folder is there again", about...)
		if lib.MinFreeSpaceGb <= 0 {
			continue
		}
		avail, err := s.free(lib.RootPath)
		if err != nil {
			continue
		}
		if minFree := uint64(lib.MinFreeSpaceGb) * diskspace.GB; avail < minFree {
			s.failing.Failed(ctx, space, fmt.Errorf("%.1f GB free, minimum is %d GB", float64(avail)/diskspace.GB, lib.MinFreeSpaceGb),
				"health: library is low on space", about...)
			issues = append(issues, Issue{Source: SourceLibrary, Level: LevelWarning,
				Message: fmt.Sprintf("Library %q has %.1f GB free, below its minimum of %d GB. Imports that need to copy files will wait until space is freed.",
					lib.Name, float64(avail)/diskspace.GB, lib.MinFreeSpaceGb)})
		} else {
			s.failing.OK(ctx, space, "health: library has enough space again", about...)
		}
	}
	return issues
}

// sortIssues puts errors first, then groups by source; message order
// within a group is kept.
func sortIssues(issues []Issue) {
	rank := func(l Level) int {
		if l == LevelError {
			return 0
		}
		return 1
	}
	sort.SliceStable(issues, func(i, j int) bool {
		if ri, rj := rank(issues[i].Level), rank(issues[j].Level); ri != rj {
			return ri < rj
		}
		return issues[i].Source < issues[j].Source
	})
}
