-- +goose Up

-- Whether a season that appears after the series was added starts out
-- monitored. Series already in the library keep following their latest
-- season: monitored there means new seasons are wanted too.
ALTER TABLE series ADD COLUMN monitor_new_seasons BOOLEAN NOT NULL DEFAULT TRUE;

UPDATE series SET monitor_new_seasons = COALESCE((
    SELECT se.monitored FROM seasons se
    WHERE se.series_id = series.id AND se.season_number > 0
    ORDER BY se.season_number DESC
    LIMIT 1
), FALSE);

-- +goose Down
ALTER TABLE series DROP COLUMN monitor_new_seasons;
