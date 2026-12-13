-- name: CreateRemovalRequest :one
INSERT INTO removal_requests (id, path, size_bytes, modified_at_ns, reason, note, keep_path, also_paths, requested_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdatePendingRemovalRequest :one
-- A file marked again: the new request's details replace the old ones.
UPDATE removal_requests
SET size_bytes = ?, modified_at_ns = ?, reason = ?, note = ?, keep_path = ?, also_paths = ?, requested_by = ?, last_error = ''
WHERE id = ? AND status = 'pending' AND checking_since IS NULL
RETURNING *;

-- name: GetRemovalRequest :one
SELECT * FROM removal_requests WHERE id = ?;

-- name: GetPendingRemovalRequestByPath :one
SELECT * FROM removal_requests WHERE path = ? AND status = 'pending';

-- name: ListRemovalRequestsByStatus :many
SELECT * FROM removal_requests WHERE status = ? ORDER BY created_at DESC, id LIMIT ?;

-- name: CountPendingRemovalRequests :one
SELECT COUNT(*) FROM removal_requests WHERE status = 'pending';

-- name: StartRemovalCheck :execrows
-- Claims a waiting request for removal; 0 rows when it is not waiting or
-- is already being removed.
UPDATE removal_requests SET checking_since = ?, last_error = ''
WHERE id = ? AND status = 'pending' AND checking_since IS NULL;

-- name: FailRemovalCheck :exec
UPDATE removal_requests SET checking_since = NULL, last_error = ? WHERE id = ?;

-- name: ClearRemovalChecks :exec
-- On startup: a removal that was under way when Pilot stopped did not
-- finish, and the request waits again.
UPDATE removal_requests
SET checking_since = NULL, last_error = 'Pilot stopped before this file was removed. Check the file and try again.'
WHERE checking_since IS NOT NULL;

-- name: ResolveRemovalRequest :execrows
UPDATE removal_requests SET status = ?, resolved_at = ?, last_error = '', checking_since = NULL
WHERE id = ? AND status = 'pending';

-- name: SetRemovalRequestError :exec
UPDATE removal_requests SET last_error = ? WHERE id = ?;
