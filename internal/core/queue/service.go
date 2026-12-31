// Package queue tracks active downloads and synchronises their status with
// the download clients.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/failing"
	"github.com/beacon-stack/pilot/internal/grablog"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// Item is the queue-service view of an active download, enriching the raw
// plugin.QueueItem with grab_history context.
type Item struct {
	GrabID           string
	SeriesID         string
	EpisodeID        string // empty for season-pack grabs
	SeasonNumber     int    // the season a pack covers; -1 when unknown or not a pack
	ReleaseTitle     string
	Protocol         string
	Size             int64
	DownloadedBytes  int64
	Status           string
	ClientItemID     string
	DownloadClientID string
	GrabbedAt        time.Time
	// Health is nil until a poll has measured the download, and for
	// download clients that can't report speed and swarm.
	Health *Health
}

// DownloaderClient is the minimal interface the queue service needs from the
// downloader service — just enough to talk to specific clients.
type DownloaderClient interface {
	ClientFor(ctx context.Context, configID string) (plugin.DownloadClient, error)
}

// FailureHandler reacts to a grab whose download the client reported as
// failed (blocklist + re-search). Implemented by failedgrab.Handler.
type FailureHandler interface {
	HandleDownloadFailed(ctx context.Context, g db.GrabHistory, clientError string) error
}

// PathMapper rewrites a path reported by a download client into the
// path Pilot sees (remote path mappings). Implemented by remotepath.Service.
type PathMapper interface {
	Map(ctx context.Context, clientID, path string) string
}

// Service polls download clients and keeps grab_history status up to date.
type Service struct {
	q          db.Querier
	downloader DownloaderClient
	bus        *events.Bus
	logger     *slog.Logger
	failures   FailureHandler
	paths      PathMapper
	health     healthBook
	seeds      SeedRecorder
	failing    *failing.Tracker // download clients not answering, by id
}

// SeedRecorder is told the seed count trackers report for a download,
// to compare with what its indexer listed.
type SeedRecorder interface {
	RecordObservedSeeds(ctx context.Context, indexerID, releaseGUID string, seeds int)
}

// SetSeedRecorder makes the queue poll report each download's
// tracker-reported seed count to r.
func (s *Service) SetSeedRecorder(r SeedRecorder) { s.seeds = r }

// SetPathMapper installs the remote path mappings applied to the content
// path of completed downloads. Without one, paths are used as reported.
func (s *Service) SetPathMapper(m PathMapper) { s.paths = m }

// SetFailureHandler installs the handler for failed downloads. Without
// one, failures are only logged.
func (s *Service) SetFailureHandler(h FailureHandler) { s.failures = h }

// NewService creates a new queue Service.
func NewService(q db.Querier, downloader DownloaderClient, bus *events.Bus, logger *slog.Logger) *Service {
	return &Service{q: q, downloader: downloader, bus: bus, logger: logger, failing: failing.New(logger)}
}

// GetQueue returns all active downloads (those with a client_item_id that are
// not yet completed, failed, or removed) using the status cached in grab_history.
func (s *Service) GetQueue(ctx context.Context) ([]Item, error) {
	grabs, err := s.q.ListActiveGrabs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing active grabs: %w", err)
	}

	items := make([]Item, 0, len(grabs))
	for _, g := range grabs {
		item := grabToItem(g)
		if h, ok := s.health.get(g.ID); ok {
			item.Health = &h
		}
		items = append(items, item)
	}
	return items, nil
}

// GetQueueItem returns a single active queue item by its grab ID.
// Returns an error if the item is not found.
func (s *Service) GetQueueItem(ctx context.Context, grabID string) (Item, error) {
	g, err := s.q.GetGrabByID(ctx, grabID)
	if err != nil {
		return Item{}, fmt.Errorf("grab %q not found: %w", grabID, err)
	}
	return grabToItem(g), nil
}

