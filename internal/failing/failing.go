// Package failing logs calls to other services that can fail again and
// again: indexers, download clients, media servers. Each is said once
// when it starts to fail and once when it works again (see
// beaconlog.Repeats), at ERROR when the service refuses Pilot's
// credentials, because only a person can put that right.
package failing

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sync"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// Tracker follows the outcome of calls by key, one per service. A nil
// Tracker logs nothing.
type Tracker struct {
	logger  *slog.Logger
	repeats *beaconlog.Repeats

	mu   sync.Mutex
	hard map[string]bool // keys said at ERROR since they last worked
}

// New returns a Tracker that logs to logger.
func New(logger *slog.Logger) *Tracker {
	if logger == nil {
		logger = slog.Default()
	}
	return &Tracker{
		logger:  logger,
		repeats: beaconlog.NewRepeats(slog.New(raiser{next: logger.Handler()}), 0),
		hard:    map[string]bool{},
	}
}

// Failed logs a failed call with err as its error. A call the caller gave
// up on says nothing about the service and is only logged at DEBUG.
func (t *Tracker) Failed(ctx context.Context, key string, err error, msg string, args ...any) {
	t.failed(ctx, key, err, Refused(err), msg, args)
}

// FailedForGood is Failed for what only a person can put right, such as
// a folder Pilot may not write to: it is said at ERROR.
func (t *Tracker) FailedForGood(ctx context.Context, key string, err error, msg string, args ...any) {
	t.failed(ctx, key, err, true, msg, args)
}

func (t *Tracker) failed(ctx context.Context, key string, err error, hard bool, msg string, args []any) {
	if t == nil {
		return
	}
	args = append(args, "error", err)
	if errors.Is(err, context.Canceled) {
		t.logger.DebugContext(ctx, msg, args...)
		return
	}
	if hard {
		t.mu.Lock()
		first := !t.hard[key]
		t.hard[key] = true
		t.mu.Unlock()
		if first && t.repeats.Failing(key) {
			// It was failing for another reason; this one is news.
			t.logger.ErrorContext(ctx, msg, args...)
			return
		}
		ctx = context.WithValue(ctx, raiseKey{}, true)
	}
	t.repeats.Failed(ctx, key, msg, args...)
}

// OK records a call that worked, and logs msg if key was failing.
func (t *Tracker) OK(ctx context.Context, key, msg string, args ...any) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.hard, key)
	t.mu.Unlock()
	t.repeats.OK(ctx, key, msg, args...)
}

var refusedRE = regexp.MustCompile(`(?i)\b(HTTP |returned |status )401\b|unauthori[sz]ed|reported error 10[0-2]:|(incorrect|invalid) (user )?(credentials|api ?key|token)|api key (is )?(invalid|incorrect|wrong)|authentication failed|session expired`)

// Refused reports whether err says the service did not accept Pilot's
// key, name or password. A 403 is not counted: from an indexer it is
// usually Cloudflare.
func Refused(err error) bool {
	return err != nil && refusedRE.MatchString(err.Error())
}

type raiseKey struct{}

// raiser logs a WARN made with a raised context at ERROR.
type raiser struct{ next slog.Handler }

func (h raiser) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h raiser) Handle(ctx context.Context, r slog.Record) error {
	if raised, _ := ctx.Value(raiseKey{}).(bool); raised && r.Level == slog.LevelWarn {
		r.Level = slog.LevelError
	}
	return h.next.Handle(ctx, r)
}

func (h raiser) WithAttrs(attrs []slog.Attr) slog.Handler {
	return raiser{next: h.next.WithAttrs(attrs)}
}

func (h raiser) WithGroup(name string) slog.Handler { return raiser{next: h.next.WithGroup(name)} }
