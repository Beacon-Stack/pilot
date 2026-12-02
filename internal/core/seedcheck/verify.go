package seedcheck

import (
	"context"
	"time"

	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// verifyTimeout bounds one round of checks. Haul gives each tracker a
// few seconds; this only stops a stuck Haul from holding a search up.
const verifyTimeout = 20 * time.Second

// VerifyResults swaps the advertised seed counts of the first max
// checkable torrent results that keep accepts (nil accepts all) for what
// trackers report,
// re-flagging and re-ordering results in place. See
// indexer.Service.ApplyVerifiedSeeds for what changes.
//
// It returns how many releases it asked about and how many the trackers
// answered for. On an error results are untouched; ErrUnavailable means
// there is no Haul to ask.
func (s *Service) VerifyResults(ctx context.Context, indexerSvc *indexer.Service, results []indexer.SearchResult, max int, keep func(indexer.SearchResult) bool) (asked, answered int, err error) {
	var candidates []Candidate
	for _, r := range results {
		if len(candidates) == max {
			break
		}
		if r.Protocol != plugin.ProtocolTorrent || (keep != nil && !keep(r)) {
			continue
		}
		// Releases with no info hash don't use up the allowance.
		c := Candidate{GUID: r.GUID, DownloadURL: r.DownloadURL}
		if c.Checkable() {
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		return 0, 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	verdicts, err := s.Check(ctx, candidates)
	if err != nil {
		return len(candidates), 0, err
	}
	verified := make(map[string]indexer.VerifiedSeeds, len(verdicts))
	for guid, v := range verdicts {
		verified[guid] = indexer.VerifiedSeeds{Seeders: v.Seeders, Leechers: v.Leechers}
	}
	indexerSvc.ApplyVerifiedSeeds(ctx, results, verified)
	return len(candidates), len(verified), nil
}
