package haul

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// SwarmTarget is one torrent to ask Haul's trackers about.
type SwarmTarget struct {
	InfoHash string   `json:"info_hash"`
	Trackers []string `json:"trackers,omitempty"`
}

// SwarmReport is what trackers reported for one torrent. Known is false
// when no tracker answered: the counts then mean nothing, not zero.
type SwarmReport struct {
	InfoHash      string    `json:"info_hash"`
	Seeders       int       `json:"seeders"`
	Leechers      int       `json:"leechers"`
	TrackersOK    int       `json:"trackers_ok"`
	TrackersTried int       `json:"trackers_tried"`
	Known         bool      `json:"known"`
	CheckedAt     time.Time `json:"checked_at"`
}

// ErrSwarmCheckUnsupported means this Haul is too old to check swarms.
var ErrSwarmCheckUnsupported = errors.New("haul: this version cannot check seed counts")

// CheckSwarms asks Haul to scrape trackers for torrents that need not be
// in Haul. Haul runs behind the VPN, so the trackers see its address and
// never Pilot's. Nothing is added or announced.
func (c *Client) CheckSwarms(ctx context.Context, targets []SwarmTarget) ([]SwarmReport, error) {
	body, err := json.Marshal(map[string]any{"items": targets})
	if err != nil {
		return nil, err
	}
	resp, err := c.postJSON(ctx, "/api/v1/swarm/check", body)
	if err != nil {
		return nil, fmt.Errorf("haul: swarm check: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return nil, ErrSwarmCheckUnsupported
	default:
		return nil, fmt.Errorf("haul: swarm check returned status %d", resp.StatusCode)
	}
	var out struct {
		Results []SwarmReport `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("haul: swarm check: decoding response: %w", err)
	}
	return out.Results, nil
}

// Transfer is how one torrent in Haul is doing right now: how fast it
// is downloading, and how many of the seeders trackers report it has
// actually connected to.
type Transfer struct {
	DownloadRate   int64 // bytes per second
	Size           int64
	Downloaded     int64
	TrackerKnown   bool // false when no tracker answered; TrackerSeeders then means nothing
	TrackerSeeders int
	ConnectedSeeds int
}

// Transfer reads a torrent's speed and swarm from Haul. A Haul too old
// to report swarms still gives the speed, with the seed counts zero.
func (c *Client) Transfer(ctx context.Context, infoHash string) (Transfer, error) {
	var t Transfer
	resp, err := c.get(ctx, "/api/v1/torrents/"+infoHash)
	if err != nil {
		return t, fmt.Errorf("haul: torrent status: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return t, fmt.Errorf("haul: torrent status returned %d", resp.StatusCode)
	}
	var info struct {
		Size         int64 `json:"size"`
		Downloaded   int64 `json:"downloaded"`
		DownloadRate int64 `json:"download_rate"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return t, fmt.Errorf("haul: torrent status: decoding response: %w", err)
	}
	t.Size, t.Downloaded, t.DownloadRate = info.Size, info.Downloaded, info.DownloadRate

	swarmResp, err := c.get(ctx, "/api/v1/torrents/"+infoHash+"/swarm")
	if err != nil {
		return t, nil
	}
	defer swarmResp.Body.Close() //nolint:errcheck
	if swarmResp.StatusCode != http.StatusOK {
		return t, nil
	}
	var swarm struct {
		TrackerKnown   bool `json:"tracker_known"`
		TrackerSeeders int  `json:"tracker_seeders"`
		ConnectedSeeds int  `json:"connected_seeds"`
	}
	if err := json.NewDecoder(swarmResp.Body).Decode(&swarm); err == nil {
		t.TrackerKnown, t.TrackerSeeders, t.ConnectedSeeds = swarm.TrackerKnown, swarm.TrackerSeeders, swarm.ConnectedSeeds
	}
	return t, nil
}
