package indexer

import (
	"context"
	"math"
	"time"

	db "github.com/beacon-stack/pilot/internal/db/generated"
)

// How an indexer's record is turned into a discount: at least
// minAccuracySamples releases compared in the last accuracyWindow, and
// trackers reporting under discountBelow of what the indexer listed.
const (
	accuracyWindow     = 60 * 24 * time.Hour
	minAccuracySamples = 10
	discountBelow      = 0.75
)

// SeedAccuracy is how an indexer's advertised seed counts have compared
// with what trackers reported for the same releases.
type SeedAccuracy struct {
	Samples    int // releases compared
	Advertised int // seeds the indexer listed, summed over them
	Verified   int // seeds trackers reported, summed over them
}

// Ratio is tracker-reported seeds per advertised seed: 0.4 means the
// indexer lists two and a half times what is there. 0 with no samples.
func (a SeedAccuracy) Ratio() float64 {
	if a.Advertised <= 0 {
		return 0
	}
	return float64(a.Verified) / float64(a.Advertised)
}

// Inflates reports whether the record is long enough and bad enough to
// discount the indexer's unchecked seed counts.
func (a SeedAccuracy) Inflates() bool {
	return a.Samples >= minAccuracySamples && a.Ratio() < discountBelow
}

// SeedAccuracy returns each indexer's record over the last 60 days,
// keyed by indexer ID. Indexers with nothing compared are absent.
func (s *Service) SeedAccuracy(ctx context.Context) map[string]SeedAccuracy {
	out := make(map[string]SeedAccuracy)
	since := time.Now().Add(-accuracyWindow).UTC().Format(time.RFC3339)
	rows, err := s.q.ListIndexerSeedAccuracy(ctx, since)
	if err != nil {
		return out
	}
	for _, r := range rows {
		out[r.IndexerID] = SeedAccuracy{Samples: int(r.Samples), Advertised: int(r.AdvertisedTotal), Verified: int(r.VerifiedTotal)}
	}
	return out
}

// ListedSeeds is the seed count the indexer itself gave for the result,
// whatever has been done to Seeds since.
func (r SearchResult) ListedSeeds() int {
	if r.SeedsVerified || r.SeedsEstimated {
		return r.AdvertisedSeeds
	}
	return r.Seeds
}

// applySeedDiscount scales down the seed counts of releases from
// indexers whose record shows they inflate them. The listed figure moves
// to AdvertisedSeeds and SeedsEstimated is set. Rows already estimated
// or checked with trackers are left alone, so it is safe to run twice.
func applySeedDiscount(results []SearchResult, accuracy map[string]SeedAccuracy) {
	for i := range results {
		r := &results[i]
		a, ok := accuracy[r.IndexerID]
		if !ok || !a.Inflates() || r.SeedsVerified || r.SeedsEstimated || r.Seeds <= 0 {
			continue
		}
		r.AdvertisedSeeds = r.Seeds
		r.SeedsEstimated = true
		r.Seeds = int(math.Round(float64(r.Seeds) * a.Ratio()))
	}
}

// recordSeedChecks stores advertised-versus-reported pairs for releases
// just checked with trackers.
func (s *Service) recordSeedChecks(ctx context.Context, results []SearchResult) {
	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range results {
		if !r.SeedsVerified || r.IndexerID == "" {
			continue
		}
		verified := int64(r.Seeds)
		_ = s.q.RecordIndexerSeedCheck(ctx, db.RecordIndexerSeedCheckParams{
			IndexerID: r.IndexerID, ReleaseGuid: r.GUID,
			Advertised: int64(r.AdvertisedSeeds), Verified: &verified, CheckedAt: now,
		})
	}
	// Old comparisons say little about an indexer today.
	_ = s.q.PruneIndexerSeedChecks(ctx, time.Now().Add(-2*accuracyWindow).UTC().Format(time.RFC3339))
}

// NoteAdvertisedSeeds remembers what an indexer listed for a release
// that is being grabbed without a tracker check, so RecordObservedSeeds
// can complete the comparison once it is downloading.
func (s *Service) NoteAdvertisedSeeds(ctx context.Context, indexerID, guid string, seeds int) {
	if indexerID == "" || guid == "" || seeds <= 0 {
		return
	}
	_ = s.q.NoteAdvertisedSeeds(ctx, db.NoteAdvertisedSeedsParams{
		IndexerID: indexerID, ReleaseGuid: guid, Advertised: int64(seeds),
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

// RecordObservedSeeds completes a comparison started by
// NoteAdvertisedSeeds with the seed count trackers report for the
// download. It does nothing for a release that was never noted or is
// already compared.
func (s *Service) RecordObservedSeeds(ctx context.Context, indexerID, guid string, seeds int) {
	if indexerID == "" || guid == "" {
		return
	}
	verified := int64(seeds)
	_ = s.q.SetObservedSeeds(ctx, db.SetObservedSeedsParams{
		Verified: &verified, CheckedAt: time.Now().UTC().Format(time.RFC3339),
		IndexerID: indexerID, ReleaseGuid: guid,
	})
}
