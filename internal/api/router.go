package api

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"time"

	"github.com/beacon-stack/pulse/pkg/auth"
	"github.com/beacon-stack/pulse/pkg/auth/authapi"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/beacon-stack/pulse/pkg/metrics"
	"github.com/beacon-stack/pulse/pkg/notify"
	"github.com/beacon-stack/pulse/pkg/notify/notifyapi"
	"github.com/beacon-stack/pulse/pkg/tmdbsuggest"

	"github.com/beacon-stack/pilot/internal/api/middleware"
	v1 "github.com/beacon-stack/pilot/internal/api/v1"
	"github.com/beacon-stack/pilot/internal/api/ws"
	"github.com/beacon-stack/pilot/internal/appinfo"
	"github.com/beacon-stack/pilot/internal/availability"
	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/activity"
	"github.com/beacon-stack/pilot/internal/core/backup"
	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/health"
	"github.com/beacon-stack/pilot/internal/core/importer"
	"github.com/beacon-stack/pilot/internal/core/importlist"
	"github.com/beacon-stack/pilot/internal/core/indexer"
	"github.com/beacon-stack/pilot/internal/core/library"
	"github.com/beacon-stack/pilot/internal/core/mediamanagement"
	"github.com/beacon-stack/pilot/internal/core/mediaserver"
	"github.com/beacon-stack/pilot/internal/core/provider"
	"github.com/beacon-stack/pilot/internal/core/quality"
	"github.com/beacon-stack/pilot/internal/core/queue"
	"github.com/beacon-stack/pilot/internal/core/recyclebin"
	"github.com/beacon-stack/pilot/internal/core/releaseprofile"
	"github.com/beacon-stack/pilot/internal/core/remotepath"
	"github.com/beacon-stack/pilot/internal/core/removal"
	"github.com/beacon-stack/pilot/internal/core/seriesbulk"
	"github.com/beacon-stack/pilot/internal/core/show"
	"github.com/beacon-stack/pilot/internal/core/stats"
	"github.com/beacon-stack/pilot/internal/core/unmapped"
	"github.com/beacon-stack/pilot/internal/core/wanted"
	db "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/scheduler"
	"github.com/beacon-stack/pilot/internal/sonarrimport"
	"github.com/beacon-stack/pilot/internal/version"
	"github.com/beacon-stack/pilot/web"
)

// RouterConfig holds everything the router needs to function.
type RouterConfig struct {
	Auth config.Secret
	// Gate decides who may use the app (pulse/pkg/auth). When nil, one is
	// built from Auth with default settings: no login, local network only.
	Gate *auth.Auth
	// AllowedHosts is server.allowed_hosts: extra names trusted for
	// local, no-login access.
	AllowedHosts           []string
	Logger                 *slog.Logger
	StartTime              time.Time
	DB                     *sql.DB
	DBType                 string
	DBPath                 string
	ConfigFile             string
	TMDBKeyConfigured      bool
	TMDBKeyIsDefault       bool
	LogSystem              *beaconlog.System
	DockerLogs             *beaconlog.DockerLogsReader
	Queries                db.Querier
	ShowService            *show.Service
	TMDB                   tmdbsuggest.Getter    // for Discover's search suggestions; nil without a TMDB key
	Availability           *availability.Service // nil: series carry no availability
	QualityService         *quality.Service
	LibraryService         *library.Service
	IndexerService         *indexer.Service
	DownloaderService      *downloader.Service
	NotifyStore            *notify.Store
	NotifyOutbox           *notify.Outbox
	MediaServerService     *mediaserver.Service
	BlocklistService       *blocklist.Service
	MediaManagementService *mediamanagement.Service
	QualityDefService      *quality.DefinitionService
	QueueService           *queue.Service
	ImporterService        *importer.Service
	ActivityService        *activity.Service
	StatsService           *stats.Service
	ImportListService      *importlist.Service
	SonarrImportService    *sonarrimport.Service
	ProviderResolver       *provider.Resolver
	ReleaseProfileService  *releaseprofile.Service
	WSHub                  *ws.Hub
	Scheduler              *scheduler.Scheduler
	HealthService          *health.Service
	RemotePathService      *remotepath.Service
	BackupService          *backup.Service
	RecycleBinService      *recyclebin.Service
	RemovalService         *removal.Service // files other apps marked for removal; nil: no such routes
	SeriesBulkService      *seriesbulk.Service
	UnmappedService        *unmapped.Service
	PulseSyncHandler       http.HandlerFunc
	Metrics                *metrics.Registry // what GET /metrics serves; nil leaves the route out
}

