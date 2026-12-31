package v1

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/dbutil"
	"github.com/beacon-stack/pilot/internal/core/seedcheck"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/parser"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// replaceDeps is what replacing a stalled download needs. The steps are
// named by what is used of them, so their order can be tested without
// indexers or a download client.
type replaceDeps struct {
	activeGrabs   func(ctx context.Context) ([]db.GrabHistory, error)
	lookupEpisode func(ctx context.Context, episodeID string) (season, episode int, err error)
	search        func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error)
	block         func(ctx context.Context, e blocklist.StallEntry) error
	remove        func(ctx context.Context, clientID, itemID string) error
	markFailed    func(ctx context.Context, grabID string) error
	logger        *slog.Logger
}

func newReplaceDeps(deps autoSearchDeps, logger *slog.Logger) replaceDeps {
	return replaceDeps{
		activeGrabs: deps.IndexerSvc.ActiveGrabs,
		lookupEpisode: func(ctx context.Context, id string) (int, int, error) {
			ep, err := deps.ShowSvc.GetEpisode(ctx, id)
			if err != nil {
				return 0, 0, err
			}
			return ep.SeasonNumber, ep.EpisodeNumber, nil
		},
		search: func(ctx context.Context, p autoSearchParams) (*autoSearchResultBody, error) {
			return runAutoSearchAndGrab(ctx, deps, p)
		},
		block: func(ctx context.Context, e blocklist.StallEntry) error {
			if deps.BlocklistSvc == nil {
				return nil
			}
			return deps.BlocklistSvc.AddUserMarked(ctx, e)
		},
		remove: func(ctx context.Context, clientID, itemID string) error {
			if deps.DownloaderSvc == nil {
				return nil
			}
			client, err := deps.DownloaderSvc.ClientFor(ctx, clientID)
			if err != nil {
				return err
			}
			return client.Remove(ctx, itemID, false)
		},
		markFailed: func(ctx context.Context, grabID string) error {
			return deps.IndexerSvc.UpdateGrabStatus(ctx, grabID, "failed")
		},
		logger: logger,
	}
}

// replacing holds the grabs being replaced right now. A person and the
// stall watcher can ask for the same one at the same time; the second is
// turned away, or both would start a download.
var replacing sync.Map // grab ID -> struct{}

// replaceGrab looks for another release of what grab was downloading and
// swaps to it. The old torrent is removed only once the new one is in the
// download client: when nothing is found, or the client refuses it, the
// old torrent and its grab stay exactly as they were. What was downloaded
// stays on disk.
func replaceGrab(ctx context.Context, d replaceDeps, grab db.GrabHistory, source string) (*autoSearchResultBody, error) {
	if _, busy := replacing.LoadOrStore(grab.ID, struct{}{}); busy {
		return &autoSearchResultBody{Result: "skipped", Reason: "Pilot is already looking for another release"}, nil
	}
	defer replacing.Delete(grab.ID)

	active, err := d.activeGrabs(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range active {
		if other.ID != grab.ID && sameTarget(grab, other) {
			return &autoSearchResultBody{Result: "skipped", Reason: "already downloading another release: " + other.ReleaseTitle}, nil
		}
	}

	p, reason, err := replacementSearch(ctx, d, grab)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return &autoSearchResultBody{Result: "no_match", Reason: reason}, nil
	}
	p.Source = source

	res, err := d.search(ctx, p)
	if err != nil || res.Result != "grabbed" {
		return res, err
	}

	// The new release is downloading. Finish the swap even if whoever
	// asked has stopped waiting, or both torrents would stay.
	ctx = context.WithoutCancel(ctx)
	err = d.block(ctx, blocklist.StallEntry{
		SeriesID:     grab.SeriesID,
		EpisodeID:    dbutil.NullStringValue(grab.EpisodeID),
		ReleaseGUID:  grab.ReleaseGuid,
		ReleaseTitle: grab.ReleaseTitle,
		IndexerID:    dbutil.NullStringValue(grab.IndexerID),
		Protocol:     grab.Protocol,
		Size:         grab.Size,
		Notes:        "stalled in the download client and replaced by " + res.ReleaseTitle,
		InfoHash:     dbutil.NullStringValue(grab.InfoHash),
	})
	if err != nil && !errors.Is(err, blocklist.ErrAlreadyBlocklisted) {
		d.logger.WarnContext(ctx, "replace: could not blocklist the stalled release", "release", grab.ReleaseTitle, "error", err)
	}
	if err := d.markFailed(ctx, grab.ID); err != nil {
		d.logger.WarnContext(ctx, "replace: could not close the stalled grab", "release", grab.ReleaseTitle, "error", err)
	}
	if grab.DownloadClientID != nil && grab.ClientItemID != nil {
		err := d.remove(ctx, *grab.DownloadClientID, *grab.ClientItemID)
		if err != nil && !errors.Is(err, plugin.ErrItemNotFound) {
			d.logger.WarnContext(ctx, "replace: could not remove the stalled download from its client", "release", grab.ReleaseTitle, "error", err)
			out := *res
			out.Reason = "the stalled download could not be removed from its client: " + err.Error()
			return &out, nil
		}
	}
	d.logger.InfoContext(ctx, "replace: swapped a stalled download", "stalled_grab_id", grab.ID, "removed", grab.ReleaseTitle, "grabbed", res.ReleaseTitle, "source", source)
	return res, nil
}

