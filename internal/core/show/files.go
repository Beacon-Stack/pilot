package show

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/pilot/internal/core/renamer"
	db "github.com/beacon-stack/pilot/internal/db/generated"
)

// RenameSettings holds the format configuration for renaming files.
type RenameSettings struct {
	EpisodeFormat      string
	SeriesFolderFormat string
	SeasonFolderFormat string
	ColonReplacement   renamer.ColonReplacement
}

// RenamePreview describes a single file rename operation (or proposed rename
// when dry_run=true).
type RenamePreview struct {
	FileID  string
	OldPath string
	NewPath string
	// Extras are subtitle files that move with the episode file.
	Extras []RenameMove
}

// RenameMove is one extra file (a subtitle) moved alongside a rename.
type RenameMove struct {
	OldPath string
	NewPath string
}

// Recycler removes a file, into the recycle bin when one is set.
// Implemented by recyclebin.Service.
type Recycler interface {
	Delete(ctx context.Context, path, libraryRoot string) (recycledTo string, err error)
}

// SetRecycler installs the recycle bin used when a file is deleted from
// disk. Without one, files are deleted permanently.
func (s *Service) SetRecycler(r Recycler) { s.recycle = r }

// libraryRootFor returns the root folder of the series' library, or "".
func (s *Service) libraryRootFor(ctx context.Context, seriesID string) string {
	series, err := s.q.GetSeries(ctx, seriesID)
	if err != nil {
		return ""
	}
	lib, err := s.q.GetLibrary(ctx, series.LibraryID)
	if err != nil {
		return ""
	}
	return lib.RootPath
}

// ListFiles returns all episode files associated with the given series ID.
func (s *Service) ListFiles(ctx context.Context, seriesID string) ([]db.EpisodeFile, error) {
	files, err := s.q.ListEpisodeFilesBySeriesID(ctx, seriesID)
	if err != nil {
		return nil, fmt.Errorf("list episode files for series %q: %w", seriesID, err)
	}
	return files, nil
}

// DeleteFile removes an episode_file record.  When deleteFromDisk is true it
// also removes the underlying file from the filesystem. The episode is
// marked as having no file only when this was its last one.
func (s *Service) DeleteFile(ctx context.Context, fileID string, deleteFromDisk bool) error {
	return s.DeleteFileWith(ctx, fileID, DeleteFileOptions{FromDisk: deleteFromDisk})
}

// DeleteFileOptions says how DeleteFileWith treats the file and its
// episode.
type DeleteFileOptions struct {
	// FromDisk removes the file itself too, into the recycle bin when one
	// is set. A file that cannot be removed keeps its record.
	FromDisk bool
	// Hold holds the episode when its last file goes: nothing automatic
	// fetches it again until a person asks (see EndHold).
	Hold bool
}

// DeleteFileWith removes an episode_file record as DeleteFile does, with
// options.
func (s *Service) DeleteFileWith(ctx context.Context, fileID string, opts DeleteFileOptions) error {
	f, err := s.q.GetEpisodeFile(ctx, fileID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFileNotFound
		}
		return fmt.Errorf("get episode file %q: %w", fileID, err)
	}

	if opts.FromDisk {
		if s.recycle != nil {
			if _, rmErr := s.recycle.Delete(ctx, f.Path, s.libraryRootFor(ctx, f.SeriesID)); rmErr != nil {
				return fmt.Errorf("remove file from disk %q: %w", f.Path, rmErr)
			}
		} else if rmErr := os.Remove(f.Path); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("remove file from disk %q: %w", f.Path, rmErr)
		}
	}

	if err := s.q.DeleteEpisodeFile(ctx, fileID); err != nil {
		return fmt.Errorf("delete episode_file record %q: %w", fileID, err)
	}
	s.subs.Removed(ctx, fileID, opts.FromDisk)

	s.logger.InfoContext(ctx, "episode file deleted", "series_id", f.SeriesID, "episode_id", f.EpisodeID,
		"path", f.Path, "from_disk", opts.FromDisk, "held", opts.Hold)

	// The episode still has a file while another one is recorded for it.
	remaining, err := s.q.ListEpisodeFilesByEpisodeID(ctx, f.EpisodeID)
	if err != nil {
		return fmt.Errorf("list remaining files of episode %q: %w", f.EpisodeID, err)
	}
	if len(remaining) > 0 {
		return nil
	}
	if err := s.q.UpdateEpisodeHasFile(ctx, db.UpdateEpisodeHasFileParams{HasFile: false, ID: f.EpisodeID}); err != nil {
		return fmt.Errorf("clear has_file on episode %q: %w", f.EpisodeID, err)
	}
	if opts.Hold {
		now := time.Now().UTC().Format(time.RFC3339)
		if err := s.q.HoldEpisode(ctx, db.HoldEpisodeParams{HeldSince: &now, ID: f.EpisodeID}); err != nil {
			return fmt.Errorf("hold episode %q: %w", f.EpisodeID, err)
		}
	}
	return nil
}

