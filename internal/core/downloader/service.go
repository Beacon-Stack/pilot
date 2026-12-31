// Package downloader manages download client configurations and orchestrates
// adding releases to the appropriate download client.
package downloader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/pilot/internal/core/dbutil"
	db "github.com/beacon-stack/pilot/internal/db/generated"

	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/failing"
	"github.com/beacon-stack/pilot/internal/registry"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// ErrNotFound is returned when a download client config does not exist.
var ErrNotFound = errors.New("download client not found")

// ErrNoCompatibleClient is returned when no enabled client supports the release protocol.
var ErrNoCompatibleClient = errors.New("no enabled download client configured for this protocol")

// Config is the domain representation of a stored download client configuration.
type Config struct {
	ID        string
	Name      string
	Kind      string // "qbittorrent", "transmission", etc.
	Enabled   bool
	Priority  int
	Settings  json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateRequest carries the fields needed to create a download client config.
type CreateRequest struct {
	Name     string
	Kind     string
	Enabled  bool
	Priority int
	Settings json.RawMessage
}

// UpdateRequest carries the fields needed to update a download client config.
type UpdateRequest = CreateRequest

// Service manages download client configuration and release submission.
type Service struct {
	q       db.Querier
	reg     *registry.Registry
	bus     *events.Bus
	cache   sync.Map               // config ID → plugin.DownloadClient
	adds    *prometheus.CounterVec // nil until Instrument
	logger  *slog.Logger
	failing *failing.Tracker // protocols no client takes
}

// NewService creates a new Service. A nil logger means slog.Default().
func NewService(q db.Querier, reg *registry.Registry, bus *events.Bus, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{q: q, reg: reg, bus: bus, logger: logger, failing: failing.New(logger)}
}

// cachedClient returns a cached or freshly-created download client for the
// given config. Cached clients persist across calls, avoiding repeated auth
// round-trips.
func (s *Service) cachedClient(kind string, id string, settings json.RawMessage) (plugin.DownloadClient, error) {
	if v, ok := s.cache.Load(id); ok {
		return v.(plugin.DownloadClient), nil
	}
	client, err := s.reg.NewDownloader(kind, settings)
	if err != nil {
		return nil, err
	}
	actual, _ := s.cache.LoadOrStore(id, client)
	return actual.(plugin.DownloadClient), nil
}

// evictClient removes a cached client instance, forcing re-creation on next use.
func (s *Service) evictClient(id string) {
	s.cache.Delete(id)
}

// Create persists a new download client configuration.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Config, error) {
	settings := req.Settings
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}
	if _, err := s.reg.NewDownloader(req.Kind, settings); err != nil {
		return Config{}, fmt.Errorf("invalid downloader kind or settings: %w", err)
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}

	now := time.Now().UTC()
	row, err := s.q.CreateDownloadClientConfig(ctx, db.CreateDownloadClientConfigParams{
		ID:        uuid.New().String(),
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Priority:  int64(priority),
		Settings:  string(settings),
		CreatedAt: now.Format(time.RFC3339),
		UpdatedAt: now.Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("inserting download client config: %w", err)
	}
	return rowToConfig(row), nil
}

// Get returns a download client config by ID. Returns ErrNotFound if absent.
func (s *Service) Get(ctx context.Context, id string) (Config, error) {
	row, err := s.q.GetDownloadClientConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching download client %q: %w", id, err)
	}
	return rowToConfig(row), nil
}

// List returns all download client configs ordered by priority then name.
func (s *Service) List(ctx context.Context) ([]Config, error) {
	rows, err := s.q.ListDownloadClientConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing download client configs: %w", err)
	}
	configs := make([]Config, 0, len(rows))
	for _, row := range rows {
		configs = append(configs, rowToConfig(row))
	}
	return configs, nil
}

// Update replaces the mutable fields of a download client config.
// Returns ErrNotFound if the config does not exist.
func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (Config, error) {
	existing, err := s.q.GetDownloadClientConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching download client %q for update: %w", id, err)
	}

	// Merge: keys absent from req.Settings are preserved from existing settings.
	// This ensures secret fields (passwords) are not erased when omitted by the client.
	settings := dbutil.MergeSettings(json.RawMessage(existing.Settings), req.Settings)
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}

	row, err := s.q.UpdateDownloadClientConfig(ctx, db.UpdateDownloadClientConfigParams{
		ID:        id,
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Priority:  int64(priority),
		Settings:  string(settings),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("updating download client %q: %w", id, err)
	}
	s.evictClient(id)
	return rowToConfig(row), nil
}

