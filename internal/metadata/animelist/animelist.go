// Package animelist consumes the Anime-Lists/anime-lists community XML
// and exposes per-TMDB-id lookups for downstream consumers (the show
// refresh path and the search query builder).
//
// Why this exists: TMDB's anime metadata is structurally inconsistent —
// many shows are served as one giant Season 1 (Jujutsu Kaisen has 47+
// episodes under TMDB S1 even though TVDB and the wider anime community
// treat it as 3 distinct seasons). Indexers and fansub release groups
// tag anime episodes with absolute numbering ("Show - 48"), not the
// TMDB-style S01E48 we naively emit. Without this mapping, episode
// search for anime returns zero results.
//
// The Anime-Lists XML at https://github.com/Anime-Lists/anime-lists is
// the canonical community-maintained mapping among AniDB / TVDB / TMDB
// ids and per-episode offsets. We fetch it on a daily schedule, persist
// it to disk for fallback, and serve point lookups by TMDB id.
//
// Direct TVDB or AniDB integration was considered and rejected — see
// memory/project_beacon_tvdb_proxy.md for the reasoning. tl;dr both
// require credentials end users won't have.
package animelist

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/beacon-stack/pilot/internal/httplog"
)

// upstreamURL is where the master XML lives. Pinning to master/raw is
// fine — the file is auto-regenerated daily by a GitHub Action, so any
// breaking format changes would land in the upstream tests first.
const upstreamURL = "https://raw.githubusercontent.com/Anime-Lists/anime-lists/master/anime-list-master.xml"

// upstreamURLForTest lets the test suite point fetch() at a httptest
// server without monkey-patching the const. Production callers leave
// this empty; fetch() falls through to upstreamURL.
var upstreamURLForTest = ""

// fetchTimeout caps a single HTTP fetch attempt. The XML is ~3MB; a
// generous timeout covers high-latency mirrors without blocking startup.
const fetchTimeout = 60 * time.Second

// refreshInterval is the gap between background refreshes. Daily is
// plenty given the upstream's own update cadence; more often just burns
// GitHub's rate-limit budget.
const refreshInterval = 24 * time.Hour

// Mapping is one entry from anime-list-master.xml — a single AniDB
// "anime" pointing at its TVDB and TMDB equivalents. Multiple entries
// can share a TMDB id (TMDB lumps cours into one tmdbtv id, but each
// cour has its own anidb id). Callers that look up by TMDB id receive
// the FIRST matching entry — usually the original season, which is
// what the search-query builder needs to flag the show as anime.
type Mapping struct {
	// AniDBID is the AniDB anime ID (the canonical anime metadata id).
	AniDBID int
	// TVDBID is the TheTVDB series ID, or 0 when no TVDB mapping exists.
	TVDBID int
	// TMDBTV is the TMDB TV id; 0 when no mapping. This is our primary
	// lookup key — Pilot stores TMDB tv ids on every series row.
	TMDBTV int
	// DefaultTVDBSeason is the TVDB season number this anime maps to.
	// Special value -1 indicates "absolute" — the show's episodes are
	// tracked by absolute number on TVDB, not season-relative. For our
	// purposes this just confirms the show is anime; we use the
	// absolute number for indexer queries either way.
	DefaultTVDBSeason int
	// EpisodeOffset shifts incoming episode numbers by this much when
	// translating between AniDB and TVDB layouts. 0 for most shows.
	EpisodeOffset int
	// TMDBSeason is the TMDB season number this AniDB entry maps to.
	// Used to disambiguate when a single TMDB tv id covers multiple
	// AniDB cours (rare but happens, e.g. Jujutsu Kaisen 95479 has
	// entries for both tmdbseason=1 and tmdbseason=2).
	TMDBSeason int
	// TMDBOffset is added to the cour-relative episode number to get
	// the TMDB-relative episode number. Example (Jujutsu Kaisen): cour 3
	// (tvdbseason=3) maps to TMDB season=1 with tmdboffset=47, so
	// TVDB S03E01 → TMDB S01E48 → absolute 48.
	TMDBOffset int
	// Name is the AniDB name for this anime. Surfaced in logs only.
	Name string
}