// EndHold ends an episode's hold, so Pilot fetches it again as usual, and
// returns the episode. Call it when a person asks for the episode. An
// episode that is not held is fine; one that does not exist is
// ErrNotFound.
func (s *Service) EndHold(ctx context.Context, episodeID string) (Episode, error) {
	row, err := s.q.EndEpisodeHoldReturning(ctx, episodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return Episode{}, ErrNotFound
	}
	if err != nil {
		return Episode{}, fmt.Errorf("end hold on episode %q: %w", episodeID, err)
	}
	return rowToEpisode(row), nil
}

// EndSeasonHolds ends the holds of every episode of a season: a person
// asked for the whole season.
func (s *Service) EndSeasonHolds(ctx context.Context, seriesID string, season int) error {
	if err := s.q.EndSeasonHolds(ctx, db.EndSeasonHoldsParams{SeriesID: seriesID, SeasonNumber: int64(season)}); err != nil {
		return fmt.Errorf("end holds of season %d of series %q: %w", season, seriesID, err)
	}
	return nil
}

// HeldInSeason returns how many episodes of a season are held.
func (s *Service) HeldInSeason(ctx context.Context, seriesID string, season int) (int64, error) {
	return s.q.CountHeldEpisodesInSeason(ctx, db.CountHeldEpisodesInSeasonParams{SeriesID: seriesID, SeasonNumber: int64(season)})
}

// EpisodeByNumber returns a series' episode by its season and episode
// numbers, or ErrNotFound.
func (s *Service) EpisodeByNumber(ctx context.Context, seriesID string, season, episode int) (Episode, error) {
	row, err := s.q.GetEpisodeByNumber(ctx, db.GetEpisodeByNumberParams{
		SeriesID: seriesID, SeasonNumber: int64(season), EpisodeNumber: int64(episode),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Episode{}, ErrNotFound
	}
	if err != nil {
		return Episode{}, fmt.Errorf("get episode S%02dE%02d: %w", season, episode, err)
	}
	return rowToEpisode(row), nil
}

// RestoredFile is a file put back on disk after it was removed, with what
// was known of it before.
type RestoredFile struct {
	EpisodeID   string
	SeriesID    string
	Path        string
	SizeBytes   int64
	QualityJSON string
	ImportedAt  string
	GrabID      *string
}

// RestoreFile makes the record of a file that was removed and is back on
// disk, marks its episode as having a file and ends its hold. It returns
// the new record's id.
func (s *Service) RestoreFile(ctx context.Context, f RestoredFile) (string, error) {
	id := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339)
	importedAt := f.ImportedAt
	if importedAt == "" {
		importedAt = now
	}
	if _, err := s.q.CreateEpisodeFile(ctx, db.CreateEpisodeFileParams{
		ID: id, EpisodeID: f.EpisodeID, SeriesID: f.SeriesID, Path: f.Path, SizeBytes: f.SizeBytes,
		QualityJson: f.QualityJSON, ImportedAt: importedAt, IndexedAt: now, GrabID: f.GrabID,
	}); err != nil {
		return "", fmt.Errorf("record restored file: %w", err)
	}
	if err := s.q.UpdateEpisodeHasFile(ctx, db.UpdateEpisodeHasFileParams{HasFile: true, ID: f.EpisodeID}); err != nil {
		return id, fmt.Errorf("mark episode %q as having a file: %w", f.EpisodeID, err)
	}
	if err := s.q.EndEpisodeHold(ctx, f.EpisodeID); err != nil {
		return id, fmt.Errorf("end hold on episode %q: %w", f.EpisodeID, err)
	}
	return id, nil
}