// sameTarget reports whether two grabs download the same thing: the same
// episode, or a pack of the same season.
func sameTarget(a, b db.GrabHistory) bool {
	if a.SeriesID != b.SeriesID {
		return false
	}
	if a.EpisodeID != nil || b.EpisodeID != nil {
		return dbutil.NullStringValue(a.EpisodeID) == dbutil.NullStringValue(b.EpisodeID)
	}
	pa, pb := parser.Parse(a.ReleaseTitle).EpisodeInfo, parser.Parse(b.ReleaseTitle).EpisodeInfo
	return pa.IsSeasonPack && pb.IsSeasonPack && grabSeason(a, pa) == grabSeason(b, pb)
}

func grabSeason(g db.GrabHistory, parsed parser.EpisodeInfo) int {
	if g.SeasonNumber != nil {
		return int(*g.SeasonNumber)
	}
	return parsed.Season
}

// replacementSearch works out what to search for to replace grab: its
// episode, never a pack that would download the season's other episodes
// again, or a pack of its season, never a lone episode. reason is set
// when that can't be told, and searching would fetch something else.
func replacementSearch(ctx context.Context, d replaceDeps, grab db.GrabHistory) (p autoSearchParams, reason string, err error) {
	parsed := parser.Parse(grab.ReleaseTitle).EpisodeInfo
	p = autoSearchParams{
		SeriesID:  grab.SeriesID,
		EpisodeID: dbutil.NullStringValue(grab.EpisodeID),
		Season:    grabSeason(grab, parsed),
		Replaces:  &grab,
	}
	switch {
	case p.EpisodeID != "":
		p.Season, p.Episode, err = d.lookupEpisode(ctx, p.EpisodeID)
		if err != nil {
			return p, "", err
		}
		p.Packs = packsNever
		if parsed.IsSeasonPack {
			// The stalled release was itself a pack grabbed for this episode.
			p.Packs = packsAllowed
		}
	case len(parsed.Episodes) > 0:
		p.Episode = parsed.Episodes[0]
		p.Packs = packsNever
	case parsed.AbsoluteEpisode > 0:
		return p, "Pilot has no record of which episode this download was for", nil
	default:
		p.Packs = packsOnly
	}
	if p.Season <= 0 {
		// Season 0 searches by title alone and would accept any episode.
		return p, "Pilot cannot look for another release of a special, or of a download with no known season", nil
	}
	return p, "", nil
}

// isReplaced reports whether a search result is the stalled release being
// replaced, possibly listed by another indexer. Info hashes decide when
// both are known; otherwise the same title counts as the same release.
func isReplaced(old *db.GrabHistory, guid, title, infoHash string) bool {
	if guid != "" && guid == old.ReleaseGuid {
		return true
	}
	if oldHash := dbutil.NullStringValue(old.InfoHash); oldHash != "" && infoHash != "" {
		return strings.EqualFold(oldHash, infoHash)
	}
	return strings.EqualFold(title, old.ReleaseTitle)
}

// resultHash is the info hash a result's link names, "" when it doesn't.
func resultHash(downloadURL string) string {
	return seedcheck.Candidate{DownloadURL: downloadURL}.Hash()
}
