package queue

import (
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pilot/plugins/downloaders/haul"
)

func TestAssess(t *testing.T) {
	const gb = int64(1) << 30
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		t          haul.Transfer
		age        time.Duration
		slow       bool
		reasonHas  string
		etaSeconds int64
	}{
		{
			name: "crawling with few of the reported seeders connected",
			t:    haul.Transfer{Size: 80 * gb, Downloaded: 36 * gb, DownloadRate: 600_000, TrackerKnown: true, TrackerSeeders: 32, ConnectedSeeds: 3},
			age:  time.Hour, slow: true,
			reasonHas:  "About 22 hours left at this speed: connected to 3 of the 32 seeders trackers report.",
			etaSeconds: 44 * gb / 600_000,
		},
		{
			name: "healthy",
			t:    haul.Transfer{Size: 80 * gb, DownloadRate: 10_000_000, TrackerKnown: true, TrackerSeeders: 40, ConnectedSeeds: 25},
			age:  time.Hour, slow: false, etaSeconds: 80 * gb / 10_000_000,
		},
		{
			name: "too young to judge",
			t:    haul.Transfer{Size: 80 * gb, DownloadRate: 0},
			age:  3 * time.Minute, slow: false,
		},
		{
			name: "stopped, trackers silent",
			t:    haul.Transfer{Size: 10 * gb, Downloaded: gb, ConnectedSeeds: 0},
			age:  time.Hour, slow: true, reasonHas: "Not downloading: connected to 0 seeders.",
		},
		{
			name: "stopped, trackers report nobody",
			t:    haul.Transfer{Size: 10 * gb, TrackerKnown: true},
			age:  time.Hour, slow: true, reasonHas: "Not downloading: trackers report no seeders.",
		},
		{
			name: "metadata not fetched yet",
			t:    haul.Transfer{},
			age:  time.Hour, slow: false,
		},
		{
			name: "days away",
			t:    haul.Transfer{Size: 80 * gb, DownloadRate: 10_000, ConnectedSeeds: 1},
			age:  time.Hour, slow: true, reasonHas: "About 99 days left", etaSeconds: 80 * gb / 10_000,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := assess(c.t, c.age, now)
			if h.Slow != c.slow {
				t.Fatalf("Slow = %v, want %v (reason %q)", h.Slow, c.slow, h.Reason)
			}
			if !strings.Contains(h.Reason, c.reasonHas) || (!c.slow && h.Reason != "") {
				t.Fatalf("Reason = %q, want it to contain %q", h.Reason, c.reasonHas)
			}
			if h.ETASeconds != c.etaSeconds {
				t.Fatalf("ETASeconds = %d, want %d", h.ETASeconds, c.etaSeconds)
			}
		})
	}
}
