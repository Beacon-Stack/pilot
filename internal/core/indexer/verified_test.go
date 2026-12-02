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

func TestApplySeedDiscount(t *testing.T) {
	accuracy := map[string]SeedAccuracy{
		"inflator": {Samples: 20, Advertised: 1000, Verified: 250},
		"honest":   {Samples: 20, Advertised: 1000, Verified: 950},
		"new":      {Samples: 3, Advertised: 100, Verified: 10},
	}
	mk := func(guid, idx string, seeds int) SearchResult {
		return SearchResult{Release: plugin.Release{GUID: guid, Seeds: seeds}, IndexerID: idx}
	}
	results := []SearchResult{
		mk("a", "inflator", 80), mk("b", "honest", 80), mk("c", "new", 80), mk("d", "unknown", 80),
		{Release: plugin.Release{GUID: "e", Seeds: 9}, IndexerID: "inflator", SeedsVerified: true, AdvertisedSeeds: 80},
	}
	applySeedDiscount(results, accuracy)
	applySeedDiscount(results, accuracy) // a second pass must not discount again

	a := results[0]
	if a.Seeds != 20 || !a.SeedsEstimated || a.AdvertisedSeeds != 80 || a.ListedSeeds() != 80 {
		t.Fatalf("inflator's release = %+v, want 20 estimated from 80 listed", a)
	}
	for _, r := range results[1:4] {
		if r.Seeds != 80 || r.SeedsEstimated || r.ListedSeeds() != 80 {
			t.Fatalf("%s (%s) should be untouched, got %+v", r.GUID, r.IndexerID, r)
		}
	}
	if e := results[4]; e.Seeds != 9 || e.SeedsEstimated {
		t.Fatalf("a tracker-checked count must not be discounted, got %+v", e)
	}

	// A later tracker check replaces the estimate and keeps the listed figure.
	applyVerifiedSeeds(results[:1], map[string]VerifiedSeeds{"a": {Seeders: 31}}, nil)
	if a := results[0]; a.Seeds != 31 || a.SeedsEstimated || !a.SeedsVerified || a.AdvertisedSeeds != 80 {
		t.Fatalf("after a check = %+v, want 31 verified with 80 listed", a)
	}
}
