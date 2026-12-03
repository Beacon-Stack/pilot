package importer

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/beacon-stack/pilot/internal/core/subtitles"
)

// An import asks the subtitle service to keep the new file subtitled, and
// an upgrade to a different filename tells it the old file is gone.
func TestImport_TellsSubtitleService(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	var others []string
	morse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/requests" {
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			requests = append(requests, body)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		others = append(others, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		_, _ = w.Write([]byte(`[{"id":"m-old"}]`))
	}))
	t.Cleanup(morse.Close)

	f := newRetryFixture(t)
	subs := subtitles.New("pilot", func(context.Context) (subtitles.Endpoint, bool, error) {
		return subtitles.Endpoint{URL: morse.URL}, true, nil
	}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.svc.SetSubtitles(subs)
	ctx := context.Background()
	dl := filepath.Join(t.TempDir(), "dl")

	src, size := writeSource(t, dl, "Show.S01E01.720p.WEB.x264-GRP.mkv", "old 720p bytes")
	if err := f.svc.AttachFile(ctx, "ep-1", "series-1", src, size, q720); err != nil {
		t.Fatal(err)
	}
	subs.Wait()
	first := f.filesFor("ep-1")[0]

	mu.Lock()
	if len(requests) != 1 {
		t.Fatalf("subtitle requests after one import = %d, want 1", len(requests))
	}
	got := requests[0]
	mu.Unlock()
	if got["media_type"] != "episode" || got["file_path"] != first || got["release_name"] != "Show.S01E01.720p.WEB.x264-GRP" {
		t.Fatalf("request = %v, want an episode request for %s named after the release", got, first)
	}
	if got["season"] != float64(1) || got["episode"] != float64(1) || got["title"] == "" {
		t.Fatalf("request = %v, want the series title with season 1 episode 1", got)
	}
	source, _ := got["source"].(map[string]any)
	if source["service"] != "pilot" || source["id"] == "" {
		t.Fatalf("source = %v, want pilot and the file's ID", source)
	}

	newSrc, newSize := writeSource(t, dl, "Show.S01E01.1080p.BluRay.mkv", "new 1080p bytes, larger")
	if err := f.svc.AttachFile(ctx, "ep-1", "series-1", newSrc, newSize, q1080); err != nil {
		t.Fatal(err)
	}
	subs.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("subtitle requests after the upgrade = %d, want 2", len(requests))
	}
	joined := strings.Join(others, "\n")
	if !strings.Contains(joined, "GET /api/v1/media?ids="+source["id"].(string)+"&source=pilot") ||
		!strings.Contains(joined, "DELETE /api/v1/media/m-old?delete_files=true") {
		t.Fatalf("the replaced file was not reported as removed; other calls:\n%s", joined)
	}
}