const restorePath = "/api/v1/system/restore"

// NewRouter builds and returns the application HTTP handler.
func NewRouter(cfg RouterConfig) http.Handler {
	r := chi.NewRouter()

	// Global middleware — applied to every request including /health.
	r.Use(chimiddleware.RequestID)
	r.Use(middleware.SecurityHeaders)
	// 1 MiB, except the database restore upload, which limits itself.
	r.Use(middleware.MaxRequestBodySize(1<<20, restorePath))
	r.Use(beaconlog.RequestLogger(cfg.Logger, beaconlog.RequestOptions{Changes: true}))
	// Outside Recovery, so the 500 a panic becomes is counted.
	r.Use(cfg.Metrics.Middleware)
	r.Use(middleware.Recovery(cfg.Logger))

	// Unauthenticated health check for load balancers / container probes.
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	// Browser login/logout/status — the only unauthenticated /api routes.
	gate := cfg.Gate
	if gate == nil {
		gate = auth.New(auth.Options{App: appinfo.AppName, APIKey: cfg.Auth.Value(), AllowedHosts: cfg.AllowedHosts}, auth.Settings{})
	}
	r.Get("/api/v1/auth/status", gate.StatusHandler())
	r.Post("/api/v1/auth/login", gate.LoginHandler())
	r.Post("/api/v1/auth/logout", gate.LogoutHandler())

	// Every route registered on `protected` (including the huma API and
	// its docs) requires an X-Api-Key header, a session cookie, or (by
	// default) a request from a local address. Auth is
	// attached per route rather than by path prefix so nothing can route
	// around it.
	protected := r.With(gate.Middleware, logCaller(gate))

	// Metrics for Prometheus, behind the gate like everything else: the
	// figures describe the library and name the indexers in use. A scraper
	// on the local network gets in as any local caller does; one elsewhere
	// sends the API key (X-Api-Key, or ?apikey=).
	if cfg.Metrics != nil {
		protected.Method(http.MethodGet, "/metrics", cfg.Metrics.Handler())
	}

	// Pulse sync webhook — called by Beacon Pulse when configs change.
	if cfg.PulseSyncHandler != nil {
		protected.Post("/api/v1/hooks/pulse/sync", cfg.PulseSyncHandler)
	}

	// WebSocket endpoint — registered directly on chi so the upgrade
	// bypasses the huma JSON middleware stack.
	if cfg.WSHub != nil {
		protected.Get("/api/v1/ws", cfg.WSHub.ServeHTTP)
	}

	// Backup / restore — registered directly on chi (binary body/response, not JSON).
	if cfg.DB != nil && cfg.DBPath != "" {
		protected.Get("/api/v1/system/backup", v1.BackupHandler(cfg.DB, cfg.DBPath, cfg.Logger))
		protected.Post(restorePath, v1.RestoreHandler(cfg.DBPath, cfg.Logger))
	}
	if cfg.BackupService != nil {
		protected.Get("/api/v1/system/backups/{name}/download", v1.BackupDownloadHandler(cfg.BackupService, cfg.Logger))
	}

	humaConfig := huma.DefaultConfig(appinfo.AppName+" API", version.Version)
	humaConfig.DocsPath = "/api/docs"
	humaConfig.OpenAPIPath = "/api/openapi"
	humaConfig.SchemasPath = "/api/schemas"
	humaConfig.Info.Description = appinfo.AppName + " TV series manager API. " +
		"By default requests from the local network need no credentials and others are refused. " +
		"When a login is required, browsers log in with POST /api/v1/auth/login; other clients provide X-Api-Key."

	humaAPI := humachi.New(protected, humaConfig)

	// Register X-Api-Key security scheme for the docs UI.
	oapi := humaAPI.OpenAPI()
	if oapi.Components == nil {
		oapi.Components = &huma.Components{}
	}
	if oapi.Components.SecuritySchemes == nil {
		oapi.Components.SecuritySchemes = map[string]*huma.SecurityScheme{}
	}
	oapi.Components.SecuritySchemes["ApiKeyAuth"] = &huma.SecurityScheme{
		Type: "apiKey",
		In:   "header",
		Name: "X-Api-Key",
	}
	oapi.Security = []map[string][]string{{"ApiKeyAuth": {}}}

	authapi.Register(humaAPI, gate)
	v1.RegisterSystemRoutes(humaAPI, cfg.StartTime, cfg.DBType, cfg.DBPath, cfg.ConfigFile, cfg.Auth.Value(), cfg.TMDBKeyConfigured, cfg.TMDBKeyIsDefault, cfg.Logger)
	v1.RegisterUpdateRoutes(humaAPI)
	v1.RegisterRuntimeRoutes(humaAPI, cfg.StartTime)
	v1.RegisterEnvRoutes(humaAPI)
	v1.RegisterFilesystemRoutes(humaAPI)

	if cfg.LogSystem != nil {
		beaconlog.RegisterRoutesWithDocker(humaAPI, cfg.LogSystem, cfg.DockerLogs)
	}

	if cfg.ShowService != nil {
		// A nil *availability.Service must reach the routes as a nil
		// interface, not a non-nil one holding a nil pointer.
		if cfg.Availability != nil {
			v1.RegisterSeriesRoutes(humaAPI, cfg.ShowService, cfg.Availability)
		} else {
			v1.RegisterSeriesRoutes(humaAPI, cfg.ShowService, nil)
		}
		v1.RegisterDiscoverRoutes(humaAPI, cfg.ShowService, cfg.TMDB)
		v1.RegisterPeopleRoutes(humaAPI, cfg.ShowService)
		v1.RegisterEpisodeFileRoutes(humaAPI, cfg.ShowService, cfg.MediaManagementService)
	}

	if cfg.QualityService != nil {
		v1.RegisterQualityProfileRoutes(humaAPI, cfg.QualityService)
	}

	if cfg.LibraryService != nil {
		v1.RegisterLibraryRoutes(humaAPI, cfg.LibraryService)
	}

	if cfg.IndexerService != nil {
		v1.RegisterIndexerRoutes(humaAPI, cfg.IndexerService)
		v1.RegisterReleaseRoutes(humaAPI, cfg.IndexerService, cfg.ShowService, cfg.DownloaderService, cfg.BlocklistService, cfg.QualityService)
	}

	if cfg.DownloaderService != nil {
		v1.RegisterDownloadClientRoutes(humaAPI, cfg.DownloaderService)
	}

	// Haul history endpoints — needs querier (for grab_history
	// lookups), downloader (to find a Haul client), and importer
	// (to run the import pipeline).
	if cfg.Queries != nil && cfg.DownloaderService != nil && cfg.ImporterService != nil {
		v1.RegisterHaulHistoryRoutes(humaAPI, cfg.Queries, cfg.DownloaderService, cfg.ImporterService, cfg.RemotePathService)
	}
	if cfg.ImporterService != nil {
		v1.RegisterManualImportRoutes(humaAPI, cfg.ImporterService)
	}

	if cfg.NotifyStore != nil && cfg.NotifyOutbox != nil {
		notifyapi.Register(humaAPI, notifyapi.Options{App: "Pilot", Store: cfg.NotifyStore, Outbox: cfg.NotifyOutbox})
	}

	if cfg.MediaServerService != nil {
		v1.RegisterMediaServerRoutes(humaAPI, cfg.MediaServerService)
	}

	if cfg.BlocklistService != nil {
		v1.RegisterBlocklistRoutes(humaAPI, cfg.BlocklistService)
	}

	if cfg.MediaManagementService != nil {
		v1.RegisterMediaManagementRoutes(humaAPI, cfg.MediaManagementService)
	}

	if cfg.QualityDefService != nil {
		v1.RegisterQualityDefinitionRoutes(humaAPI, cfg.QualityDefService)
	}

	if cfg.QueueService != nil {
		v1.RegisterQueueRoutes(humaAPI, cfg.QueueService, cfg.BlocklistService)
	}

	if cfg.BackupService != nil {
		v1.RegisterBackupRoutes(humaAPI, cfg.BackupService)
	}
	if cfg.RecycleBinService != nil {
		v1.RegisterRecycleBinRoutes(humaAPI, cfg.RecycleBinService)
	}
	if cfg.RemovalService != nil {
		v1.RegisterRemovalRequestRoutes(humaAPI, cfg.RemovalService)
		if cfg.ShowService != nil && cfg.IndexerService != nil {
			v1.RegisterRemovedFileGrabRoute(humaAPI, cfg.RemovalService, cfg.ShowService, cfg.IndexerService,
				cfg.DownloaderService, cfg.BlocklistService, cfg.QualityService)
		}
	}
	if cfg.UnmappedService != nil {
		var scan func()
		if cfg.Scheduler != nil {
			scan = func() { _ = cfg.Scheduler.RunNow(context.Background(), "library_scan") }
		}
		v1.RegisterUnmappedFolderRoutes(humaAPI, cfg.UnmappedService, scan)
	}
	if cfg.SeriesBulkService != nil {
		v1.RegisterSeriesBulkRoutes(humaAPI, cfg.SeriesBulkService)
	}
	if cfg.RemotePathService != nil {
		v1.RegisterRemotePathMappingRoutes(humaAPI, cfg.RemotePathService)
	}
	if cfg.HealthService != nil {
		v1.RegisterHealthRoutes(humaAPI, cfg.HealthService)
	}
	if cfg.Scheduler != nil {
		v1.RegisterTaskRoutes(humaAPI, cfg.Scheduler)
	}

	if cfg.Queries != nil {
		v1.RegisterCalendarRoutes(humaAPI, cfg.Queries)
		// Pass the profile getter only when set: a nil *quality.Service in
		// a non-nil interface would panic on use.
		var profiles wanted.ProfileGetter
		if cfg.QualityService != nil {
			profiles = cfg.QualityService
		}
		v1.RegisterWantedRoutes(humaAPI, cfg.Queries, profiles)
		if cfg.ShowService != nil && cfg.IndexerService != nil && cfg.DownloaderService != nil {
			v1.RegisterWantedSearchRoutes(humaAPI, cfg.Queries, cfg.ShowService, cfg.IndexerService,
				cfg.DownloaderService, cfg.BlocklistService, cfg.QualityService, cfg.Logger)
		}
		v1.RegisterHistoryRoutes(humaAPI, cfg.Queries)
		v1.RegisterDelayRoutes(humaAPI, cfg.Queries)
		v1.RegisterDisplaySettingsRoutes(humaAPI, availability.NewDisplaySettings(cfg.Queries))
		v1.RegisterLanguageRoutes(humaAPI, cfg.Queries)
	}

	if cfg.ActivityService != nil {
		v1.RegisterActivityRoutes(humaAPI, cfg.ActivityService)
	}

	if cfg.StatsService != nil {
		v1.RegisterStatsRoutes(humaAPI, cfg.StatsService)
	}

	if cfg.ImportListService != nil {
		v1.RegisterImportListRoutes(humaAPI, cfg.ImportListService)
	}

	if cfg.SonarrImportService != nil {
		v1.RegisterImportRoutes(humaAPI, cfg.SonarrImportService)
	}

	if cfg.ReleaseProfileService != nil {
		v1.RegisterReleaseProfileRoutes(humaAPI, cfg.ReleaseProfileService)
	}

	if cfg.ProviderResolver != nil {
		v1.RegisterProviderRoutes(humaAPI, cfg.ProviderResolver)
	}

	// Serve the embedded React SPA — must come after all API routes.
	r.Handle("/*", web.ServeStatic())

	return r
}

// logCaller puts what kind of caller made the request on its log lines:
// api_key, session, or local for one let in by its address. Never who.
func logCaller(gate *auth.Auth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := beaconlog.With(r.Context(), "caller", callerKind(r.Context(), gate))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// callerKind works out how a request the gate let in got in: with the API
// key, or else by its address where that is enough, or else by a login.
func callerKind(ctx context.Context, gate *auth.Auth) string {
	if auth.ViaAPIKey(ctx) {
		return "api_key"
	}
	switch gate.Settings().Mode() {
	case auth.RequiredEverywhere:
		return "session"
	case auth.RequiredOutside:
		if _, local := gate.CallerAddress(ctx); !local {
			return "session"
		}
	}
	return "local"
}
