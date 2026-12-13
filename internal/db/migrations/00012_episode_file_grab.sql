-- +goose Up

-- The grab an episode file was downloaded by, recorded on import. NULL
-- for files imported before this was recorded, or found by a library
-- scan. Not a foreign key: grab history is pruned independently.
ALTER TABLE episode_files ADD COLUMN grab_id TEXT;

-- +goose Down
ALTER TABLE episode_files DROP COLUMN grab_id;
