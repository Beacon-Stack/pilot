-- name: CreateEpisode :one
INSERT INTO episodes (
    id, series_id, season_id, season_number, episode_number,
    absolute_number, air_date, title, overview, monitored, has_file,
    still_path, runtime_minutes
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?,
    ?, ?
)
RETURNING *;

-- name: GetEpisode :one
SELECT * FROM episodes WHERE id = ?;

-- name: ListEpisodesBySeasonID :many
SELECT * FROM episodes WHERE season_id = ? ORDER BY episode_number ASC;

-- name: ListEpisodesBySeriesID :many
SELECT * FROM episodes WHERE series_id = ? ORDER BY season_number ASC, episode_number ASC;

-- name: UpdateEpisode :one
UPDATE episodes SET
    title    = ?,
    overview = ?,
    air_date = ?,
    has_file = ?,
    still_path = ?,
    runtime_minutes = ?
WHERE id = ?
RETURNING *;

-- name: UpdateEpisodeMonitored :exec
UPDATE episodes SET monitored = ? WHERE id = ?;

-- name: UpdateEpisodeHasFile :exec
-- Focused setter for the file-existence reconciler (QW5), which flips
-- has_file=FALSE when the underlying file is gone. Adding it instead
-- of reusing UpdateEpisode avoids a read-modify-write of every metadata
-- field for what is logically a single-bit change.
UPDATE episodes SET has_file = ? WHERE id = ?;

-- name: UpdateEpisodeAbsoluteNumber :exec
-- Backfill or correct the absolute episode number. Used by the refresh
-- path when a series is newly flagged as anime - its existing rows have
-- absolute_number = NULL and need to be filled in retroactively.
UPDATE episodes SET absolute_number = ? WHERE id = ?;

-- name: UpdateEpisodesMonitoredBySeason :exec
UPDATE episodes SET monitored = ? WHERE season_id = ?;

-- name: CountEpisodesBySeriesID :one
SELECT COUNT(*) FROM episodes WHERE series_id = ?;

-- name: CountEpisodesWithFileBySeriesID :one
SELECT COUNT(*) FROM episodes WHERE series_id = ? AND has_file = 1;

-- name: ListEpisodeCountsBySeriesIDs :many
-- Batched episode + file counts for a page of series, so the series list can
-- populate counts in a single round-trip instead of two queries per series.
SELECT series_id,
       COUNT(*) AS total_count,
       COUNT(*) FILTER (WHERE has_file = 1) AS file_count
FROM episodes
WHERE series_id IN (sqlc.slice('series_ids'))
GROUP BY series_id;

-- Missing = aired, no file, and both the episode and its series are
-- monitored (season monitoring cascades to episodes). An unmonitored
-- series' episodes are not wanted, as in Sonarr.

-- name: CountMissingEpisodes :one
SELECT COUNT(*) FROM episodes e
JOIN series s ON s.id = e.series_id
WHERE s.monitored = 1 AND e.monitored = 1 AND e.has_file = 0
  AND e.air_date IS NOT NULL AND e.air_date <= strftime('%Y-%m-%d', 'now');

-- name: ListEpisodesByAirDateRange :many
SELECT e.id, e.series_id, e.season_id, e.season_number, e.episode_number, e.absolute_number, e.air_date, e.title, e.overview, e.monitored, e.has_file, e.still_path, e.runtime_minutes, s.title as series_title
FROM episodes e
JOIN series s ON s.id = e.series_id
WHERE e.air_date >= ? AND e.air_date <= ?
ORDER BY e.air_date ASC, s.title ASC, e.episode_number ASC;

-- name: ListMissingEpisodesWithSeries :many
SELECT e.id, e.series_id, e.season_id, e.season_number, e.episode_number, e.absolute_number, e.air_date, e.title, e.overview, e.monitored, e.has_file, e.still_path, e.runtime_minutes, s.title as series_title, e.held_since
FROM episodes e
JOIN series s ON s.id = e.series_id
WHERE s.monitored = 1 AND e.monitored = 1 AND e.has_file = 0
  AND e.air_date IS NOT NULL AND e.air_date <= strftime('%Y-%m-%d', 'now')
ORDER BY e.air_date DESC
LIMIT ? OFFSET ?;

-- name: HoldEpisode :exec
UPDATE episodes SET held_since = ? WHERE id = ?;

-- name: EndEpisodeHold :exec
UPDATE episodes SET held_since = NULL WHERE id = ?;

-- name: EndEpisodeHoldReturning :one
UPDATE episodes SET held_since = NULL WHERE id = ? RETURNING *;

-- name: EndSeasonHolds :exec
UPDATE episodes SET held_since = NULL WHERE series_id = ? AND season_number = ?;

-- name: GetEpisodeByNumber :one
SELECT * FROM episodes WHERE series_id = ? AND season_number = ? AND episode_number = ?;

-- name: CountHeldEpisodesInSeason :one
SELECT COUNT(*) FROM episodes WHERE series_id = ? AND season_number = ? AND held_since IS NOT NULL;
