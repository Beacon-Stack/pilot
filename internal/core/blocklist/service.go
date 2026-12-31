// Package blocklist manages the release blocklist used to skip known-bad
// releases. Entries are keyed by GUID or info hash, so a release
// blocklisted from one indexer is also skipped on another.
package blocklist

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/pilot/internal/core/dbutil"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/grablog"
)

// ErrAlreadyBlocklisted is returned when adding a GUID that is already on the blocklist.
var ErrAlreadyBlocklisted = errors.New("release already blocklisted")

// Reason classifies why an entry is on the blocklist. The stall watcher
// uses stall_* reasons, users marking via UI use UserMarked. Reasons that
// start with "stall_", plus ReasonDownloadFailed, count toward the
// auto-re-search circuit breaker.
const (
	ReasonUserMarked        = "user_marked"
	ReasonStallNoPeersEver  = "stall_no_peers_ever"
	ReasonStallActivityLost = "stall_activity_lost"
	// ReasonImportFailed marks releases whose downloaded content can never
	// import (fake .exe/.scr uploads). Deliberately NOT a stall_* prefix:
	// it must not feed the stall circuit breaker.
	ReasonImportFailed = "import_failed"
	// ReasonDownloadFailed marks releases the download client reported as
	// failed (bad NZB, missing articles, torrent error). Counts toward the
	// circuit breaker alongside stall_* reasons.
	ReasonDownloadFailed = "download_failed"
)

// Entry is the domain representation of a blocklist record.
type Entry struct {
	ID           string
	SeriesID     string
	SeriesTitle  string
	EpisodeID    string
	ReleaseGUID  string
	ReleaseTitle string
	IndexerID    string
	Protocol     string
	Size         int64
	AddedAt      time.Time
	Notes        string
	Reason       string
	InfoHash     string
}

// Service manages the release blocklist.
type Service struct {
	q      db.Querier
	logger *slog.Logger
}

// NewService creates a new Service. A nil logger means slog.Default().
func NewService(q db.Querier, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{q: q, logger: logger}
}

// Add inserts a new user-marked blocklist entry. Returns ErrAlreadyBlocklisted
// if the GUID is already present (the unique index on release_guid enforces
// this). For automated stall-detected entries, use AddFromStall instead so
// the reason field is set correctly.
func (s *Service) Add(ctx context.Context, seriesID, episodeID, releaseGUID, releaseTitle, indexerID, protocol string, size int64, notes string) error {
	return s.insert(ctx, insertParams{
		SeriesID:     seriesID,
		EpisodeID:    episodeID,
		ReleaseGUID:  releaseGUID,
		ReleaseTitle: releaseTitle,
		IndexerID:    indexerID,
		Protocol:     protocol,
		Size:         size,
		Notes:        notes,
		Reason:       ReasonUserMarked,
	})
}

// AddFromStall inserts a blocklist entry triggered by Haul's stall
// detection. reason must be one of the stall_* constants; info_hash may
// be empty if unavailable. Idempotent — double-fires are swallowed via
// ErrAlreadyBlocklisted (callers usually treat that as success).
func (s *Service) AddFromStall(ctx context.Context, p StallEntry) error {
	return s.insert(ctx, insertParams(p))
}

// AddFromImportFailure inserts a blocklist entry for a release whose
// downloaded content can never import (e.g. a fake upload delivering a
// .exe). Reason is forced to ReasonImportFailed; InfoHash should be set
// when known so the two-keyed dedup also catches the same payload
// re-listed under a new GUID. Idempotent like AddFromStall.
func (s *Service) AddFromImportFailure(ctx context.Context, p StallEntry) error {
	p.Reason = ReasonImportFailed
	return s.insert(ctx, insertParams(p))
}

