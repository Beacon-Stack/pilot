-- +goose Up

-- One row per release an indexer listed whose seed count could be compared
-- with reality: what the indexer advertised, and what trackers reported
-- (NULL until known). Summed per indexer, it shows which indexers' seed
-- counts can be trusted.
CREATE TABLE indexer_seed_checks (
    indexer_id   TEXT    NOT NULL,
    release_guid TEXT    NOT NULL,
    advertised   INTEGER NOT NULL,
    verified     INTEGER,
    checked_at   TEXT    NOT NULL,
    PRIMARY KEY (indexer_id, release_guid)
);

CREATE INDEX idx_indexer_seed_checks_checked_at ON indexer_seed_checks(checked_at);

-- +goose Down

DROP TABLE IF EXISTS indexer_seed_checks;
