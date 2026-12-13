-- +goose Up

-- A file another Beacon app (Atlas) asks to have removed, for a person to
-- review. Pilot never removes on a request alone: the row waits as
-- 'pending' until someone approves it ('removed') or dismisses it.
--
-- size_bytes and modified_at_ns describe the file when the request was
-- made; a file that has changed since is not removed. keep_path is the
-- copy the requester means to keep, when the file is a duplicate.
-- also_paths are other names of the same file (hard links) inside the
-- libraries, removed with it: a JSON array of paths. checking_since is
-- set while an approved request is being carried out; the request stays
-- 'pending' meanwhile, and it is cleared on startup.
CREATE TABLE removal_requests (
    id             TEXT PRIMARY KEY,
    path           TEXT    NOT NULL,
    size_bytes     BIGINT  NOT NULL,
    modified_at_ns BIGINT  NOT NULL DEFAULT 0,
    reason         TEXT    NOT NULL DEFAULT 'other'
                   CHECK (reason IN ('duplicate_title', 'duplicate_identical', 'other')),
    note           TEXT    NOT NULL DEFAULT '',
    keep_path      TEXT    NOT NULL DEFAULT '',
    also_paths     TEXT    NOT NULL DEFAULT '[]',
    requested_by   TEXT    NOT NULL DEFAULT '',
    status         TEXT    NOT NULL DEFAULT 'pending'
                   CHECK (status IN ('pending', 'removed', 'dismissed')),
    -- Why the last attempt to remove it failed; the request stays pending.
    last_error     TEXT    NOT NULL DEFAULT '',
    checking_since TEXT,
    created_at     TEXT    NOT NULL,
    resolved_at    TEXT
);

-- One open request per file.
CREATE UNIQUE INDEX removal_requests_pending_path ON removal_requests(path) WHERE status = 'pending';
CREATE INDEX removal_requests_status ON removal_requests(status, created_at);

-- What was removed through a removal request: enough to find the file in
-- the recycle bin and put it back, or to download it again.
--
-- The series title and episode numbers are copied so the record still
-- reads right after the series is deleted (series_id and episode_id are
-- then NULL). release_link says how the release_* fields were found:
-- 'recorded' when the file's import recorded its grab, 'guessed' when it
-- was taken to be the episode's last completed grab before the file was
-- imported, '' when nothing is known. release_season_pack is set when
-- that release was a season pack.
CREATE TABLE removed_files (
    id                  TEXT PRIMARY KEY,
    removal_request_id  TEXT    NOT NULL DEFAULT '',
    path                TEXT    NOT NULL,
    also_paths          TEXT    NOT NULL DEFAULT '[]',
    size_bytes          BIGINT  NOT NULL,
    series_id           TEXT    REFERENCES series(id) ON DELETE SET NULL,
    episode_id          TEXT    REFERENCES episodes(id) ON DELETE SET NULL,
    series_title        TEXT    NOT NULL DEFAULT '',
    season_number       INTEGER NOT NULL DEFAULT 0,
    episode_number      INTEGER NOT NULL DEFAULT 0,
    episode_title       TEXT    NOT NULL DEFAULT '',
    quality_json        TEXT    NOT NULL DEFAULT '{}',
    imported_at         TEXT    NOT NULL DEFAULT '',
    bin_path            TEXT    NOT NULL,
    removed_at          TEXT    NOT NULL,
    requested_by        TEXT    NOT NULL DEFAULT '',
    reason              TEXT    NOT NULL DEFAULT '',
    note                TEXT    NOT NULL DEFAULT '',
    release_link        TEXT    NOT NULL DEFAULT ''
                        CHECK (release_link IN ('', 'recorded', 'guessed')),
    grab_id             TEXT,
    release_title       TEXT    NOT NULL DEFAULT '',
    release_guid        TEXT    NOT NULL DEFAULT '',
    indexer_id          TEXT,
    protocol            TEXT    NOT NULL DEFAULT '',
    release_size        BIGINT  NOT NULL DEFAULT 0,
    release_season_pack BOOLEAN NOT NULL DEFAULT FALSE,
    -- The download client's id for the download: a torrent's info hash.
    client_item_id      TEXT    NOT NULL DEFAULT '',
    -- What could not be done to the other names, on removal or restore.
    warning             TEXT    NOT NULL DEFAULT '',
    -- Set while the file is being moved back out of the recycle bin.
    restoring_since     TEXT,
    restored_at         TEXT,
    -- Why the last attempt to put it back failed.
    last_error          TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX removed_files_removed_at ON removed_files(removed_at DESC);
CREATE INDEX removed_files_episode_id ON removed_files(episode_id);

-- +goose Down

DROP TABLE IF EXISTS removed_files;
DROP TABLE IF EXISTS removal_requests;
