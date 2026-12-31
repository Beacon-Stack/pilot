// Package mediaserver manages media server configurations (Plex, Emby, Jellyfin).
package mediaserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/pilot/internal/core/dbutil"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/failing"
	"github.com/beacon-stack/pilot/internal/registry"
	"github.com/beacon-stack/pilot/pkg/plugin"
)

// ErrNotFound is returned when a media server config does not exist.
var ErrNotFound = errors.New("media server not found")

// Config is the domain representation of a stored media server configuration.
type Config struct {
	ID        string
	Name      string
	Kind      string // "plex", "emby", "jellyfin"
	Enabled   bool
	Settings  json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateRequest carries the fields needed to create a media server config.
type CreateRequest struct {
	Name     string
	Kind     string
	Enabled  bool
	Settings json.RawMessage
}

// UpdateRequest carries the fields needed to update a media server config.
type UpdateRequest = CreateRequest

// Service manages media server configurations.
type Service struct {
	q   db.Querier
	reg *registry.Registry

	failing *failing.Tracker // nil until SetLogger
}

// NewService creates a new Service.
func NewService(q db.Querier, reg *registry.Registry) *Service {
	return &Service{q: q, reg: reg}
}

// SetLogger makes the service log a media server it has to skip.
func (s *Service) SetLogger(logger *slog.Logger) { s.failing = failing.New(logger) }

// Create persists a new media server configuration.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Config, error) {
	settings := req.Settings
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}
	if _, err := s.reg.NewMediaServer(req.Kind, settings); err != nil {
		return Config{}, fmt.Errorf("invalid media server kind or settings: %w", err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	row, err := s.q.CreateMediaServerConfig(ctx, db.CreateMediaServerConfigParams{
		ID:        uuid.New().String(),
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Settings:  string(settings),
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		return Config{}, fmt.Errorf("inserting media server config: %w", err)
	}
	return rowToConfig(row), nil
}

// Get returns a media server config by ID. Returns ErrNotFound if absent.
func (s *Service) Get(ctx context.Context, id string) (Config, error) {
	row, err := s.q.GetMediaServerConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching media server %q: %w", id, err)
	}
	return rowToConfig(row), nil
}

// List returns all media server configs ordered by name.
func (s *Service) List(ctx context.Context) ([]Config, error) {
	rows, err := s.q.ListMediaServerConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing media server configs: %w", err)
	}
	configs := make([]Config, 0, len(rows))
	for _, row := range rows {
		configs = append(configs, rowToConfig(row))
	}
	return configs, nil
}

// Update replaces the mutable fields of a media server config.
// Returns ErrNotFound if the config does not exist.
func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (Config, error) {
	existing, err := s.q.GetMediaServerConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching media server %q for update: %w", id, err)
	}

	// The API masks secrets (API keys, tokens) as "***". A client that
	// sends the masked value back, or omits the key, keeps the stored one.
	settings := dbutil.MergeSettings(json.RawMessage(existing.Settings), req.Settings)
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}

	row, err := s.q.UpdateMediaServerConfig(ctx, db.UpdateMediaServerConfigParams{
		ID:        id,
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Settings:  string(settings),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("updating media server %q: %w", id, err)
	}
	return rowToConfig(row), nil
}

// Delete removes a media server config. Returns ErrNotFound if absent.
func (s *Service) Delete(ctx context.Context, id string) error {
	if _, err := s.q.GetMediaServerConfig(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching media server %q for delete: %w", id, err)
	}
	if err := s.q.DeleteMediaServerConfig(ctx, id); err != nil {
		return fmt.Errorf("deleting media server %q: %w", id, err)
	}
	return nil
}

// Test instantiates the media server plugin and verifies connectivity.
// Returns ErrNotFound if the config does not exist.
func (s *Service) Test(ctx context.Context, id string) error {
	cfg, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	ms, err := s.reg.NewMediaServer(cfg.Kind, cfg.Settings)
	if err != nil {
		return fmt.Errorf("instantiating media server plugin: %w", err)
	}
	return ms.Test(ctx)
}

// ShowListers returns every enabled media server that can list the
// episodes it holds. A server whose plugin can't be built is skipped.
func (s *Service) ShowListers(ctx context.Context) ([]plugin.ShowLister, error) {
	configs, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []plugin.ShowLister
	for _, cfg := range configs {
		if !cfg.Enabled {
			continue
		}
		ms, err := s.reg.NewMediaServer(cfg.Kind, cfg.Settings)
		if err != nil {
			s.failing.Failed(ctx, cfg.ID, err, "media server skipped: its settings don't work", "media_server", cfg.Name, "media_server_id", cfg.ID)
			continue
		}
		s.failing.OK(ctx, cfg.ID, "media server settings work again", "media_server", cfg.Name, "media_server_id", cfg.ID)
		if lister, ok := ms.(plugin.ShowLister); ok {
			out = append(out, lister)
		}
	}
	return out, nil
}

// rowToConfig converts a DB row into the domain Config type.
func rowToConfig(row db.MediaServerConfig) Config {
	createdAt, _ := time.Parse(time.RFC3339, row.CreatedAt)
	updatedAt, _ := time.Parse(time.RFC3339, row.UpdatedAt)

	return Config{
		ID:        row.ID,
		Name:      row.Name,
		Kind:      row.Kind,
		Enabled:   row.Enabled,
		Settings:  json.RawMessage(row.Settings),
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}
}
