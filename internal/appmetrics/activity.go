package appmetrics

import (
	"context"
	"database/sql"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/pilot/internal/core/backup"
	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/health"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/queue"
)

var (
	queueStatuses    = []string{"pending", "queued", "downloading", "paused"}
	grabStatuses     = []string{"pending", "queued", "downloading", "paused", "completed", "failed", "removed", "stalled"}
	grabSources      = []string{"interactive", "auto_search", "manual_research"}
	importStatuses   = []string{"imported", "failed", "none"}
	removalStatuses  = []string{"pending", "removed", "dismissed"}
	blocklistReasons = []string{
		blocklist.ReasonUserMarked, blocklist.ReasonStallNoPeersEver, blocklist.ReasonStallActivityLost,
		blocklist.ReasonImportFailed, blocklist.ReasonDownloadFailed,
	}
)

// queued describes the downloads in progress, as of the last queue poll.
func queued(ctx context.Context, q *queue.Service, s *metrics.Set) error {
	items, err := q.GetQueue(ctx)
	if err != nil {
		return err
	}
	var counts tally
	for _, status := range queueStatuses {
		counts.add(status, "", 0)
	}
	var size, done, rate, slow float64
	for _, it := range items {
		counts.add(oneOf(it.Status, queueStatuses), "", 1)
		size += float64(it.Size)
		done += float64(it.DownloadedBytes)
		if it.Health != nil {
			rate += float64(it.Health.DownloadRate)
			slow += flag(it.Health.Slow)
		}
	}
	for _, k := range counts.keys {
		s.Gauge("pilot_queue_downloads", "Downloads in the queue, by status.", counts.counts[k], "status", k[0])
	}
	s.Gauge("pilot_queue_size_bytes", "Size of the downloads in the queue.", size)
	s.Gauge("pilot_queue_downloaded_bytes", "How much of the downloads in the queue has arrived.", done)
	s.Gauge("pilot_queue_download_bytes_per_second", "Speed of the downloads in the queue. Only Haul reports it; downloads in other clients count as 0.", rate)
	s.Gauge("pilot_queue_slow_downloads", "Downloads in the queue that are stopped or have hours to go. Only known for Haul.", slow)
	return nil
}