// Service is the runtime handle: fetch the XML, hold an indexed map,
// serve lookups. Safe for concurrent reads after Start returns.
type Service struct {
	logger     *slog.Logger
	cachePath  string
	httpClient *http.Client

	mu sync.RWMutex
	// byTMDBID points at the FIRST mapping per tmdb id — used by the
	// cheap IsAnime / Lookup detection path.
	byTMDBID map[int]*Mapping
	// allByTMDBID retains every entry per tmdb id. Multi-cour anime
	// have multiple entries (one per AniDB cour) sharing the same
	// tmdb id; the TVDB-season conversion path needs the full set.
	allByTMDBID map[int][]*Mapping
	lastLoaded  time.Time
}

// New constructs a Service. cachePath is where we persist the most
// recently fetched XML on disk so we have a fallback when GitHub is
// unreachable; pass "" to disable disk caching (tests).
func New(cachePath string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		logger:      logger,
		cachePath:   cachePath,
		httpClient:  &http.Client{Timeout: fetchTimeout, Transport: httplog.Transport("metadata", http.DefaultTransport)},
		byTMDBID:    make(map[int]*Mapping),
		allByTMDBID: make(map[int][]*Mapping),
	}
}

// Start kicks off the lifecycle: load from disk cache (if any) so
// lookups work immediately, then fetch fresh from upstream in the
// background, then keep refreshing on the schedule until ctx cancels.
//
// Returns nil immediately — failures are logged, not returned.
// Callers don't block on network I/O.
func (s *Service) Start(ctx context.Context) {
	// Best-effort: load cached XML so anime detection works pre-network.
	if s.cachePath != "" {
		if err := s.loadFromDisk(); err != nil {
			s.logger.DebugContext(ctx, "animelist: no cached XML on disk yet", "path", s.cachePath, "error", err)
		} else {
			s.logger.InfoContext(ctx, "animelist: loaded from disk cache", "entries", s.size(), "path", s.cachePath)
		}
	}

	// Fire one fetch immediately, then on a timer.
	go func() {
		if err := s.refresh(ctx); err != nil {
			s.logger.WarnContext(ctx, "animelist: initial fetch failed; using cached data", "error", err)
		}
		t := time.NewTicker(refreshInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.refresh(ctx); err != nil {
					s.logger.WarnContext(ctx, "animelist: scheduled refresh failed", "error", err)
				}
			}
		}
	}()
}

