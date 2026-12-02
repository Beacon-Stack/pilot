package indexer

import (
	"strings"
	"testing"

	"github.com/beacon-stack/pilot/pkg/plugin"
)

func TestApplyVerifiedSeeds(t *testing.T) {
	mk := func(guid string, score, seeds int, reasons ...string) SearchResult {
		return SearchResult{
			Release:       plugin.Release{GUID: guid, Seeds: seeds, Peers: 1},
			IndexerID:     "idx",
			QualityScore:  score,
			FilterReasons: reasons,
		}
	}
	results := []SearchResult{
		mk("inflated", 100, 80),
		mk("honest", 100, 30),
		mk("revived", 100, 0, "below minimum seeders (0 < 5)", "blocklisted"),
		mk("unchecked", 100, 20),
		mk("better-quality", 200, 6),
	}
	applyVerifiedSeeds(results, map[string]VerifiedSeeds{
		"inflated":       {Seeders: 2, Leechers: 7},
		"honest":         {Seeders: 41, Leechers: 3},
		"revived":        {Seeders: 25, Leechers: 0},
		"better-quality": {Seeders: 6},
	}, map[string]int{"idx": 5})

	var order []string
	byGUID := map[string]SearchResult{}
	for _, r := range results {
		order = append(order, r.GUID)
		byGUID[r.GUID] = r
	}
	// Quality still comes first; verified seeds settle the ties.
	if got, want := strings.Join(order, ","), "better-quality,honest,revived,unchecked,inflated"; got != want {
		t.Fatalf("order = %s, want %s", got, want)
	}

	inflated := byGUID["inflated"]
	if !inflated.SeedsVerified || inflated.Seeds != 2 || inflated.Peers != 7 || inflated.AdvertisedSeeds != 80 {
		t.Fatalf("inflated = %+v, want verified 2 seeds / 7 peers with 80 advertised", inflated)
	}
	if len(inflated.FilterReasons) != 1 || !strings.Contains(inflated.FilterReasons[0], "2 < 5, checked with trackers") {
		t.Fatalf("a release trackers report under the minimum must be flagged, got %v", inflated.FilterReasons)
	}

	revived := byGUID["revived"]
	if len(revived.FilterReasons) != 1 || revived.FilterReasons[0] != "blocklisted" {
		t.Fatalf("a verified count over the minimum clears only the seeders flag, got %v", revived.FilterReasons)
	}

	unchecked := byGUID["unchecked"]
	if unchecked.SeedsVerified || unchecked.Seeds != 20 || unchecked.AdvertisedSeeds != 0 {
		t.Fatalf("a release trackers didn't answer about must be untouched, got %+v", unchecked)
	}
}
