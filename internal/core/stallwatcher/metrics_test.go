package stallwatcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	db "github.com/beacon-stack/pilot/internal/db/generated"
)

func TestInstrument(t *testing.T) {
	rig := newRig(t)
	m := metrics.New(metrics.Options{App: "pilot"})
	rig.stall.Instrument(m.Registerer())
	scrape := func() string {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	has := func(body string, lines ...string) {
		t.Helper()
		for _, line := range lines {
			if !strings.Contains(body, line+"\n") {
				t.Errorf("the scrape has no line %s", line)
			}
		}
	}

	rig.mock.grabByInfoHash["aa"] = db.GrabHistory{
		ID: "g1", SeriesID: "s1", EpisodeID: ptr("e1"), ReleaseGuid: "guid-1",
		DownloadStatus: "downloading", Source: "auto_search", InfoHash: ptr("aa"),
		GrabbedAt: time.Now().UTC().Format(time.RFC3339),
	}
	rig.mock.grabByInfoHash[""] = db.GrabHistory{
		ID: "g2", DownloadStatus: "queued", GrabbedAt: time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339),
	}
	stall := func(hash string) map[string]any {
		return map[string]any{"info_hash": hash, "reason": "no_peers_ever", "level": 4, "added_at": time.Now().Format(time.RFC3339)}
	}
	rig.haul.setStalls([]map[string]any{stall("aa"), stall("not-ours")})
	if err := rig.stall.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	has(scrape(),
		`pilot_stall_watcher_polls_total{app="pilot",outcome="ok"} 1`,
		`pilot_stalled_torrents{app="pilot"} 2`,
		`pilot_stalled_grabs_total{app="pilot",reason="stall_no_peers_ever"} 1`,
		`pilot_stalled_grabs_total{app="pilot",reason="stall_activity_lost"} 0`,
		`pilot_stall_researches_total{app="pilot"} 1`,
		`pilot_expired_grabs_total{app="pilot"} 1`,
	)

	// With Haul gone, how many are stalled is not known.
	rig.haulServer.Close()
	if err := rig.stall.Tick(context.Background()); err == nil {
		t.Fatal("Haul is down, yet the poll went well")
	}
	body := scrape()
	has(body, `pilot_stall_watcher_polls_total{app="pilot",outcome="failed"} 1`)
	if strings.Contains(body, "pilot_stalled_torrents{") {
		t.Error("the last count is still shown as if it were current")
	}
}
