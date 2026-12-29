package appmetrics

import (
	"context"
	"database/sql"
	"os"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/pilot/internal/core/wanted"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/diskspace"
)

var (
	seriesStatuses = []string{"continuing", "ended", "upcoming"}
	seriesTypes    = []string{"standard", "anime", "daily"}
	resolutions    = []string{"unknown", "sd", "480p", "576p", "720p", "1080p", "2160p"}
)

// library counts series, seasons, files and libraries.
func library(ctx context.Context, sqlDB *sql.DB, s *metrics.Set) error {
	var series, types, files, bytes tally
	for _, status := range seriesStatuses {
		series.add("true", status, 0)
		series.add("false", status, 0)
	}
	for _, kind := range seriesTypes {
		types.add(kind, "", 0)
	}
	err := each(ctx, sqlDB, `SELECT monitored, status, series_type, COUNT(*) FROM series GROUP BY 1, 2, 3`, func(r *sql.Rows) error {
		var monitored bool
		var status, kind string
		var n float64
		if err := r.Scan(&monitored, &status, &kind, &n); err != nil {
			return err
		}
		series.add(yesNo(monitored), oneOf(status, seriesStatuses), n)
		types.add(oneOf(kind, seriesTypes), "", n)
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range series.keys {
		s.Gauge("pilot_series", "Series in the library, by whether they are monitored and their status (continuing, ended, upcoming).", series.counts[k], "monitored", k[0], "status", k[1])
	}
	for _, k := range types.keys {
		s.Gauge("pilot_series_by_type", "Series in the library, by type (standard, anime, daily).", types.counts[k], "type", k[0])
	}

	var seasons, monitoredSeasons float64
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(monitored), 0) FROM seasons`).Scan(&seasons, &monitoredSeasons); err != nil {
		return err
	}
	s.Gauge("pilot_seasons", "Seasons of the series in the library, by whether they are monitored.", monitoredSeasons, "monitored", "true")
	s.Gauge("pilot_seasons", "Seasons of the series in the library, by whether they are monitored.", seasons-monitoredSeasons, "monitored", "false")

	files.add("unknown", "", 0)
	bytes.add("unknown", "", 0)
	err = each(ctx, sqlDB, `
		SELECT CASE WHEN json_valid(quality_json) THEN COALESCE(CAST(json_extract(quality_json, '$.resolution') AS TEXT), '') ELSE '' END,
		       COUNT(*), COALESCE(SUM(size_bytes), 0)
		FROM episode_files GROUP BY 1`, func(r *sql.Rows) error {
		var resolution string
		var n, size float64
		if err := r.Scan(&resolution, &n, &size); err != nil {
			return err
		}
		if resolution == "" {
			resolution = "unknown"
		}
		resolution = oneOf(resolution, resolutions)
		files.add(resolution, "", n)
		bytes.add(resolution, "", size)
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range files.keys {
		s.Gauge("pilot_episode_files", "Episode files in the library, by resolution.", files.counts[k], "resolution", k[0])
		s.Gauge("pilot_episode_files_bytes", "Size of the episode files in the library, by resolution.", bytes.counts[k], "resolution", k[0])
	}

	return each(ctx, sqlDB, `
		SELECT l.id, l.name, l.min_free_space_gb,
		       (SELECT COUNT(*) FROM series WHERE library_id = l.id),
		       (SELECT COALESCE(SUM(f.size_bytes), 0) FROM episode_files f JOIN series sr ON sr.id = f.series_id WHERE sr.library_id = l.id)
		FROM libraries l ORDER BY l.name`, func(r *sql.Rows) error {
		var id, name string
		var minFree, series, size float64
		if err := r.Scan(&id, &name, &minFree, &series, &size); err != nil {
			return err
		}
		s.Gauge("pilot_library_info", "Always 1; names the library behind a library_id.", 1, "library_id", id, "library", name)
		s.Gauge("pilot_library_series", "Series in a library.", series, "library_id", id)
		s.Gauge("pilot_library_size_bytes", "Size of a library's episode files.", size, "library_id", id)
		s.Gauge("pilot_library_min_free_bytes", "Free space a library is set to keep; imports that copy wait below it. 0 is no limit.", minFree*diskspace.GB, "library_id", id)
		return nil
	})
}

// episodes counts episodes by what is still needed for them. "Missing"
// is what the Wanted page lists: aired, no file, and both the episode
// and its series monitored.
func episodes(ctx context.Context, sqlDB *sql.DB, s *metrics.Set) error {
	var total, monitored, withFile, aired, missing, held float64
	err := sqlDB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(monitored), 0),
		       COALESCE(SUM(has_file), 0),
		       COALESCE(SUM(aired), 0),
		       COALESCE(SUM(aired AND monitored AND series_monitored AND NOT has_file), 0),
		       COALESCE(SUM(held), 0)
		FROM (SELECT e.monitored, e.has_file, s.monitored AS series_monitored,
		             e.held_since IS NOT NULL AS held,
		             (e.air_date IS NOT NULL AND e.air_date <= strftime('%Y-%m-%d', 'now')) AS aired
		      FROM episodes e JOIN series s ON s.id = e.series_id)`,
	).Scan(&total, &monitored, &withFile, &aired, &missing, &held)
	if err != nil {
		return err
	}
	s.Gauge("pilot_episodes", "Episodes of the series in the library, aired or not.", total)
	s.Gauge("pilot_episodes_monitored", "Episodes Pilot is set to look for.", monitored)
	s.Gauge("pilot_episodes_with_file", "Episodes with a file.", withFile)
	s.Gauge("pilot_episodes_aired", "Episodes that have aired.", aired)
	s.Gauge("pilot_episodes_missing", "Wanted episodes: aired, no file, and both the episode and its series monitored.", missing)
	s.Gauge("pilot_episodes_held", "Episodes not searched for because their file was removed on purpose.", held)
	return nil
}