// history counts the grabs, blocklist and other lists Pilot keeps.
// These are gauges: rows go when a series is deleted or a list cleared.
func history(ctx context.Context, sqlDB *sql.DB, s *metrics.Set) error {
	for _, g := range []struct {
		name, help, query string
		labels            [2]string
		known             [2][]string
	}{
		{
			name: "pilot_history_grabs", help: "Grabs in history, by how the download stands and who chose the release.",
			query:  `SELECT download_status, source, COUNT(*) FROM grab_history GROUP BY 1, 2`,
			labels: [2]string{"status", "source"}, known: [2][]string{grabStatuses, grabSources},
		},
		{
			name: "pilot_history_imports", help: "Finished downloads in history, by import outcome (none: not imported yet).",
			query: `SELECT CASE import_status WHEN '' THEN 'none' ELSE import_status END, '', COUNT(*)
				FROM grab_history WHERE download_status = 'completed' GROUP BY 1`,
			labels: [2]string{"outcome"}, known: [2][]string{importStatuses},
		},
		{
			name: "pilot_blocklist_entries", help: "Releases on the blocklist, by reason.",
			query:  `SELECT reason, '', COUNT(*) FROM blocklist GROUP BY 1`,
			labels: [2]string{"reason"}, known: [2][]string{blocklistReasons},
		},
		{
			name: "pilot_removal_requests", help: "Files another app asked to have removed, by status (pending: waiting for a person).",
			query:  `SELECT status, '', COUNT(*) FROM removal_requests GROUP BY 1`,
			labels: [2]string{"status"}, known: [2][]string{removalStatuses},
		},
	} {
		var counts tally
		if g.labels[1] == "" {
			for _, v := range g.known[0] {
				counts.add(v, "", 0)
			}
		}
		err := each(ctx, sqlDB, g.query, func(r *sql.Rows) error {
			var a, b string
			var n float64
			if err := r.Scan(&a, &b, &n); err != nil {
				return err
			}
			if g.labels[1] != "" {
				b = oneOf(b, g.known[1])
			}
			counts.add(oneOf(a, g.known[0]), b, n)
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range counts.keys {
			labels := []string{g.labels[0], k[0]}
			if g.labels[1] != "" {
				labels = append(labels, g.labels[1], k[1])
			}
			s.Gauge(g.name, g.help, counts.counts[k], labels...)
		}
	}
	return counted(ctx, sqlDB, s, []count{
		{"pilot_pending_releases", "Releases held back by the delay profile.", `SELECT COUNT(*) FROM pending_releases`},
		{"pilot_unmapped_folders", "Library folders that belong to no series and wait for review.", `SELECT COUNT(*) FROM unmapped_folders WHERE NOT ignored`},
	})
}

type count struct{ name, help, query string }

func counted(ctx context.Context, sqlDB *sql.DB, s *metrics.Set, counts []count) error {
	for _, c := range counts {
		var n float64
		if err := sqlDB.QueryRowContext(ctx, c.query).Scan(&n); err != nil {
			return err
		}
		s.Gauge(c.name, c.help, n)
	}
	return nil
}

// setup counts what Pilot is configured with, and names the ids other
// metrics use.
func setup(ctx context.Context, sqlDB *sql.DB, s *metrics.Set) error {
	for _, c := range []struct{ table, what, idLabel, name string }{
		{"download_client_configs", "pilot_download_client", "client_id", "client"},
		{"import_list_configs", "pilot_import_list", "list_id", "list"},
		{"media_server_configs", "pilot_media_server", "server_id", "server"},
	} {
		// The table names are the constants above.
		query := `SELECT id, name, kind, enabled FROM ` + c.table + ` ORDER BY name` //nolint:gosec
		err := each(ctx, sqlDB, query, func(r *sql.Rows) error {
			var id, name, kind string
			var enabled bool
			if err := r.Scan(&id, &name, &kind, &enabled); err != nil {
				return err
			}
			s.Gauge(c.what+"_info", "Always 1; names what is behind a "+c.idLabel+", with its kind and whether it is switched on.", 1,
				c.idLabel, id, c.name, name, "kind", kind, "enabled", yesNo(enabled))
			return nil
		})
		if err != nil {
			return err
		}
	}
	return counted(ctx, sqlDB, s, []count{
		{"pilot_quality_profiles", "Quality profiles.", `SELECT COUNT(*) FROM quality_profiles`},
		{"pilot_import_exclusions", "Series import lists must not add.", `SELECT COUNT(*) FROM import_exclusions`},
	})
}

// indexers names the indexers and says how each has been doing.
func indexers(ctx context.Context, svc *indexer.Service, s *metrics.Set) error {
	configs, err := svc.List(ctx)
	if err != nil {
		return err
	}
	recent := svc.RecentHealth()
	accuracy := svc.SeedAccuracy(ctx)
	for _, c := range configs {
		s.Gauge("pilot_indexer_info", "Always 1; names the indexer behind an indexer_id, with its kind and whether it is switched on.", 1,
			"indexer_id", c.ID, "indexer", c.Name, "kind", c.Kind, "enabled", yesNo(c.Enabled))
		if h, ok := recent[c.ID]; ok {
			s.Gauge("pilot_indexer_recent_misses", "How many of an indexer's last three searches timed out or failed.", float64(h.Misses), "indexer_id", c.ID)
			s.Gauge("pilot_indexer_struggling", "1 while an indexer misses often enough that interactive searches wait less for it.", flag(h.Struggling), "indexer_id", c.ID)
		}
		if a, ok := accuracy[c.ID]; ok {
			s.Gauge("pilot_indexer_seed_accuracy_ratio", "Seeders trackers report per seeder the indexer lists, over the last 60 days. Well below 1 means the indexer inflates its counts.", a.Ratio(), "indexer_id", c.ID)
			s.Gauge("pilot_indexer_seed_accuracy_samples", "Releases behind pilot_indexer_seed_accuracy_ratio.", float64(a.Samples), "indexer_id", c.ID)
		}
	}
	return nil
}

// healthFigures gives the System page's health list as figures. The
// messages stay out: they hold names, paths and addresses.
func healthFigures(ctx context.Context, reports *bounded[health.Report], s *metrics.Set) error {
	report, err := reports.get(ctx)
	if err != nil {
		return err
	}
	checks := []string{health.SourceLibrary}
	if !report.ConnectivityCheckedAt.IsZero() {
		checks = append(checks, health.SourceDownloadClient, health.SourceIndexer)
		s.Gauge("pilot_health_connectivity_checked_timestamp_seconds", "When download clients and indexers were last tested, in Unix time.", float64(report.ConnectivityCheckedAt.Unix()))
	}
	for _, check := range checks {
		issues := map[health.Level]int{}
		for _, issue := range report.Issues {
			if issue.Source == check {
				issues[issue.Level]++
			}
		}
		s.Gauge("pilot_health_check_ok", "1 when a health check (library, download_client, indexer) found no problem. The last two are absent until they first ran.",
			flag(issues[health.LevelWarning]+issues[health.LevelError] == 0), "check", check)
		for _, level := range []health.Level{health.LevelWarning, health.LevelError} {
			s.Gauge("pilot_health_issues", "Problems a health check found, by level (warning, error).", float64(issues[level]), "check", check, "level", string(level))
		}
	}
	for _, t := range report.Targets {
		switch t.Source {
		case health.SourceDownloadClient:
			s.Gauge("pilot_download_client_up", "1 when an enabled download client answered its last test.", flag(t.Reachable), "client_id", t.ID)
		case health.SourceIndexer:
			s.Gauge("pilot_indexer_up", "1 when an enabled indexer answered its last test.", flag(t.Reachable), "indexer_id", t.ID)
		}
	}
	return nil
}

func backups(svc *backup.Service, s *metrics.Set) error {
	list, err := svc.List() // newest first
	if err != nil {
		return err
	}
	var size float64
	for _, b := range list {
		size += float64(b.Size)
	}
	s.Gauge("pilot_backups", "Database backups kept.", float64(len(list)))
	s.Gauge("pilot_backups_bytes", "Size of the database backups kept.", size)
	if len(list) > 0 {
		s.Gauge("pilot_backup_last_timestamp_seconds", "When the newest database backup was made, in Unix time. Absent when there is none.", float64(list[0].CreatedAt.Unix()))
	}
	return nil
}