// RemoveFromQueue removes a download from the client and marks the grab as removed.
// If deleteFiles is true the downloaded data is also deleted on disk.
func (s *Service) RemoveFromQueue(ctx context.Context, grabID string, deleteFiles bool) error {
	grab, err := s.q.GetGrabByID(ctx, grabID)
	if err != nil {
		return fmt.Errorf("grab %q not found: %w", grabID, err)
	}
	ctx = grablog.With(ctx, grab)
	if grab.DownloadClientID == nil || grab.ClientItemID == nil {
		return errors.New("grab has no associated download client")
	}

	client, err := s.downloader.ClientFor(ctx, *grab.DownloadClientID)
	if err != nil {
		return fmt.Errorf("getting download client for grab: %w", err)
	}

	if err := client.Remove(ctx, *grab.ClientItemID, deleteFiles); err != nil {
		return fmt.Errorf("removing from download client: %w", err)
	}

	if err := s.q.MarkGrabRemoved(ctx, grabID); err != nil {
		return fmt.Errorf("marking grab as removed: %w", err)
	}
	s.logger.InfoContext(ctx, "download removed from the queue", "release", grab.ReleaseTitle, "client", client.Name(), "files_deleted", deleteFiles)
	return nil
}

// PollAndUpdate fetches the current status of every active download from its
// download client and updates grab_history. Fires events for transitions to
// completed or failed.
func (s *Service) PollAndUpdate(ctx context.Context) error {
	grabs, err := s.q.ListActiveGrabs(ctx)
	if err != nil {
		return fmt.Errorf("listing active grabs: %w", err)
	}
	active := make(map[string]bool, len(grabs))
	for _, g := range grabs {
		active[g.ID] = true
	}
	s.health.keepOnly(active)
	if len(grabs) == 0 {
		return nil
	}

	// Group grabs by download client to minimize API calls.
	byClient := make(map[string][]db.GrabHistory)
	for _, g := range grabs {
		if g.DownloadClientID == nil || g.ClientItemID == nil {
			continue
		}
		byClient[*g.DownloadClientID] = append(byClient[*g.DownloadClientID], g)
	}

	for clientID, clientGrabs := range byClient {
		if err := s.pollClient(ctx, clientID, clientGrabs); err != nil {
			s.failing.Failed(ctx, clientID, err, "download client could not be set up",
				"client_id", clientID, "downloads", len(clientGrabs))
		}
	}
	return nil
}

func (s *Service) pollClient(ctx context.Context, clientID string, grabs []db.GrabHistory) error {
	client, err := s.downloader.ClientFor(ctx, clientID)
	if err != nil {
		return fmt.Errorf("getting client %q: %w", clientID, err)
	}

	start := time.Now()
	answered, changed := 0, 0
	defer func() {
		s.logger.DebugContext(ctx, "queue polled", "client", client.Name(), "client_id", clientID,
			"downloads", len(grabs), "answered", answered, "changed", changed,
			"duration_ms", time.Since(start).Milliseconds())
	}()

	pollCtx := ctx
	for _, g := range grabs {
		if g.ClientItemID == nil {
			continue
		}
		ctx := grablog.With(pollCtx, g)

		item, err := client.Status(ctx, *g.ClientItemID)
		if err != nil {
			// If the client says the item is definitively gone (not a
			// transient network error), mark the grab as removed so the
			// unique-active-grab index frees up and the user can grab
			// another release for this episode. Without this, a user
			// who removes a torrent directly in Haul would be permanently
			// stuck on the old grab in the UI's "downloading" state. See
			// the ErrItemNotFound contract in pkg/plugin/downloader.go.
			if errors.Is(err, plugin.ErrItemNotFound) {
				answered++
				changed++
				s.logger.InfoContext(ctx, "queue: item gone from download client, marking grab removed",
					"client", client.Name(),
					"release", g.ReleaseTitle,
					"client_id", clientID,
					"client_item_id", *g.ClientItemID,
				)
				if mErr := s.q.MarkGrabRemoved(ctx, g.ID); mErr != nil {
					s.logger.WarnContext(ctx, "queue: failed to mark grab removed",
						"release", g.ReleaseTitle,
						"error", mErr,
					)
				}
				continue
			}
			// Transient error: retry next poll cycle. A brief haul restart
			// or network blip must not clear the queue.
			s.failing.Failed(ctx, clientID, err, "download client did not answer a status check",
				"client", client.Name(), "client_id", clientID, "release", g.ReleaseTitle)
			continue
		}

		answered++
		s.failing.OK(ctx, clientID, "download client answers again", "client", client.Name(), "client_id", clientID)

		s.measure(ctx, client, g, item.Status)

		newStatus := string(item.Status)
		if newStatus == g.DownloadStatus && item.Downloaded == g.DownloadedBytes {
			continue // no change
		}

		if err := s.q.UpdateGrabStatus(ctx, db.UpdateGrabStatusParams{
			ID:              g.ID,
			DownloadStatus:  newStatus,
			DownloadedBytes: item.Downloaded,
		}); err != nil {
			s.logger.WarnContext(ctx, "failed to update grab status",
				"release", g.ReleaseTitle, "status", newStatus,
				"error", err,
			)
			continue
		}

		changed++

		// Fire events on terminal state transitions.
		if g.DownloadStatus != newStatus {
			contentPath := item.ContentPath
			if s.paths != nil {
				contentPath = s.paths.Map(ctx, clientID, contentPath)
			}
			s.fireTransitionEvent(ctx, g, newStatus, contentPath, item.Error)
			if plugin.DownloadStatus(newStatus) == plugin.StatusFailed && s.failures != nil {
				if err := s.failures.HandleDownloadFailed(ctx, g, item.Error); err != nil {
					s.logger.WarnContext(ctx, "queue: handling failed download",
						"release", g.ReleaseTitle,
						"error", err,
					)
				}
			}
		}
	}
	return nil
}

