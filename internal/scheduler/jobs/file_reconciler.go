package jobs

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/grablog"
	"github.com/beacon-stack/pilot/internal/scheduler"
)

// fileReconcilerInterval is how often the file-existence reconciler runs.
// 6h matches the QW5 design — long enough that a maintenance window of
// the storage layer doesn't trigger a flurry of false retry events,
// short enough that an operator removing files via the shell sees the
// library reflect that within a single afternoon.
const fileReconcilerInterval = 6 * time.Hour

// fileReconcilerCompletedWindow caps pass-2 lookback so the reconciler
// doesn't retry-spam ancient grabs. A grab from a year ago whose file
// is missing is almost certainly not retry-worthy — the user has long
// moved on.
const fileReconcilerCompletedWindow = 30 * 24 * time.Hour

// FileExistenceReconciler returns a Job that walks every episode_files
// row and stats the underlying path. When the file is gone (operator
// rm'd it via the shell, mount disappeared, etc.), the row is deleted
// and episodes.has_file is flipped back to FALSE. A second pass picks
// up any `completed` grab whose episode currently lacks has_file and
// fires TypeImportRetryNeeded so the activity log surfaces the
// divergence and (future) auto-retry can act on it.
//
// This is the on-ramp toward the haul-as-source-of-truth migration
// from the lifecycle-trust plan: we don't yet trust haul to drive
// state, but we do periodically reconcile what pilot believes against
// what the filesystem actually reports.
//
// The reconciler is intentionally read-then-write per row. Tearing
// through it as a single SQL DELETE … WHERE NOT EXISTS would be
// faster but couldn't fire per-episode events, and would make a
// stale-mount scenario (every stat returns ENOENT for 30 seconds)
// catastrophic instead of recoverable. The current shape limits the
// blast radius to whatever paths actually return ENOENT during this
// pass — and the next pass cleans up anything that flipped between
// runs.
func FileExistenceReconciler(q db.Querier, bus *events.Bus, logger *slog.Logger) scheduler.Job {
	r := newFileReconciler(q, bus, logger)
	return scheduler.Job{
		Name:     "file_existence_reconciler",
		Interval: fileReconcilerInterval,
		Fn: func(ctx context.Context) {
			found, err := r.run(ctx, time.Now().UTC())
			if err != nil {
				scheduler.Fail(ctx)
				logger.ErrorContext(ctx, "task failed", "error", err)
				return
			}
			// Grabs already known to be stuck are asked for again on every
			// run; only new ones make the run worth a line.
			scheduler.Report(ctx, found.missing+found.newlyStuck > 0,
				"missing_files", found.missing, "retry_needed", found.retries, "newly_stuck", found.newlyStuck)
		},
	}
}

// fileReconciler remembers between runs which grabs it has already
// reported as stuck, so each is said once and not on every run.
type fileReconciler struct {
	q      db.Querier
	bus    *events.Bus
	logger *slog.Logger

	mu     sync.Mutex // held for a whole run; a person can start one too
	stuck  *beaconlog.Repeats
	titles map[string]string // release by grab id, of the grabs in stuck
}

func newFileReconciler(q db.Querier, bus *events.Bus, logger *slog.Logger) *fileReconciler {
	return &fileReconciler{
		q: q, bus: bus, logger: logger,
		// Said again only after a week: nothing changes in between.
		stuck:  beaconlog.NewRepeats(logger, 7*24*time.Hour),
		titles: map[string]string{},
	}
}

// reconcileResult is what one run found.
type reconcileResult struct {
	missing    int // recorded files gone from disk
	retries    int // episodes an import retry was asked for
	newlyStuck int // completed grabs seen without a file for the first time
}

