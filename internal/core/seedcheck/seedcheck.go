// Package seedcheck replaces an indexer's advertised seed count with what
// trackers report right now.
//
// An indexer shows whatever count its site last cached, which can be
// hours old in either direction. Haul can ask the trackers directly (a
// scrape, which joins nothing), and it sits behind the VPN, so Pilot
// sends the question through it and never contacts a tracker itself.
//
// Only releases whose info hash is known can be checked: magnet links,
// and indexers that publish the hash. A release behind a plain .torrent
// URL can't be, until it is grabbed.
package seedcheck

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/plugins/downloaders/haul"
)

// ErrUnavailable means no enabled Haul download client can check seeds.
var ErrUnavailable = errors.New("no Haul download client that can check seed counts")

// maxCandidates bounds one check; it matches Haul's own limit.
const maxCandidates = 50

// Candidate is a release to check.
type Candidate struct {
	GUID        string
	InfoHash    string // may be empty when DownloadURL is a magnet link
	DownloadURL string
}

// target returns the candidate's info hash (40-character lowercase hex,
// "" when it has none) and the trackers its magnet link names.
func (c Candidate) target() (hash string, trackers []string) {
	hash, trackers = parseMagnet(c.DownloadURL)
	if h := normalizeHash(c.InfoHash); h != "" {
		hash = h
	}
	return hash, trackers
}

// Hash is the candidate's info hash in lowercase hex, "" when unknown.
func (c Candidate) Hash() string {
	hash, _ := c.target()
	return hash
}

// Checkable reports whether the candidate's info hash is known, which is
// what a check needs.
func (c Candidate) Checkable() bool {
	return c.Hash() != ""
}

// Verdict is what trackers said about one release.
type Verdict struct {
	Seeders   int
	Leechers  int
	CheckedAt time.Time
}

// swarmChecker is the part of the Haul client this package uses.
type swarmChecker interface {
	CheckSwarms(ctx context.Context, targets []haul.SwarmTarget) ([]haul.SwarmReport, error)
}

// Service checks seed counts through Haul.
type Service struct {
	find func(ctx context.Context) (swarmChecker, error)
}

// NewService returns a Service that uses the first enabled Haul client.
func NewService(downloaderSvc *downloader.Service) *Service {
	return &Service{find: func(ctx context.Context) (swarmChecker, error) {
		configs, err := downloaderSvc.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, cfg := range configs {
			if !cfg.Enabled || cfg.Kind != "haul" {
				continue
			}
			client, err := downloaderSvc.ClientFor(ctx, cfg.ID)
			if err != nil {
				continue
			}
			if hc, ok := client.(*haul.Client); ok {
				return hc, nil
			}
		}
		return nil, ErrUnavailable
	}}
}

// Check returns a Verdict for every candidate the trackers answered
// about, keyed by GUID. Candidates with no usable info hash, and ones no
// tracker knew, are left out: absent means "unknown", never "zero".
// At most 50 candidates are checked; the rest are left out.
func (s *Service) Check(ctx context.Context, candidates []Candidate) (map[string]Verdict, error) {
	out := make(map[string]Verdict)
	guidsByHash := make(map[string][]string)
	var targets []haul.SwarmTarget
	for _, c := range candidates {
		hash, trackers := c.target()
		if hash == "" {
			continue
		}
		if _, seen := guidsByHash[hash]; !seen {
			if len(targets) == maxCandidates {
				continue
			}
			targets = append(targets, haul.SwarmTarget{InfoHash: hash, Trackers: trackers})
		}
		guidsByHash[hash] = append(guidsByHash[hash], c.GUID)
	}
	if len(targets) == 0 {
		return out, nil
	}

	client, err := s.find(ctx)
	if err != nil {
		return nil, err
	}
	reports, err := client.CheckSwarms(ctx, targets)
	if err != nil {
		if errors.Is(err, haul.ErrSwarmCheckUnsupported) {
			return nil, ErrUnavailable
		}
		return nil, err
	}
	for _, r := range reports {
		if !r.Known {
			continue
		}
		for _, guid := range guidsByHash[strings.ToLower(r.InfoHash)] {
			out[guid] = Verdict{Seeders: r.Seeders, Leechers: r.Leechers, CheckedAt: r.CheckedAt}
		}
	}
	return out, nil
}

// parseMagnet returns the info hash (40-character lowercase hex) and the
// tracker URLs of a magnet link. Anything else returns "".
func parseMagnet(link string) (hash string, trackers []string) {
	if !strings.HasPrefix(strings.ToLower(link), "magnet:") {
		return "", nil
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", nil
	}
	q := u.Query()
	for _, xt := range q["xt"] {
		if h := normalizeHash(strings.TrimPrefix(strings.ToLower(xt), "urn:btih:")); h != "" {
			hash = h
			break
		}
	}
	if hash == "" {
		return "", nil
	}
	return hash, q["tr"]
}

// normalizeHash returns h as 40-character lowercase hex. It accepts hex
// and the older 32-character base32 form; anything else returns "".
func normalizeHash(h string) string {
	h = strings.TrimSpace(h)
	switch len(h) {
	case 40:
		h = strings.ToLower(h)
		if _, err := hex.DecodeString(h); err == nil {
			return h
		}
	case 32:
		if raw, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil && len(raw) == 20 {
			return hex.EncodeToString(raw)
		}
	}
	return ""
}