// cutoffEvery is how long a count of cutoff-unmet episodes is kept. It
// reads every monitored series' files, too much work for each scrape.
const cutoffEvery = 5 * time.Minute

// cutoffUnmet counts the episodes the Wanted page lists as below their
// quality profile's cutoff. A Snapshot's reads never overlap, so the
// remembered count needs no lock.
func cutoffUnmet(q db.Querier, profiles wanted.ProfileGetter, now func() time.Time) func(context.Context, *metrics.Set) error {
	var count int
	var at time.Time
	return func(ctx context.Context, s *metrics.Set) error {
		if at.IsZero() || now().Sub(at) >= cutoffEvery {
			eps, err := wanted.CutoffUnmet(ctx, q, profiles)
			if err != nil {
				return err
			}
			count, at = len(eps), now()
		}
		s.Gauge("pilot_episodes_cutoff_unmet", "Monitored episodes whose file is below their quality profile's cutoff. Counted at most every five minutes.", float64(count))
		return nil
	}
}

// disk is what a library's root folder says when asked.
type disk struct {
	libraryID  string
	accessible bool
	free       uint64
	freeKnown  bool
}

func readDisks(ctx context.Context, sqlDB *sql.DB) ([]disk, error) {
	type root struct{ id, path string }
	var roots []root
	err := each(ctx, sqlDB, `SELECT id, root_path FROM libraries ORDER BY name`, func(r *sql.Rows) error {
		var l root
		if err := r.Scan(&l.id, &l.path); err != nil {
			return err
		}
		roots = append(roots, l)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]disk, 0, len(roots))
	for _, l := range roots {
		d := disk{libraryID: l.id}
		// diskspace.Free answers for the nearest existing parent, which for
		// a missing folder (an unmounted disk) is another disk's space.
		if info, err := os.Stat(l.path); err == nil && info.IsDir() {
			d.accessible = true
			if free, err := diskspace.Free(l.path); err == nil {
				d.free, d.freeKnown = free, true
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func diskFigures(ctx context.Context, disks *bounded[[]disk], s *metrics.Set) error {
	list, err := disks.get(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		s.Gauge("pilot_library_accessible", "1 when a library's root folder is there and can be read.", flag(d.accessible), "library_id", d.libraryID)
		if d.freeKnown {
			s.Gauge("pilot_library_free_bytes", "Free space on the disk holding a library's root folder. Absent while the folder can't be read.", float64(d.free), "library_id", d.libraryID)
		}
	}
	return nil
}
