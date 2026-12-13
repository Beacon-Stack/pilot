-- +goose Up

-- An episode whose last file was removed through a removal request is
-- held: nothing automatic (RSS sync, the search queue, a search of all
-- missing episodes, the stall watcher's re-search) fetches it again. The
-- hold ends when a person asks for the episode, or a file for it is
-- imported. NULL = not held. Monitoring is untouched.
ALTER TABLE episodes ADD COLUMN held_since TEXT;

-- +goose Down
ALTER TABLE episodes DROP COLUMN held_since;
