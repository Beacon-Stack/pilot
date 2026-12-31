// Package subtitles tells Morse, the stack's subtitle service, about the
// video files this app manages: a new file should get subtitles, a
// renamed file's subtitles should follow it, a removed file needs none.
//
// Morse is found through Pulse, by the supports_subtitles capability, so
// nothing is configured here. Without Pulse, or with no Morse registered,
// every call does nothing. Calls are sent in the background and a failed
// one is only logged: subtitles must never hold up or fail an import.
//
// The request body is a contract with Morse (its POST /api/v1/requests);
// TestRequestBody pins it.
package subtitles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/failing"
	"github.com/beacon-stack/pilot/internal/httplog"
)

// Capability is what a subtitle service declares in Pulse.
const Capability = "supports_subtitles"

// callTimeout bounds one call to Morse, lookup included.
const callTimeout = 20 * time.Second

// endpointTTL is how long a Morse address found in Pulse is reused.
const endpointTTL = 2 * time.Minute

// Endpoint is where a subtitle service listens.
type Endpoint struct {
	URL    string
	APIKey string // may be empty: Morse lets the local network in
}

// Finder looks the subtitle service up. ok is false when there is none.
type Finder func(ctx context.Context) (ep Endpoint, ok bool, err error)

// Video is one video file to keep subtitled.
type Video struct {
	// FileID is this app's ID for the file; Morse stores it so the file
	// can be found again when it is removed.
	FileID string
	// Path is the file's absolute path. Morse must see the library at the
	// same path, which it does when every app mounts it at /data.
	Path    string
	Episode bool // false for a movie
	// Title is the series title for an episode, the movie title otherwise.
	Title        string
	Year         int
	Season       int
	Number       int // episode number
	EpisodeTitle string
	IMDBID       string
	TMDBID       string
	TVDBID       string
	ReleaseName  string // the release the file came from, when known
	ReleaseGroup string
}

// Client talks to Morse. A nil *Client is valid and does nothing.
type Client struct {
	service string // this app's name: "pilot" or "prism"
	find    Finder
	http    *http.Client
	logger  *slog.Logger
	failing *failing.Tracker

	mu       sync.Mutex
	cached   Endpoint
	cachedOK bool
	cachedAt time.Time

	calls *prometheus.CounterVec // nil until Instrument

	// wg counts calls in flight, so tests can wait for them.
	wg sync.WaitGroup
}

// New returns a Client for the named app. find is usually backed by
// Pulse; a nil find gives a Client that does nothing.
func New(service string, find Finder, httpClient *http.Client, logger *slog.Logger) *Client {
	if find == nil {
		return nil
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: callTimeout, Transport: httplog.Transport("subtitles", http.DefaultTransport)}
	}
	return &Client{service: service, find: find, http: httpClient, logger: logger, failing: failing.New(logger)}
}

// Imported asks Morse to keep a newly imported file subtitled.
func (c *Client) Imported(ctx context.Context, v Video) {
	c.background(ctx, "request subtitles", v.Path, func(ctx context.Context, ep Endpoint) error {
		return c.send(ctx, ep, http.MethodPost, "/api/v1/requests", c.requestBody(v), nil)
	})
}

// Moved tells Morse a file was renamed, so its subtitles are renamed
// with it. Call it once the file is at newPath.
func (c *Client) Moved(ctx context.Context, oldPath, newPath string) {
	c.background(ctx, "report rename", newPath, func(ctx context.Context, ep Endpoint) error {
		err := c.send(ctx, ep, http.MethodPost, "/api/v1/media/moved",
			map[string]string{"old_path": oldPath, "new_path": newPath}, nil)
		if isStatus(err, http.StatusNotFound) {
			return nil // Morse never tracked this file
		}
		return err
	})
}