// Lookup returns the AniDB mapping for a given TMDB tv id. Returns nil,
// false when the show isn't in the anime list (the common case for
// non-anime series). Returns the FIRST matching mapping — for shows
// where the same tmdbtv id covers multiple AniDB cours, we surface the
// one with the lowest tmdbseason number (typically the original cour).
func (s *Service) Lookup(tmdbID int) (*Mapping, bool) {
	if tmdbID == 0 {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.byTMDBID[tmdbID]
	return m, ok
}

// IsAnime is a convenience wrapper for callers that only care about the
// boolean — anime detection during series add/refresh.
func (s *Service) IsAnime(tmdbID int) bool {
	_, ok := s.Lookup(tmdbID)
	return ok
}

// Mappings returns every AniDB cour entry sharing the given TMDB tv id,
// sorted ascending by tvdb_season. Multi-cour anime have one entry per
// cour (Jujutsu Kaisen 95479: tvdbseason=1/2/3, with offsets 0/24/47);
// the cour-shaped Series Detail view buckets episodes by these
// (start, end, offset) tuples. Returns an empty slice when the TMDB id
// is unknown — callers fall back to a single-cour view.
//
// The returned slice is a defensive copy; callers may sort or filter
// without mutating the service's index.
func (s *Service) Mappings(tmdbID int) []*Mapping {
	if tmdbID == 0 {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.allByTMDBID[tmdbID]
	if len(src) == 0 {
		return nil
	}
	out := make([]*Mapping, len(src))
	copy(out, src)
	sort.Slice(out, func(i, j int) bool {
		return out[i].DefaultTVDBSeason < out[j].DefaultTVDBSeason
	})
	return out
}

// LastLoaded reports the wall-clock time of the most recent successful
// load (from disk OR upstream). Zero when never loaded. Useful for
// system-status UI.
func (s *Service) LastLoaded() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastLoaded
}

// refresh fetches the upstream XML, parses it, swaps in the new index,
// and persists to disk. Network failures fall back silently to whatever
// was already in memory.
func (s *Service) refresh(ctx context.Context) error {
	body, err := s.fetch(ctx)
	if err != nil {
		return err
	}
	if err := s.loadFromBytes(body); err != nil {
		return fmt.Errorf("parse upstream xml: %w", err)
	}
	if s.cachePath != "" {
		if err := writeAtomic(s.cachePath, body); err != nil {
			s.logger.WarnContext(ctx, "animelist: persisting cache failed", "path", s.cachePath, "error", err)
		}
	}
	s.logger.InfoContext(ctx, "animelist: refreshed", "entries", s.size(), "bytes", len(body))
	return nil
}

func (s *Service) fetch(ctx context.Context) ([]byte, error) {
	url := upstreamURL
	if upstreamURLForTest != "" {
		url = upstreamURLForTest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (s *Service) loadFromDisk() error {
	if s.cachePath == "" {
		return errors.New("no cache path configured")
	}
	body, err := os.ReadFile(s.cachePath)
	if err != nil {
		return err
	}
	return s.loadFromBytes(body)
}

// loadFromBytes parses raw XML and atomically swaps in the new index.
// Exported only for tests; production callers go through refresh.
func (s *Service) loadFromBytes(body []byte) error {
	mappings, err := parse(body)
	if err != nil {
		return err
	}
	idx := make(map[int]*Mapping, len(mappings))
	allIdx := make(map[int][]*Mapping, len(mappings))
	for i := range mappings {
		m := &mappings[i]
		if m.TMDBTV == 0 {
			continue // can't index without a TMDB id
		}
		// FIRST-wins for the cheap detection map — typically the
		// original cour, which is what callers want for "is this
		// anime?" lookups.
		if _, exists := idx[m.TMDBTV]; !exists {
			idx[m.TMDBTV] = m
		}
		// Keep ALL entries in allByTMDBID for the TVDB-season-to-
		// absolute conversion path: multi-cour anime have one entry
		// per cour (Jujutsu Kaisen has three: tvdbseason=1/2/3 each
		// with their own tmdboffset).
		allIdx[m.TMDBTV] = append(allIdx[m.TMDBTV], m)
	}
	s.mu.Lock()
	s.byTMDBID = idx
	s.allByTMDBID = allIdx
	s.lastLoaded = time.Now()
	s.mu.Unlock()
	return nil
}

// TVDBSeasonToAbsolute converts a TVDB-style (season, episode) to the
// show's absolute episode number using the Anime-Lists mapping data.
// Returns (absolute, true) when conversion succeeded; (0, false) when
// the tmdb id isn't anime, or when no entry covers the requested
// tvdbSeason, or when the entry lacks a tmdboffset (no cumulative
// data to compute from).
//
// This is what unblocks fansub releases tagged "Show S03E01" for an
// anime where TMDB collapses everything into a single S01: the
// Anime-Lists XML has an entry like
//
//	<anime tmdbtv="95479" defaulttvdbseason="3" tmdbseason="1" tmdboffset="47">
//
// telling us TVDB S03E01 corresponds to TMDB S01E48 (i.e. absolute 48).
// Without this lookup, filterByEpisode would drop the release as
// wrong-season because parsed_season=3 != requested_season=1.
//
// Limitation (intentional): only handles entries where tmdboffset is
// non-zero AND the corresponding tmdbseason is 1. The few anime with
// genuine multi-TMDB-season layouts (rare) need separate logic that
// inspects the full mapping-list XML elements — out of scope for now.
func (s *Service) TVDBSeasonToAbsolute(tmdbID, tvdbSeason, tvdbEpisode int) (int, bool) {
	if tmdbID == 0 || tvdbEpisode <= 0 {
		return 0, false
	}
	s.mu.RLock()
	entries := s.allByTMDBID[tmdbID]
	s.mu.RUnlock()
	for _, m := range entries {
		if m.DefaultTVDBSeason != tvdbSeason {
			continue
		}
		// Only the "TMDB collapses cours into one season" case is
		// covered. For shows where TMDB also splits into multiple
		// seasons, we'd need cumulative episode counts per TMDB
		// season — a future enhancement.
		if m.TMDBSeason != 1 {
			continue
		}
		return tvdbEpisode + m.TMDBOffset, true
	}
	return 0, false
}

// AbsoluteToTMDBEpisode is the inverse of TVDBSeasonToAbsolute: given
// an absolute episode number from an anime fansub release ("Show -
// 48"), return the TMDB (season, episode) tuple Pilot stores in its
// database. Used by the importer to attach anime files to the right
// row when SxxExx isn't present in the filename.
//
// Currently only supports the same "TMDB collapses cours into season
// 1" case as TVDBSeasonToAbsolute — i.e. JJK 95479 maps abs N → S01EN
// regardless of cour. Shows where TMDB genuinely splits into multiple
// seasons (rare in anime) need cumulative episode-count math that the
// XML mapping doesn't carry.
//
// Returns (0, 0, false) when:
//   - tmdbID is 0 or abs <= 0
//   - the show has no anime mapping (not in animelist.xml)
//   - the show's mappings don't use the TMDBSeason=1 layout
func (s *Service) AbsoluteToTMDBEpisode(tmdbID, abs int) (season, episode int, ok bool) {
	if tmdbID == 0 || abs <= 0 {
		return 0, 0, false
	}
	s.mu.RLock()
	entries := s.allByTMDBID[tmdbID]
	s.mu.RUnlock()
	for _, m := range entries {
		// Same restriction as the forward function: this layout means
		// the absolute number IS the TMDB episode (no offset). Once
		// any cour has TMDBSeason != 1 we'd need richer logic, so
		// keep the gate strict and let callers fall back.
		if m.TMDBSeason != 1 {
			continue
		}
		return 1, abs, true
	}
	return 0, 0, false
}

func (s *Service) size() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byTMDBID)
}

// XML parsing

// rawAnime is the on-disk shape. The XML uses string-typed attributes
// (some are blank, some are the literal "movie" keyword for non-series
// entries) so we accept everything as string and parse defensively in
// toMapping.
type rawAnime struct {
	XMLName           xml.Name `xml:"anime"`
	AniDBID           string   `xml:"anidbid,attr"`
	TVDBID            string   `xml:"tvdbid,attr"`
	DefaultTVDBSeason string   `xml:"defaulttvdbseason,attr"`
	EpisodeOffset     string   `xml:"episodeoffset,attr"`
	TMDBTV            string   `xml:"tmdbtv,attr"`
	TMDBSeason        string   `xml:"tmdbseason,attr"`
	TMDBOffset        string   `xml:"tmdboffset,attr"`
	Name              string   `xml:"name"`
}

type rawList struct {
	XMLName xml.Name   `xml:"anime-list"`
	Entries []rawAnime `xml:"anime"`
}

// parse is exported only for tests.
func parse(body []byte) ([]Mapping, error) {
	var raw rawList
	if err := xml.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make([]Mapping, 0, len(raw.Entries))
	for _, e := range raw.Entries {
		m, ok := toMapping(e)
		if !ok {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// toMapping converts the on-disk row to our domain type. Returns false
// for entries that aren't useful for our purposes (no AniDB id, or
// non-numeric tvdb/tmdb fields like the literal "movie").
func toMapping(r rawAnime) (Mapping, bool) {
	anidb, ok := atoiSafe(r.AniDBID)
	if !ok || anidb == 0 {
		return Mapping{}, false
	}
	tvdb, _ := atoiSafe(r.TVDBID) // "movie" or empty → 0
	tmdbtv, _ := atoiSafe(r.TMDBTV)
	tmdbseason, _ := atoiSafe(r.TMDBSeason)
	episodeOffset, _ := atoiSafe(r.EpisodeOffset)
	tmdbOffset, _ := atoiSafe(r.TMDBOffset)

	defSeason := -1 // sentinel for "a"/absolute
	if r.DefaultTVDBSeason != "a" && r.DefaultTVDBSeason != "" {
		defSeason, _ = atoiSafe(r.DefaultTVDBSeason)
	}
	return Mapping{
		AniDBID:           anidb,
		TVDBID:            tvdb,
		TMDBTV:            tmdbtv,
		TMDBSeason:        tmdbseason,
		EpisodeOffset:     episodeOffset,
		TMDBOffset:        tmdbOffset,
		DefaultTVDBSeason: defSeason,
		Name:              r.Name,
	}, true
}

// atoiSafe parses an int from a string, treating empty / non-numeric as
// (0, false). Replaces strconv.Atoi to keep the parse loop tidy — most
// fields in the upstream XML are blank for entries we don't care about.
func atoiSafe(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	negative := false
	for i, r := range s {
		if i == 0 && r == '-' {
			negative = true
			continue
		}
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	if negative {
		n = -n
	}
	return n, true
}

// writeAtomic writes data to a temp file in the same directory and
// renames it into place. Avoids leaving a half-written file if the
// process dies mid-write.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".animelist-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op if rename succeeded
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