// AddFromDownloadFailure inserts a blocklist entry for a release the
// download client reported as failed. Reason is forced to
// ReasonDownloadFailed. Idempotent like AddFromStall.
func (s *Service) AddFromDownloadFailure(ctx context.Context, p StallEntry) error {
	p.Reason = ReasonDownloadFailed
	return s.insert(ctx, insertParams(p))
}

// AddUserMarked inserts a blocklist entry for a download a person asked to
// replace. Reason is forced to ReasonUserMarked, so it does not count
// toward the circuit breaker; InfoHash keeps the same torrent from coming
// back under another indexer's GUID. Idempotent like AddFromStall.
func (s *Service) AddUserMarked(ctx context.Context, p StallEntry) error {
	p.Reason = ReasonUserMarked
	return s.insert(ctx, insertParams(p))
}

// StallEntry is the shape of a stall-triggered blocklist insert.
type StallEntry struct {
	SeriesID     string
	EpisodeID    string
	ReleaseGUID  string
	ReleaseTitle string
	IndexerID    string
	Protocol     string
	Size         int64
	Notes        string
	Reason       string // must be a stall_* constant
	InfoHash     string
}

type insertParams struct {
	SeriesID     string
	EpisodeID    string
	ReleaseGUID  string
	ReleaseTitle string
	IndexerID    string
	Protocol     string
	Size         int64
	Notes        string
	Reason       string
	InfoHash     string
}

func (s *Service) insert(ctx context.Context, p insertParams) error {
	_, err := s.q.CreateBlocklistEntry(ctx, db.CreateBlocklistEntryParams{
		ID:           uuid.New().String(),
		SeriesID:     p.SeriesID,
		EpisodeID:    dbutil.NullableString(p.EpisodeID),
		ReleaseGuid:  p.ReleaseGUID,
		ReleaseTitle: p.ReleaseTitle,
		IndexerID:    dbutil.NullableString(p.IndexerID),
		Protocol:     p.Protocol,
		Size:         p.Size,
		AddedAt:      dbutil.FormatTime(time.Now()),
		Notes:        p.Notes,
		Reason:       p.Reason,
		InfoHash:     dbutil.NullableString(p.InfoHash),
	})
	if err != nil {
		if dbutil.IsUniqueViolation(err) {
			return ErrAlreadyBlocklisted
		}
		return fmt.Errorf("inserting blocklist entry: %w", err)
	}
	s.logger.InfoContext(grablog.For(ctx, p.SeriesID, dbutil.NullableString(p.EpisodeID), nil), "release blocklisted",
		"release", p.ReleaseTitle, "reason", p.Reason, "notes", p.Notes)
	return nil
}

// IsBlocklistedGUIDOrInfoHash reports whether a release is on the blocklist
// under either its original GUID or its info hash. This is the two-keyed
// dedup the search filter uses so a release re-surfaced from a different
// indexer (different GUID, same content) still gets filtered.
func (s *Service) IsBlocklistedGUIDOrInfoHash(ctx context.Context, releaseGUID, infoHash string) (bool, error) {
	count, err := s.q.IsBlocklistedByGuidOrInfoHash(ctx, db.IsBlocklistedByGuidOrInfoHashParams{
		ReleaseGuid: releaseGUID,
		InfoHash:    dbutil.NullableString(infoHash),
	})
	if err != nil {
		return false, fmt.Errorf("checking blocklist by guid/info_hash: %w", err)
	}
	return count > 0, nil
}

// blocklistBatch keeps each IN (...) well under SQLite's parameter limit.
const blocklistBatch = 500

// BlocklistedGUIDs reports which of guids are on the blocklist, in one
// query per 500 GUIDs rather than one per release. GUIDs not in the map
// are not blocklisted.
func (s *Service) BlocklistedGUIDs(ctx context.Context, guids []string) (map[string]bool, error) {
	out := make(map[string]bool)
	for start := 0; start < len(guids); start += blocklistBatch {
		end := min(start+blocklistBatch, len(guids))
		rows, err := s.q.ListBlocklistedGUIDs(ctx, guids[start:end])
		if err != nil {
			return nil, fmt.Errorf("checking blocklist: %w", err)
		}
		for _, g := range rows {
			out[g] = true
		}
	}
	return out, nil
}

