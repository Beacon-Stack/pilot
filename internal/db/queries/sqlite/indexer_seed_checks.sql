-- name: RecordIndexerSeedCheck :exec
-- A release whose advertised and tracker-reported seed counts are both
-- known. A later check of the same release replaces the earlier one.
INSERT INTO indexer_seed_checks (indexer_id, release_guid, advertised, verified, checked_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (indexer_id, release_guid) DO UPDATE SET
    advertised = excluded.advertised,
    verified   = excluded.verified,
    checked_at = excluded.checked_at;

-- name: NoteAdvertisedSeeds :exec
-- A grabbed release whose seed count could not be checked beforehand.
-- SetObservedSeeds fills in the other half once it is downloading.
INSERT INTO indexer_seed_checks (indexer_id, release_guid, advertised, verified, checked_at)
VALUES (?, ?, ?, NULL, ?)
ON CONFLICT (indexer_id, release_guid) DO NOTHING;

-- name: SetObservedSeeds :exec
UPDATE indexer_seed_checks
SET verified = ?, checked_at = ?
WHERE indexer_id = ? AND release_guid = ? AND verified IS NULL;

-- name: ListIndexerSeedAccuracy :many
SELECT indexer_id,
       CAST(COUNT(*) AS INTEGER)                      AS samples,
       CAST(COALESCE(SUM(advertised), 0) AS INTEGER)  AS advertised_total,
       CAST(COALESCE(SUM(verified), 0) AS INTEGER)    AS verified_total
FROM indexer_seed_checks
WHERE verified IS NOT NULL AND advertised > 0 AND checked_at >= ?
GROUP BY indexer_id;

-- name: PruneIndexerSeedChecks :exec
DELETE FROM indexer_seed_checks WHERE checked_at < ?;