// measure records how a downloading grab is doing, when its client can
// say. The first time a download turns slow it is also logged.
func (s *Service) measure(ctx context.Context, client plugin.DownloadClient, g db.GrabHistory, status plugin.DownloadStatus) {
	reporter, ok := client.(transferReporter)
	if !ok || g.ClientItemID == nil {
		return
	}
	if status != plugin.StatusDownloading {
		s.health.forget(g.ID)
		return
	}
	t, err := reporter.Transfer(ctx, *g.ClientItemID)
	if err != nil {
		s.logger.DebugContext(ctx, "queue: could not measure download", "release", g.ReleaseTitle, "error", err)
		return
	}
	if s.seeds != nil && t.TrackerKnown && g.IndexerID != nil {
		s.seeds.RecordObservedSeeds(ctx, *g.IndexerID, g.ReleaseGuid, t.TrackerSeeders)
	}
	now := time.Now()
	grabbedAt, _ := time.Parse(time.RFC3339, g.GrabbedAt)
	h := assess(t, now.Sub(grabbedAt), now)
	prev, had := s.health.get(g.ID)
	s.health.set(g.ID, h)
	if h.Slow && (!had || !prev.Slow) {
		s.logger.WarnContext(ctx, "queue: download is slow",
			"release", g.ReleaseTitle, "reason", h.Reason)
	}
}

func (s *Service) fireTransitionEvent(ctx context.Context, g db.GrabHistory, newStatus, contentPath, clientError string) {
	if s.bus == nil {
		return
	}
	switch plugin.DownloadStatus(newStatus) {
	case plugin.StatusCompleted:
		s.logger.InfoContext(ctx, "download completed", "release", g.ReleaseTitle, "path", contentPath, "bytes", g.Size)
		s.bus.Publish(ctx, events.Event{
			Type:   events.TypeDownloadDone,
			ShowID: g.SeriesID,
			Data: map[string]any{
				"grab_id":      g.ID,
				"title":        g.ReleaseTitle,
				"content_path": contentPath,
			},
		})
	case plugin.StatusFailed:
		s.logger.WarnContext(ctx, "download failed", "release", g.ReleaseTitle, "error", clientError)
	default:
		// StatusQueued, StatusDownloading, StatusPaused — no event to fire.
		s.logger.DebugContext(ctx, "download status changed", "release", g.ReleaseTitle, "from", g.DownloadStatus, "to", newStatus)
	}
}

// grabToItem converts a GrabHistory row to a queue Item.
func grabToItem(g db.GrabHistory) Item {
	grabbedAt, _ := time.Parse(time.RFC3339, g.GrabbedAt)
	item := Item{
		GrabID:          g.ID,
		SeriesID:        g.SeriesID,
		ReleaseTitle:    g.ReleaseTitle,
		Protocol:        g.Protocol,
		Size:            g.Size,
		DownloadedBytes: g.DownloadedBytes,
		Status:          g.DownloadStatus,
		GrabbedAt:       grabbedAt,
	}
	if g.EpisodeID != nil {
		item.EpisodeID = *g.EpisodeID
	}
	item.SeasonNumber = -1
	if g.SeasonNumber != nil {
		item.SeasonNumber = int(*g.SeasonNumber)
	}
	if g.ClientItemID != nil {
		item.ClientItemID = *g.ClientItemID
	}
	if g.DownloadClientID != nil {
		item.DownloadClientID = *g.DownloadClientID
	}
	return item
}