// RenameFiles computes (and optionally applies) renames for all episode files
// belonging to a series based on the naming format settings.
func (s *Service) RenameFiles(ctx context.Context, seriesID string, settings RenameSettings, dryRun bool) ([]RenamePreview, error) {
	series, err := s.Get(ctx, seriesID)
	if err != nil {
		return nil, err
	}

	lib, err := s.q.GetLibrary(ctx, series.LibraryID)
	if err != nil {
		return nil, fmt.Errorf("loading library: %w", err)
	}

	files, err := s.q.ListEpisodeFilesBySeriesID(ctx, seriesID)
	if err != nil {
		return nil, fmt.Errorf("listing episode files: %w", err)
	}

	if len(files) == 0 {
		return nil, nil
	}

	// Library-level format overrides win, as they do on import; otherwise
	// a rename would undo the names the importer just gave.
	if lib.NamingFormat != nil && *lib.NamingFormat != "" {
		settings.EpisodeFormat = *lib.NamingFormat
	}
	if lib.FolderFormat != nil && *lib.FolderFormat != "" {
		settings.SeriesFolderFormat = *lib.FolderFormat
	}

	rSeries := renamer.Series{Title: series.Title, Year: int(series.Year)}
	colon := settings.ColonReplacement

	var previews []RenamePreview
	var renameErrors []string

	for _, f := range files {
		// Look up the episode for this file.
		ep, epErr := s.q.GetEpisode(ctx, f.EpisodeID)
		if epErr != nil {
			s.logger.WarnContext(ctx, "rename: episode not found for file", "file_id", f.ID, "episode_id", f.EpisodeID)
			continue
		}

		ext := filepath.Ext(f.Path)
		airDate := ""
		if ep.AirDate != nil {
			airDate = *ep.AirDate
		}

		newPath := renamer.DestPath(
			lib.RootPath,
			settings.EpisodeFormat,
			settings.SeriesFolderFormat,
			settings.SeasonFolderFormat,
			rSeries,
			renamer.Episode{
				SeasonNumber:  int(ep.SeasonNumber),
				EpisodeNumber: int(ep.EpisodeNumber),
				Title:         ep.Title,
				AirDate:       airDate,
			},
			renameQuality(f),
			colon,
			ext,
		)

		if newPath == f.Path {
			continue // already correct
		}

		extras := subtitleMoves(f.Path, newPath)
		previews = append(previews, RenamePreview{
			FileID:  f.ID,
			OldPath: f.Path,
			NewPath: newPath,
			Extras:  extras,
		})

		if !dryRun {
			// Create destination directory.
			if mkErr := os.MkdirAll(filepath.Dir(newPath), 0o755); mkErr != nil {
				renameErrors = append(renameErrors, fmt.Sprintf("mkdir %s: %v", filepath.Dir(newPath), mkErr))
				continue
			}

			// Check target doesn't exist.
			if _, statErr := os.Stat(newPath); statErr == nil {
				renameErrors = append(renameErrors, fmt.Sprintf("target already exists: %s", newPath))
				continue
			}

			if renameErr := os.Rename(f.Path, newPath); renameErr != nil {
				renameErrors = append(renameErrors, fmt.Sprintf("rename %s → %s: %v", f.Path, newPath, renameErr))
				continue
			}

			// Update path in DB.
			if dbErr := s.q.UpdateEpisodeFilePath(ctx, db.UpdateEpisodeFilePathParams{
				Path: newPath,
				ID:   f.ID,
			}); dbErr != nil {
				renameErrors = append(renameErrors, fmt.Sprintf("db update %s: %v", f.ID, dbErr))
			}

			s.logger.InfoContext(ctx, "renamed episode file", "series_id", seriesID, "episode_id", f.EpisodeID, "old", f.Path, "new", newPath)
			s.subs.Moved(ctx, f.Path, newPath)

			// Subtitles follow their episode. Never overwrite: an existing
			// target is reported and the subtitle stays where it is.
			for _, m := range extras {
				if _, statErr := os.Lstat(m.NewPath); statErr == nil {
					renameErrors = append(renameErrors, fmt.Sprintf("subtitle target already exists: %s", m.NewPath))
					continue
				}
				if mvErr := os.Rename(m.OldPath, m.NewPath); mvErr != nil {
					renameErrors = append(renameErrors, fmt.Sprintf("rename %s → %s: %v", m.OldPath, m.NewPath, mvErr))
					continue
				}
				s.logger.InfoContext(ctx, "moved subtitle with episode", "old", m.OldPath, "new", m.NewPath)
			}
		}
	}

	if len(renameErrors) > 0 {
		s.logger.WarnContext(ctx, "rename: some files were not renamed", "series_id", seriesID, "title", series.Title, "problems", renameErrors)
		return previews, fmt.Errorf("rename errors: %s", strings.Join(renameErrors, "; "))
	}
	return previews, nil
}
