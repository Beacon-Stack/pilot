// Package searchlog tells the story of a search in one line (INFO, or
// DEBUG for an RSS pass that found nothing to take): why it
// ran, what the indexers answered, how many releases were looked at, and
// what was grabbed or the reasons nothing was. Each release passed over
// gets a DEBUG line with its reason.
package searchlog

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/core/indexer"
)

// Why a search ran, as logged in its "search" field.
const (
	RSS       = "rss"
	Automatic = "automatic" // new or newly aired episodes
	Manual    = "manual"    // a person asked
	Wanted    = "wanted"    // "search all" on the Wanted page
	Stall     = "stall_re_search"
)

const whyField = "search"

// Because returns ctx for a search that runs for reason why. The first
// reason given stays: an inner step doesn't know more than its caller.
func Because(ctx context.Context, why string) context.Context {
	for _, f := range beaconlog.Fields(ctx) {
		if f.Key == whyField {
			return ctx
		}
	}
	return beaconlog.With(ctx, whyField, why)
}

// why returns the reason ctx's search runs for, or "".
func why(ctx context.Context) string {
	for _, f := range beaconlog.Fields(ctx) {
		if f.Key == whyField {
			return f.Value.String()
		}
	}
	return ""
}

// Search counts one search's releases until Finish.
type Search struct {
	logger     *slog.Logger
	start      time.Time
	considered int
	rejected   map[string]int
	outcomes   []indexer.Outcome
}

// Start begins a search's tally.
func Start(logger *slog.Logger) *Search {
	if logger == nil {
		logger = slog.Default()
	}
	return &Search{logger: logger, start: time.Now(), rejected: map[string]int{}}
}

// Found records what the indexers answered with.
func (s *Search) Found(releases int, outcomes []indexer.Outcome) {
	s.considered, s.outcomes = releases, outcomes
}

// Reject counts a release that was passed over. reason is one of a small
// set; a detail in brackets after it is logged but not counted apart.
func (s *Search) Reject(ctx context.Context, r indexer.SearchResult, reason string) {
	if s == nil {
		return
	}
	key, _, _ := strings.Cut(reason, " (")
	key = strings.ReplaceAll(key, " ", "_")
	s.rejected[key]++
	s.logger.DebugContext(ctx, "release rejected",
		"release", r.Title, "indexer", r.IndexerName, "quality", r.Quality.Name, "reason", reason)
}

// RejectMissing counts the releases of before that are not in after.
func (s *Search) RejectMissing(ctx context.Context, before, after []indexer.SearchResult, reason string) {
	kept := make(map[string]bool, len(after))
	for _, r := range after {
		kept[r.IndexerID+"\x00"+r.GUID] = true
	}
	for _, r := range before {
		if !kept[r.IndexerID+"\x00"+r.GUID] {
			s.Reject(ctx, r, reason)
		}
	}
}

// Finish logs the search. args say what it was for and what came of it.
func (s *Search) Finish(ctx context.Context, args ...any) {
	passed := s.considered
	for _, n := range s.rejected {
		passed -= n
	}
	args = append(args,
		"considered", s.considered,
		"passed", passed,
		"rejected", counts(s.rejected),
	)
	if len(s.outcomes) > 0 {
		args = append(args, "indexers", answers(s.outcomes))
	}
	// An RSS pass that turned up nothing to take happens every few
	// minutes and says nothing new; an indexer that failed during it has
	// its own line.
	level := slog.LevelInfo
	if passed <= 0 && why(ctx) == RSS {
		level = slog.LevelDebug
	}
	s.logger.Log(ctx, level, "search finished", append(args, "duration_ms", time.Since(s.start).Milliseconds())...)
}

// counts writes reasons as "reason: n", most common first.
func counts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for i, k := range keys {
		keys[i] = fmt.Sprintf("%s: %d", k, m[k])
	}
	return strings.Join(keys, ", ")
}

// answers writes what each indexer did as "name: n in 812ms".
func answers(outcomes []indexer.Outcome) string {
	parts := make([]string, len(outcomes))
	for i, o := range outcomes {
		what := fmt.Sprint(o.Results)
		switch {
		case o.Pending || o.Searching:
			what = "no answer yet"
		case o.Error != "":
			what = "failed"
		}
		parts[i] = fmt.Sprintf("%s: %s in %s", o.IndexerName, what, o.Took.Round(time.Millisecond))
	}
	return strings.Join(parts, ", ")
}