// Removed tells Morse a file is gone. deleteSubtitles also removes the
// subtitle files Morse downloaded for it; ones it did not write stay.
func (c *Client) Removed(ctx context.Context, fileID string, deleteSubtitles bool) {
	c.background(ctx, "report removal", fileID, func(ctx context.Context, ep Endpoint) error {
		var tracked []struct {
			ID string `json:"id"`
		}
		q := url.Values{"source": {c.service}, "ids": {fileID}}
		if err := c.send(ctx, ep, http.MethodGet, "/api/v1/media?"+q.Encode(), nil, &tracked); err != nil {
			return err
		}
		for _, m := range tracked {
			path := "/api/v1/media/" + url.PathEscape(m.ID)
			if deleteSubtitles {
				path += "?delete_files=true"
			}
			if err := c.send(ctx, ep, http.MethodDelete, path, nil, nil); err != nil && !isStatus(err, http.StatusNotFound) {
				return err
			}
		}
		return nil
	})
}

// Wait blocks until every call started so far has finished.
func (c *Client) Wait() {
	if c != nil {
		c.wg.Wait()
	}
}

// requestBody is the body of Morse's POST /api/v1/requests.
func (c *Client) requestBody(v Video) map[string]any {
	body := map[string]any{
		"media_type": "movie",
		"file_path":  v.Path,
		"title":      v.Title,
		"source":     map[string]string{"service": c.service, "id": v.FileID},
	}
	if v.Episode {
		body["media_type"] = "episode"
		body["season"] = v.Season
		body["episode"] = v.Number
	}
	optional := map[string]string{
		"episode_title": v.EpisodeTitle, "imdb_id": v.IMDBID, "tmdb_id": v.TMDBID, "tvdb_id": v.TVDBID,
		"release_name": v.ReleaseName, "release_group": v.ReleaseGroup,
	}
	for k, val := range optional {
		if val != "" {
			body[k] = val
		}
	}
	if v.Year > 0 {
		body["year"] = v.Year
	}
	return body
}

// background runs one call to Morse off the caller's goroutine. Its lines
// carry the caller's log fields.
func (c *Client) background(ctx context.Context, what, subject string, call func(ctx context.Context, ep Endpoint) error) {
	if c == nil {
		return
	}
	ctx = beaconlog.Detach(ctx)
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		ep, ok, err := c.endpoint(ctx)
		if err != nil {
			c.failing.Failed(ctx, "lookup", err, "subtitles: could not look Morse up in Pulse", "doing", what, "for", subject)
			return
		}
		c.failing.OK(ctx, "lookup", "subtitles: Pulse answers about Morse again")
		if !ok {
			return // no subtitle service in this stack
		}
		if err := call(ctx, ep); err != nil {
			c.count("failed")
			c.failing.Failed(ctx, what, err, "subtitles: Morse call failed", "doing", what, "for", subject)
			return
		}
		c.count("ok")
		c.failing.OK(ctx, what, "subtitles: Morse call works again", "doing", what)
		c.logger.InfoContext(ctx, "subtitles: told Morse", "did", what, "for", subject)
	}()
}

// endpoint returns Morse's address, looked up at most every endpointTTL.
// "No Morse" is cached too, so a stack without one isn't asked on every
// import.
func (c *Client) endpoint(ctx context.Context) (Endpoint, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cachedAt.IsZero() && time.Since(c.cachedAt) < endpointTTL {
		return c.cached, c.cachedOK, nil
	}
	ep, ok, err := c.find(ctx)
	if err != nil {
		return Endpoint{}, false, err
	}
	c.cached, c.cachedOK, c.cachedAt = ep, ok, time.Now()
	return ep, ok, nil
}

// statusError is a non-2xx answer from Morse.
type statusError struct {
	status int
	body   string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("Morse answered %d: %s", e.status, e.body)
}

func isStatus(err error, status int) bool {
	se, ok := err.(*statusError)
	return ok && se.status == status
}

func (c *Client) send(ctx context.Context, ep Endpoint, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(ep.URL, "/")+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ep.APIKey != "" {
		req.Header.Set("X-Api-Key", ep.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &statusError{status: resp.StatusCode, body: strings.TrimSpace(string(msg))}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}
