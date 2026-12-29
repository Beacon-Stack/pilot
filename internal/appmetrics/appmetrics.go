// Package appmetrics adds Pilot's own figures to what /metrics serves:
// the library, what is wanted, the queue, history, and the health of
// what Pilot depends on. They are read when the metrics are asked for.
//
// Figures that only make sense counted as they happen (searches, grabs,
// imports, task runs) are kept by the package that does the work, in its
// Instrument method; CountEvents counts those announced on the event
// bus. The figures every Beacon app has in common (requests, log lines,
// memory) come from Pulse's pkg/metrics.
//
// Label values must come from a small fixed set. Never use a title,
// path, release name, query or URL. An id is fine where there are only a
// few (indexers, libraries), with an _info metric giving its name.
package appmetrics

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/pilot/internal/core/backup"
	"github.com/beacon-stack/pilot/internal/core/health"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/queue"
	"github.com/beacon-stack/pilot/internal/core/wanted"
	db "github.com/beacon-stack/pilot/internal/db/generated"
)

// Deps is where the figures are read from. Anything nil is left out.
type Deps struct {
	DB *sql.DB
	// Queries and Profiles are what the cutoff-unmet count is worked out
	// from; both or neither.
	Queries  db.Querier
	Profiles wanted.ProfileGetter
	Queue    *queue.Service
	Indexers *indexer.Service
	Health   *health.Service
	Backups  *backup.Service
	// WSClients is how many browsers hold a live-update connection.
	WSClients func() int
	// AnimeListLoaded is when the anime list was last loaded; zero for
	// never.
	AnimeListLoaded func() time.Time
}

// Register adds Pilot's figures to m.
func Register(m *metrics.Registry, d Deps) {
	if d.DB != nil {
		for name, read := range map[string]func(context.Context, *sql.DB, *metrics.Set) error{
			"library":  library,
			"episodes": episodes,
			"history":  history,
			"setup":    setup,
		} {
			m.Snapshot(name, func(ctx context.Context, s *metrics.Set) error { return read(ctx, d.DB, s) })
		}
		disks := &bounded[[]disk]{read: func(ctx context.Context) ([]disk, error) { return readDisks(ctx, d.DB) }}
		m.Snapshot("disks", func(ctx context.Context, s *metrics.Set) error { return diskFigures(ctx, disks, s) })
	}
	if d.Queries != nil && d.Profiles != nil {
		m.Snapshot("cutoff", cutoffUnmet(d.Queries, d.Profiles, time.Now))
	}
	if d.Queue != nil {
		m.Snapshot("queue", func(ctx context.Context, s *metrics.Set) error { return queued(ctx, d.Queue, s) })
	}
	if d.Indexers != nil {
		m.Snapshot("indexers", func(ctx context.Context, s *metrics.Set) error { return indexers(ctx, d.Indexers, s) })
	}
	if d.Health != nil {
		reports := &bounded[health.Report]{read: func(ctx context.Context) (health.Report, error) { return d.Health.Latest(ctx), ctx.Err() }}
		m.Snapshot("health", func(ctx context.Context, s *metrics.Set) error { return healthFigures(ctx, reports, s) })
	}
	if d.Backups != nil {
		m.Snapshot("backups", func(_ context.Context, s *metrics.Set) error { return backups(d.Backups, s) })
	}
	if d.WSClients != nil {
		m.Gauge("pilot_websocket_clients", "Browsers holding a live-update connection.", func() float64 { return float64(d.WSClients()) })
	}
	if d.AnimeListLoaded != nil {
		m.Snapshot("anime_list", func(_ context.Context, s *metrics.Set) error {
			if at := d.AnimeListLoaded(); !at.IsZero() {
				s.Gauge("pilot_anime_list_loaded_timestamp_seconds", "When the anime episode mapping was last loaded, from disk at start or from the internet daily, in Unix time.", float64(at.Unix()))
			}
			return nil
		})
	}
}

func flag(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

func yesNo(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// oneOf keeps a value read from the database to the ones Pilot knows, so
// a stray one cannot add a series.
func oneOf(value string, known []string) string {
	if slices.Contains(known, value) {
		return value
	}
	return "other"
}

// tally adds up counts by label values and remembers the order they were
// first seen in. Values oneOf turned into "other" share one entry.
type tally struct {
	keys   [][2]string
	counts map[[2]string]float64
}

func (t *tally) add(a, b string, n float64) {
	if t.counts == nil {
		t.counts = map[[2]string]float64{}
	}
	k := [2]string{a, b}
	if _, ok := t.counts[k]; !ok {
		t.keys = append(t.keys, k)
	}
	t.counts[k] += n
}

// each runs query and hands every row to scan. The rows are closed
// before it returns: the database has one connection, so a query started
// while another is still open would wait for ever.
func each(ctx context.Context, sqlDB *sql.DB, query string, scan func(*sql.Rows) error) error {
	rows, err := sqlDB.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