// RemoveByGUID removes a blocklist entry by its release GUID. Used by the
// grab-override flow so a user can force-grab a previously-blocklisted
// release and have it disappear from the blocklist in one click.
func (s *Service) RemoveByGUID(ctx context.Context, releaseGUID string) error {
	if err := s.q.DeleteBlocklistEntryByGUID(ctx, releaseGUID); err != nil {
		return fmt.Errorf("deleting blocklist entry by guid: %w", err)
	}
	s.logger.InfoContext(ctx, "release taken off the blocklist to be grabbed anyway")
	return nil
}

// CountRecentStalls counts stall-reason blocklist entries for a given
// (series, episode) within the last 24 hours. Used by the auto-re-search
// circuit breaker to stop after a configurable number of stall retries.
func (s *Service) CountRecentStalls(ctx context.Context, seriesID, episodeID string) (int64, error) {
	return s.q.CountRecentStallsForEpisode(ctx, db.CountRecentStallsForEpisodeParams{
		SeriesID:  seriesID,
		EpisodeID: dbutil.NullableString(episodeID),
	})
}

// IsBlocklisted reports whether a release GUID is on the blocklist.
func (s *Service) IsBlocklisted(ctx context.Context, releaseGUID string) (bool, error) {
	count, err := s.q.IsBlocklisted(ctx, releaseGUID)
	if err != nil {
		return false, fmt.Errorf("checking blocklist: %w", err)
	}
	return count > 0, nil
}

// IsBlocklistedByTitle reports whether a release title is on the blocklist.
func (s *Service) IsBlocklistedByTitle(ctx context.Context, releaseTitle string) (bool, error) {
	count, err := s.q.IsBlocklistedByTitle(ctx, releaseTitle)
	if err != nil {
		return false, fmt.Errorf("checking blocklist by title: %w", err)
	}
	return count > 0, nil
}

// List returns a paginated list of blocklist entries, newest first.
func (s *Service) List(ctx context.Context, page, perPage int) ([]Entry, int64, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 50
	}
	offset := int64((page - 1) * perPage)

	total, err := s.q.CountBlocklist(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("counting blocklist: %w", err)
	}

	rows, err := s.q.ListBlocklist(ctx, db.ListBlocklistParams{
		Limit:  int64(perPage),
		Offset: offset,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("listing blocklist: %w", err)
	}

	entries := make([]Entry, len(rows))
	for i, r := range rows {
		entries[i] = Entry{
			ID:           r.ID,
			SeriesID:     r.SeriesID,
			SeriesTitle:  r.SeriesTitle,
			EpisodeID:    dbutil.NullStringValue(r.EpisodeID),
			ReleaseGUID:  r.ReleaseGuid,
			ReleaseTitle: r.ReleaseTitle,
			IndexerID:    dbutil.NullStringValue(r.IndexerID),
			Protocol:     r.Protocol,
			Size:         r.Size,
			AddedAt:      dbutil.ParseRFC3339(r.AddedAt),
			Notes:        r.Notes,
		}
	}
	return entries, total, nil
}

// Delete removes a single blocklist entry by ID.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.q.DeleteBlocklistEntry(ctx, id); err != nil {
		return fmt.Errorf("deleting blocklist entry %q: %w", id, err)
	}
	s.logger.InfoContext(ctx, "release taken off the blocklist", "blocklist_id", id)
	return nil
}

// Clear removes all blocklist entries.
func (s *Service) Clear(ctx context.Context) error {
	if err := s.q.ClearBlocklist(ctx); err != nil {
		return fmt.Errorf("clearing blocklist: %w", err)
	}
	s.logger.InfoContext(ctx, "blocklist cleared")
	return nil
}