// run checks every file and recent grab once. It proceeds even when
// individual rows fail: one bad path must not skip the rest of the
// library.
func (r *fileReconciler) run(ctx context.Context, now time.Time) (reconcileResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	q, logger := r.q, r.logger
	var found reconcileResult
	files, err := q.ListAllEpisodeFiles(ctx)
	if err != nil {
		return found, err
	}

	// Episodes whose has_file we just flipped, OR which we discover in
	// pass 2 are completed-but-not-imported. Deduped via map so each
	// episode receives at most one TypeImportRetryNeeded per run, even
	// when it appears in both passes.
	retryEpisodes := map[string]string{} // episode_id -> seriesID for the event
	unreadable := 0
	var unreadableErr error

	// Pass 1: stat every recorded file, prune the ones gone from disk
	for _, f := range files {
		if _, statErr := os.Stat(f.Path); statErr != nil {
			if !errors.Is(statErr, fs.ErrNotExist) {
				// Permission error, broken mount, etc — log but don't
				// flip has_file; the file may well still be there once
				// the underlying storage recovers.
				unreadable++
				unreadableErr = statErr
				logger.DebugContext(ctx, "file_reconciler: stat error (not flipping)",
					"episode_id", f.EpisodeID,
					"path", f.Path,
					"error", statErr,
				)
				continue
			}

			// File is definitively gone. Delete the episode_files row,
			// flip the has_file flag, queue a retry event.
			if dErr := q.DeleteEpisodeFile(ctx, f.ID); dErr != nil {
				logger.WarnContext(ctx, "file_reconciler: delete episode_files row failed",
					"file_id", f.ID, "error", dErr)
				continue
			}
			// The episode may have another file (a second copy, or the
			// one an upgrade left behind) that is still on disk; it keeps
			// has_file. If that file is gone too, its own row comes up in
			// this same loop and flips the flag then.
			if remaining, lErr := q.ListEpisodeFilesByEpisodeID(ctx, f.EpisodeID); lErr == nil && len(remaining) > 0 {
				found.missing++
				logger.WarnContext(ctx, "file_reconciler: file missing on disk; episode keeps its other file",
					"episode_id", f.EpisodeID,
					"series_id", f.SeriesID,
					"path", f.Path,
					"remaining_files", len(remaining),
				)
				continue
			}
			if hErr := q.UpdateEpisodeHasFile(ctx, db.UpdateEpisodeHasFileParams{
				HasFile: false,
				ID:      f.EpisodeID,
			}); hErr != nil {
				logger.WarnContext(ctx, "file_reconciler: flip has_file=FALSE failed",
					"episode_id", f.EpisodeID, "error", hErr)
				continue
			}
			found.missing++
			retryEpisodes[f.EpisodeID] = f.SeriesID
			logger.WarnContext(ctx, "file_reconciler: file missing on disk; flipping has_file=FALSE",
				"episode_id", f.EpisodeID,
				"series_id", f.SeriesID,
				"path", f.Path,
			)
		}
	}

	if unreadable > 0 {
		logger.ErrorContext(ctx, "file_reconciler: recorded files could not be read; is the library mounted?",
			"files", unreadable, "error", unreadableErr)
	}

	// Pass 2: completed grabs whose episode currently lacks a file
	// Catches the "import failed silently — episode_files row never
	// got written" case (Maul S01 class). Bounded window so we don't
	// retry-spam ancient grabs.
	since := now.Add(-fileReconcilerCompletedWindow).Format(time.RFC3339)
	completed, err := q.ListGrabHistoryByStatusSince(ctx, db.ListGrabHistoryByStatusSinceParams{
		Status: "completed",
		Since:  since,
		Limit:  500,
	})
	if err != nil {
		// Pass 1 may already have made progress — log the partial
		// failure but return what we did.
		logger.WarnContext(ctx, "file_reconciler: list completed grabs failed", "error", err)
	} else {
		still := map[string]bool{} // grabs still stuck
		hasFile := map[string]bool{}
		for _, g := range completed {
			if g.EpisodeID == nil || *g.EpisodeID == "" {
				continue // season-pack grabs have no single episode to retry
			}
			epID := *g.EpisodeID
			if _, alreadyQueued := retryEpisodes[epID]; alreadyQueued {
				still[g.ID] = true
				continue
			}
			ep, epErr := q.GetEpisode(ctx, epID)
			if epErr != nil {
				continue // episode deleted out from under us — fine
			}
			hasFile[g.ID] = ep.HasFile
			if !ep.HasFile && ep.HeldSince == nil { // a held episode's file was removed on purpose
				retryEpisodes[epID] = g.SeriesID
				still[g.ID] = true
				if !r.stuck.Failing(g.ID) {
					found.newlyStuck++
				}
				r.titles[g.ID] = g.ReleaseTitle
				r.stuck.Failed(grablog.With(ctx, g), g.ID, "file_reconciler: completed grab has no file for its episode; asking for an import retry",
					"release", g.ReleaseTitle)
			}
		}
		for id, title := range r.titles {
			if still[id] {
				continue
			}
			msg := "file_reconciler: gave up on a completed grab that never got a file"
			if hasFile[id] {
				msg = "file_reconciler: episode of a stuck grab has its file now"
			}
			r.stuck.OK(beaconlog.With(ctx, "grab_id", id), id, msg, "release", title)
			delete(r.titles, id)
		}
	}

	if r.bus != nil {
		for episodeID, seriesID := range retryEpisodes {
			r.bus.Publish(grablog.For(ctx, seriesID, &episodeID, nil), events.Event{
				Type:      events.TypeImportRetryNeeded,
				ShowID:    seriesID,
				EpisodeID: episodeID,
				Data: map[string]any{
					"reason": "file_missing_or_never_imported",
				},
			})
		}
	}

	found.retries = len(retryEpisodes)
	return found, nil
}
