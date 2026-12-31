package subtitles

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type call struct {
	Method, Path, Query, Key string
	Body                     map[string]any
}

// fakeMorse records what it is sent and answers like Morse.
func fakeMorse(t *testing.T) (*httptest.Server, func() []call) {
	t.Helper()
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Key: r.Header.Get("X-Api-Key")}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &c.Body)
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/requests":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"m1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/media":
			_, _ = w.Write([]byte(`[{"id":"m1"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/media/moved":
			w.WriteHeader(http.StatusNotFound) // never tracked: not an error
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []call {
		mu.Lock()
		defer mu.Unlock()
		return append([]call(nil), calls...)
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestRequestBody pins the body of Morse's POST /api/v1/requests. Morse's
// side of the contract is TestRequests_EndToEnd in its repo; change both
// together.
func TestRequestBody(t *testing.T) {
	srv, calls := fakeMorse(t)
	c := New("pilot", func(context.Context) (Endpoint, bool, error) {
		return Endpoint{URL: srv.URL, APIKey: "k"}, true, nil
	}, nil, quiet())

	c.Imported(context.Background(), Video{
		FileID: "file-1", Path: "/data/tv/Show/Season 01/Show.S01E02.mkv", Episode: true,
		Title: "Show", Year: 2022, Season: 1, Number: 2, EpisodeTitle: "Second", TVDBID: "81189", TMDBID: "1396",
		ReleaseName: "Show.S01E02.1080p.WEB.x264-GRP", ReleaseGroup: "GRP",
	})
	c.Wait()

	got := calls()
	if len(got) != 1 || got[0].Method != http.MethodPost || got[0].Path != "/api/v1/requests" || got[0].Key != "k" {
		t.Fatalf("calls = %+v, want one authenticated POST /api/v1/requests", got)
	}
	want := map[string]any{
		"media_type": "episode", "file_path": "/data/tv/Show/Season 01/Show.S01E02.mkv",
		"title": "Show", "year": float64(2022), "season": float64(1), "episode": float64(2),
		"episode_title": "Second", "tvdb_id": "81189", "tmdb_id": "1396",
		"release_name": "Show.S01E02.1080p.WEB.x264-GRP", "release_group": "GRP",
		"source": map[string]any{"service": "pilot", "id": "file-1"},
	}
	gotJSON, _ := json.Marshal(got[0].Body)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("request body\n got %s\nwant %s", gotJSON, wantJSON)
	}

	// A movie sends no season or episode, and leaves out what it lacks.
	body := New("prism", c.find, nil, quiet()).requestBody(Video{FileID: "f", Path: "/data/movies/M (2008)/M.mkv", Title: "M", IMDBID: "tt1"})
	movieJSON, _ := json.Marshal(body)
	if string(movieJSON) != `{"file_path":"/data/movies/M (2008)/M.mkv","imdb_id":"tt1","media_type":"movie","source":{"id":"f","service":"prism"},"title":"M"}` {
		t.Fatalf("movie body = %s", movieJSON)
	}
}

func TestMovedAndRemoved(t *testing.T) {
	srv, calls := fakeMorse(t)
	c := New("pilot", func(context.Context) (Endpoint, bool, error) { return Endpoint{URL: srv.URL}, true, nil }, nil, quiet())

	c.Moved(context.Background(), "/data/tv/a.mkv", "/data/tv/b.mkv")
	c.Wait()
	c.Removed(context.Background(), "file-1", true)
	c.Wait()

	got := calls()
	if len(got) != 3 {
		t.Fatalf("calls = %+v, want moved, lookup, delete", got)
	}
	if got[0].Path != "/api/v1/media/moved" || got[0].Body["old_path"] != "/data/tv/a.mkv" || got[0].Body["new_path"] != "/data/tv/b.mkv" {
		t.Fatalf("moved call = %+v", got[0])
	}
	if got[1].Method != http.MethodGet || got[1].Query != "ids=file-1&source=pilot" {
		t.Fatalf("lookup call = %+v, want GET /api/v1/media?ids=file-1&source=pilot", got[1])
	}
	if got[2].Method != http.MethodDelete || got[2].Path != "/api/v1/media/m1" || got[2].Query != "delete_files=true" {
		t.Fatalf("delete call = %+v, want DELETE /api/v1/media/m1?delete_files=true", got[2])
	}
}

func TestNoSubtitleServiceDoesNothing(t *testing.T) {
	var nilClient *Client
	nilClient.Imported(context.Background(), Video{Path: "/data/x.mkv"}) // must not panic
	nilClient.Moved(context.Background(), "a", "b")
	nilClient.Removed(context.Background(), "f", false)
	nilClient.Wait()
	if New("pilot", nil, nil, quiet()) != nil {
		t.Fatal("no finder should give a nil client")
	}

	lookups := 0
	c := New("pilot", func(context.Context) (Endpoint, bool, error) { lookups++; return Endpoint{}, false, nil }, nil, quiet())
	c.Imported(context.Background(), Video{Path: "/data/x.mkv"})
	c.Wait()
	c.Imported(context.Background(), Video{Path: "/data/y.mkv"})
	c.Wait()
	if lookups != 1 {
		t.Fatalf("looked Morse up %d times, want 1: 'none registered' is cached", lookups)
	}

	failing := New("pilot", func(context.Context) (Endpoint, bool, error) { return Endpoint{}, false, errors.New("pulse down") }, nil, quiet())
	failing.Imported(context.Background(), Video{Path: "/data/x.mkv"}) // logged, not fatal
	failing.Wait()
}