// Delete removes a download client config. Returns ErrNotFound if absent.
func (s *Service) Delete(ctx context.Context, id string) error {
	if _, err := s.q.GetDownloadClientConfig(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching download client %q for delete: %w", id, err)
	}
	if err := s.q.DeleteDownloadClientConfig(ctx, id); err != nil {
		return fmt.Errorf("deleting download client %q: %w", id, err)
	}
	s.evictClient(id)
	return nil
}

// Test instantiates the plugin and verifies connectivity to the download client.
func (s *Service) Test(ctx context.Context, id string) error {
	cfg, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	client, err := s.reg.NewDownloader(cfg.Kind, cfg.Settings)
	if err != nil {
		return fmt.Errorf("instantiating downloader plugin: %w", err)
	}
	return client.Test(ctx)
}

// Add finds the first enabled download client that supports the release's
// protocol and submits the release. Returns the download client config ID and
// the client-assigned item ID.
func (s *Service) Add(ctx context.Context, r plugin.Release, allowedIDs []string) (downloadClientID, clientItemID string, err error) {
	rows, err := s.q.ListEnabledDownloadClients(ctx)
	if err != nil {
		return "", "", fmt.Errorf("listing enabled download clients: %w", err)
	}

	var allowedSet map[string]struct{}
	if allowedIDs != nil {
		allowedSet = make(map[string]struct{}, len(allowedIDs))
		for _, id := range allowedIDs {
			allowedSet[id] = struct{}{}
		}
	}

	for _, row := range rows {
		if allowedSet != nil {
			if _, ok := allowedSet[row.ID]; !ok {
				continue
			}
		}
		cfg := rowToConfig(row)
		client, err := s.cachedClient(cfg.Kind, cfg.ID, cfg.Settings)
		if err != nil {
			s.logger.ErrorContext(ctx, "download client could not be set up", "client", cfg.Name, "client_id", cfg.ID, "release", r.Title, "error", err)
			return "", "", fmt.Errorf("initialising download client %q (%s): %w", cfg.Name, cfg.Kind, err)
		}
		if client.Protocol() != r.Protocol {
			continue
		}

		start := time.Now()
		itemID, err := client.Add(ctx, r)
		s.countAdd(cfg.ID, err)
		line := []any{"client", cfg.Name, "client_id", cfg.ID, "kind", cfg.Kind, "release", r.Title, "duration_ms", time.Since(start).Milliseconds()}
		if err != nil {
			level := slog.LevelWarn
			if failing.Refused(err) {
				level = slog.LevelError
			}
			s.logger.Log(ctx, level, "download client did not take the release", append(line, "error", err)...)
			return "", "", fmt.Errorf("adding release to %q (%s): %w", cfg.Name, cfg.Kind, err)
		}

		s.failing.OK(ctx, string(r.Protocol), "a download client takes this protocol now", "protocol", r.Protocol)
		s.logger.InfoContext(ctx, "release sent to download client", append(line, "item_id", itemID)...)

		if s.bus != nil {
			s.bus.Publish(ctx, events.Event{
				Type: events.TypeEpisodeGrabbed,
				Data: map[string]any{
					"client":         cfg.Name,
					"client_item_id": itemID,
				},
			})
		}

		return cfg.ID, itemID, nil
	}

	s.failing.Failed(ctx, string(r.Protocol), ErrNoCompatibleClient, "no download client can take the release", "release", r.Title, "protocol", r.Protocol)
	return "", "", ErrNoCompatibleClient
}

// ClientFor returns a (cached) plugin.DownloadClient for the given config ID.
// Used by the queue service to communicate with a specific client.
func (s *Service) ClientFor(ctx context.Context, configID string) (plugin.DownloadClient, error) {
	cfg, err := s.Get(ctx, configID)
	if err != nil {
		return nil, err
	}
	return s.cachedClient(cfg.Kind, cfg.ID, cfg.Settings)
}

// Helpers

func rowToConfig(row db.DownloadClientConfig) Config {
	createdAt, _ := time.Parse(time.RFC3339, row.CreatedAt)
	updatedAt, _ := time.Parse(time.RFC3339, row.UpdatedAt)
	return Config{
		ID:        row.ID,
		Name:      row.Name,
		Kind:      row.Kind,
		Enabled:   row.Enabled,
		Priority:  int(row.Priority),
		Settings:  json.RawMessage(row.Settings),
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}
}
