package queue

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/beacon-stack/pilot/plugins/downloaders/haul"
)

// A download is called slow once it has had slowAfter to find its peers
// and would still need more than slowETA to finish at its current speed.
const (
	slowAfter = 10 * time.Minute
	slowETA   = 8 * time.Hour
)

// Health is how an active download is doing, measured at the last poll.
type Health struct {
	Slow           bool
	Reason         string // one sentence for the queue, set when Slow
	DownloadRate   int64  // bytes per second
	ETASeconds     int64  // 0 when it isn't moving
	TrackerKnown   bool
	TrackerSeeders int
	ConnectedSeeds int
	CheckedAt      time.Time
}

// transferReporter is the part of the Haul client that reports speed and
// swarm; other download clients don't have it and get no Health.
type transferReporter interface {
	Transfer(ctx context.Context, infoHash string) (haul.Transfer, error)
}

// healthBook holds the latest Health per grab ID. It lives in memory:
// the next poll rebuilds it after a restart.
type healthBook struct {
	mu sync.RWMutex
	m  map[string]Health
}

func (b *healthBook) get(grabID string) (Health, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	h, ok := b.m[grabID]
	return h, ok
}

func (b *healthBook) set(grabID string, h Health) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = make(map[string]Health)
	}
	b.m[grabID] = h
}

// forget drops one grab's Health.
func (b *healthBook) forget(grabID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, grabID)
}

// keepOnly drops every grab not in active, so finished downloads don't
// pile up.
func (b *healthBook) keepOnly(active map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.m {
		if !active[id] {
			delete(b.m, id)
		}
	}
}

// assess turns a transfer reading into a Health. age is how long ago the
// release was grabbed.
func assess(t haul.Transfer, age time.Duration, now time.Time) Health {
	h := Health{
		DownloadRate:   t.DownloadRate,
		TrackerKnown:   t.TrackerKnown,
		TrackerSeeders: t.TrackerSeeders,
		ConnectedSeeds: t.ConnectedSeeds,
		CheckedAt:      now,
	}
	remaining := t.Size - t.Downloaded
	if t.DownloadRate > 0 && remaining > 0 {
		h.ETASeconds = remaining / t.DownloadRate
	}
	if age < slowAfter || t.Size <= 0 || remaining <= 0 {
		return h
	}
	stopped := t.DownloadRate <= 0
	if !stopped && time.Duration(h.ETASeconds)*time.Second <= slowETA {
		return h
	}
	h.Slow = true
	pace := "Not downloading"
	if !stopped {
		pace = "About " + roughDuration(time.Duration(h.ETASeconds)*time.Second) + " left at this speed"
	}
	switch {
	case t.TrackerKnown && t.TrackerSeeders > 0:
		h.Reason = fmt.Sprintf("%s: connected to %d of the %d seeders trackers report.", pace, t.ConnectedSeeds, t.TrackerSeeders)
	case t.TrackerKnown:
		h.Reason = pace + ": trackers report no seeders."
	default:
		h.Reason = fmt.Sprintf("%s: connected to %d seeders.", pace, t.ConnectedSeeds)
	}
	return h
}

// roughDuration renders d as "9 hours" or "3 days".
func roughDuration(d time.Duration) string {
	hours := int(d.Hours() + 0.5)
	if hours < 48 {
		if hours <= 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	}
	return fmt.Sprintf("%d days", (hours+12)/24)
}
