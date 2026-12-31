package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/beacon-stack/pulse/pkg/auth"

	// Register indexer plugins so they self-register with registry.Default.
	"github.com/beacon-stack/pilot/internal/redact"
	_ "github.com/beacon-stack/pilot/plugins/indexers/newznab"
	_ "github.com/beacon-stack/pilot/plugins/indexers/torznab"

	// Register downloader plugins.
	_ "github.com/beacon-stack/pilot/plugins/downloaders/deluge"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/haul"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/nzbget"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/qbittorrent"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/sabnzbd"
	_ "github.com/beacon-stack/pilot/plugins/downloaders/transmission"

	// Register notification plugins.

	// Register media server plugins.
	_ "github.com/beacon-stack/pilot/plugins/mediaservers/emby"
	_ "github.com/beacon-stack/pilot/plugins/mediaservers/jellyfin"
	_ "github.com/beacon-stack/pilot/plugins/mediaservers/plex"

	// Register import list plugins.
	_ "github.com/beacon-stack/pilot/plugins/importlists/custom_list"
	_ "github.com/beacon-stack/pilot/plugins/importlists/plex_watchlist_tv"
	_ "github.com/beacon-stack/pilot/plugins/importlists/tmdb_popular_tv"
	_ "github.com/beacon-stack/pilot/plugins/importlists/tmdb_trending_tv"
	_ "github.com/beacon-stack/pilot/plugins/importlists/trakt_list_tv"
	_ "github.com/beacon-stack/pilot/plugins/importlists/trakt_popular_tv"
	_ "github.com/beacon-stack/pilot/plugins/importlists/trakt_trending_tv"

	"github.com/beacon-stack/pulse/pkg/healthcheck"
	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/beacon-stack/pulse/pkg/log/plugins/file"
	"github.com/beacon-stack/pulse/pkg/log/plugins/loki"
	"github.com/beacon-stack/pulse/pkg/metrics"
	"github.com/beacon-stack/pulse/pkg/notify"
	"github.com/beacon-stack/pulse/pkg/tmdbsuggest"

	"github.com/beacon-stack/pilot/internal/api"
	apiv1 "github.com/beacon-stack/pilot/internal/api/v1"
	"github.com/beacon-stack/pilot/internal/api/ws"
	"github.com/beacon-stack/pilot/internal/appinfo"
	"github.com/beacon-stack/pilot/internal/appmetrics"
	"github.com/beacon-stack/pilot/internal/availability"
	"github.com/beacon-stack/pilot/internal/config"
	"github.com/beacon-stack/pilot/internal/core/activity"
	"github.com/beacon-stack/pilot/internal/core/backup"
	"github.com/beacon-stack/pilot/internal/core/blocklist"
	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/failedgrab"
	"github.com/beacon-stack/pilot/internal/core/firstrun"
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
	"github.com/beacon-stack/pilot/internal/core/stallwatcher"
	"github.com/beacon-stack/pilot/internal/core/stats"
	"github.com/beacon-stack/pilot/internal/core/subtitles"
	"github.com/beacon-stack/pilot/internal/core/unmapped"
	"github.com/beacon-stack/pilot/internal/db"
	dbgen "github.com/beacon-stack/pilot/internal/db/generated"
	"github.com/beacon-stack/pilot/internal/events"
	"github.com/beacon-stack/pilot/internal/metadata/animelist"
	"github.com/beacon-stack/pilot/internal/metadata/apimetrics"
	"github.com/beacon-stack/pilot/internal/metadata/tmdbtv"
	"github.com/beacon-stack/pilot/internal/notifications"
	pulseint "github.com/beacon-stack/pilot/internal/pulse"
	"github.com/beacon-stack/pilot/internal/ratelimit"
	"github.com/beacon-stack/pilot/internal/registry"
	"github.com/beacon-stack/pilot/internal/scheduler"
	"github.com/beacon-stack/pilot/internal/scheduler/jobs"
	"github.com/beacon-stack/pilot/internal/sonarrimport"
	"github.com/beacon-stack/pilot/internal/trakt"
	"github.com/beacon-stack/pilot/internal/version"
)

func main() {
	// "pilot healthcheck" (and the wget link) answer the container health
	// check and exit; the image has no shell or wget of its own.
	healthcheck.Run(os.Args, "http://127.0.0.1:"+envOr("PILOT_SERVER_PORT", "8383")+"/health")
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var cfgFile string
	flag.StringVar(&cfgFile, "config", "", "path to config file (default: ~/.config/pilot/config.yaml)")
	flag.Parse()

	// Config
	cfg, err := config.Load(cfgFile)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// Logger
	// Shared module from pulse/pkg/log — stdout JSON, ring buffer
	// behind /api/v1/system/logs, pluggable sinks (Loki, file)
	// configured via env vars.
	logger, logSystem := beaconlog.New(beaconlog.Config{
		Service: "pilot",
		Level:   cfg.Log.Level,
		Format:  cfg.Log.Format,
	})
	// What /metrics serves. The logger is wrapped first, so every line
	// written from here on is counted by level.
	appMetrics := metrics.New(metrics.Options{App: "pilot", Version: version.Version, BuildTime: version.BuildTime})
	// Then every line is scrubbed of keys and of addresses that carry one.
	base := redact.Logger(appMetrics.WrapLogger(logger))
	slog.SetDefault(base)
	// Each part of the app writes under its own name; CLAUDE.md lists them.
	component := func(name string) *slog.Logger { return beaconlog.Component(base, name) }
	logger = component("app")
	defer logSystem.Close(context.Background())

	if url := os.Getenv("BEACON_LOG_LOKI_URL"); url != "" {
		p, err := loki.New(loki.Config{
			Service:   "pilot",
			URL:       url,
			TenantID:  os.Getenv("BEACON_LOG_LOKI_TENANT"),
			BasicUser: os.Getenv("BEACON_LOG_LOKI_USER"),
			BasicPass: os.Getenv("BEACON_LOG_LOKI_PASS"),
		})
		if err != nil {
			logger.Warn("loki plugin disabled", "error", err)
		} else {
			logSystem.Add(p)
			logger.Info("log sink: loki", "url", url)
		}
	}
	if path := os.Getenv("BEACON_LOG_FILE_PATH"); path != "" {
		p, err := file.New(file.Config{Path: path})
		if err != nil {
			logger.Warn("file log plugin disabled", "error", err)
		} else {
			logSystem.Add(p)
			logger.Info("log sink: file", "path", path)
		}
	}
	dockerLogs := beaconlog.NewDockerLogsReader()

	// Advisory config file permission check.
	checkPath := cfg.ConfigFile
	if checkPath == "" {
		checkPath = cfgFile
	}
	if checkPath != "" {
		if info, statErr := os.Stat(checkPath); statErr == nil {
			if info.Mode()&0o044 != 0 {
				if chmodErr := os.Chmod(checkPath, 0o600); chmodErr != nil {
					logger.Warn("config file is group- or world-readable and chmod failed — please run: chmod 600 "+checkPath,
						"path", checkPath,
						"error", chmodErr,
					)
				} else {
					logger.Info("fixed config file permissions to 0600", "path", checkPath)
				}
			}
		}
	}

	// API Key
	generated, err := config.EnsureAPIKey(cfg)
	if err != nil {
		return fmt.Errorf("ensuring API key: %w", err)
	}
	if generated {
		if _, persistErr := config.WriteConfigKey(cfg.ConfigFile, "auth.api_key", cfg.Auth.APIKey.Value()); persistErr != nil {
			fmt.Fprintf(os.Stderr, "\n  !! API key generated but could not be saved to disk.\n"+
				"  !! It will change on next restart. Set it now in your client:\n"+
				"  !!\n"+
				"  !!   API key: %s\n"+
				"  !!\n"+
				"  !! Hint: mount a writable volume at /config (Docker) or ensure\n"+
				"  !!        ~/.config/pilot/ is writable.\n\n",
				cfg.Auth.APIKey.Value())
			logger.Warn("API key generated but could not be persisted — it will change on next restart",
				"hint", "mount a writable volume at /config (Docker) or ensure ~/.config/pilot/ is writable",
				"error", persistErr,
			)
		} else {
			logger.Info("API key generated and saved to config — stable across restarts")
		}
	} else {
		logger.Info("API key loaded", "source", "config/env")
	}

	// Who may use the app. Settings live in auth.json beside the database;
	// the first start after an upgrade takes them from config.yaml, where
	// older versions kept the login.
	gate, err := auth.Open(auth.Options{
		App:           appinfo.AppName,
		APIKey:        cfg.Auth.APIKey.Value(),
		AllowedHosts:  cfg.Server.AllowedHosts,
		LocalNetworks: cfg.Auth.LocalNetworks,
	}, filepath.Dir(cfg.Database.Path), auth.Settings{
		Required:     cfg.Auth.Required,
		Username:     cfg.Auth.Username,
		PasswordHash: cfg.Auth.PasswordHash.Value(),
	})
	if err != nil {
		return fmt.Errorf("loading login settings: %w", err)
	}
	switch gate.Settings().Mode() {
	case auth.RequiredEverywhere:
		logger.Info("a login is required from every address")
	case auth.RequiredOutside:
		logger.Info("the local network needs no login; other addresses log in")
	default:
		logger.Info("no login: the local network gets in, other addresses are refused")
	}

	// Startup banner
	configFile := cfg.ConfigFile
	if configFile == "" {
		configFile = "(none — using defaults/env)"
	}
	logger.Info(appinfo.AppName+" starting",
		"version", version.Version,
		"build_time", version.BuildTime,
		"go", version.GoVersion(),
		"db_path", cfg.Database.Path,
		"config_file", configFile,
	)

	// Database restore staging check
	if cfg.Database.Path != "" {
		if applied, restoreErr := backup.ApplyStagedRestore(cfg.Database.Path); restoreErr != nil {
			logger.Warn("failed to swap restore file into place", "error", restoreErr)
		} else if applied {
			logger.Info("database restored from backup")
		}
	}

	// Database
	database, err := db.Open(cfg.Database)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	logger.Info("database connected", "path", cfg.Database.Path)

	if err := db.Migrate(database.SQL); err != nil {
		return fmt.Errorf("running migrations: %w", err)
	}

	logger.Info("database migrations up to date")

	// Event bus
	bus := events.New(component("events"))
	appmetrics.CountEvents(bus, appMetrics.Registerer())
	appMetrics.DB(database.SQL, "main")
	metadataMetrics := apimetrics.New(appMetrics.Registerer())

	// Services
	queries := dbgen.New(database.SQL)

	qualitySvc := quality.NewService(queries, bus)
	librarySvc := library.NewService(queries, bus)
	if err := firstrun.Run(context.Background(), qualitySvc, librarySvc, firstrun.Options{}, component("library")); err != nil {
		logger.Warn("first-run defaults failed", "error", err)
	}

	// Resolve the effective TMDB key: Settings-UI override wins over the
	// baked default. Changes made in the UI take effect at next Pilot
	// restart (the tmdbtv client caches the key at construction).
	providerResolver := provider.NewResolver(queries)
	effectiveTMDBKey, source, err := providerResolver.EffectiveKey(context.Background(), provider.TMDB)
	if err != nil {
		logger.Error("failed to resolve TMDB key", "error", err)
		os.Exit(1)
	}

	var tmdbClient *tmdbtv.Client
	if effectiveTMDBKey != "" {
		tmdbClient = tmdbtv.New(effectiveTMDBKey, component("metadata"))
		tmdbClient.Instrument(metadataMetrics.For("tmdb"))
		logger.Info("TMDB metadata client configured", "source", source)
	} else {
		logger.Warn("TMDB metadata client disabled — no baked default and no Settings override",
			"hint", "set one in Settings \u2192 Providers or rebuild the image with TMDB_API_KEY")
	}
	var showMeta show.MetadataProvider
	var suggestTMDB tmdbsuggest.Getter
	if tmdbClient != nil {
		showMeta = tmdbClient
		suggestTMDB = tmdbClient
	}

	// Anime-Lists XML lookup — auto-flags Japanese animation series and
	// drives the absolute-episode-number population on add/refresh, which
	// in turn makes anime-aware indexer queries possible. Caches the XML
	// alongside config.yaml so a missing GitHub doesn't break series add
	// after first run. Started below alongside the rest of the app
	// lifecycle. Pre-start lookups return false safely (empty index).
	animeListSvc := animelist.New(
		// Beside the database: the config file's folder is unknown on a
		// first start, before the file exists.
		filepath.Join(filepath.Dir(cfg.Database.Path), "anime-list.xml"),
		component("metadata"),
	)

	// Adapter: animelist.Service exposes its native Mapping type; the
	// show.AnimeLookup interface uses show.CourBound (kept local to
	// avoid show importing animelist). Convert at the boundary.
	showSvc := show.NewService(queries, showMeta, animeLookupAdapter{animeListSvc}, bus, component("show"))

	indexerRL := ratelimit.New()
	indexerSvc := indexer.NewService(queries, registry.Default, bus, indexerRL, component("indexer"))
	indexerSvc.Instrument(appMetrics.Registerer())
	// Which indexers keep missing, as of the last run, so the first
	// searches after a restart don't wait the full timeout on them.
	if err := indexerSvc.LoadHealth(context.Background()); err != nil {
		logger.Warn("starting with no indexer health", "error", err)
	}

	downloaderSvc := downloader.NewService(queries, registry.Default, bus, component("downloader"))
	downloaderSvc.Instrument(appMetrics.Registerer())
	mediaServerSvc := mediaserver.NewService(queries, registry.Default)
	mediaServerSvc.SetLogger(component("mediaserver"))
	blocklistSvc := blocklist.NewService(queries, component("blocklist"))
	mediaManagementSvc := mediamanagement.NewService(queries)
	recycleSvc := recyclebin.New(mediaManagementSvc, component("recyclebin"))
	showSvc.SetRecycler(recycleSvc)
	// Files other apps (Atlas) mark for removal. A person decides; an
	// approved file goes to the recycle bin, never deleted outright.
	removalSvc := removal.NewService(removal.Config{
		Queries: queries,
		Roots: func(ctx context.Context) ([]string, error) {
			libs, err := librarySvc.List(ctx)
			if err != nil {
				return nil, err
			}
			roots := make([]string, 0, len(libs))
			for _, l := range libs {
				roots = append(roots, l.RootPath)
			}
			return roots, nil
		},
		Bin:    recycleSvc,
		Files:  showSvc,
		Logger: component("removal"),
	})
	if err := removalSvc.ClearInterrupted(context.Background()); err != nil {
		logger.Warn("could not clear removals interrupted by the last stop", "error", err)
	}
	qualityDefSvc := quality.NewDefinitionService(queries)
	queueSvc := queue.NewService(queries, downloaderSvc, bus, component("queue"))
	queueSvc.SetSeedRecorder(indexerSvc)
	// Failed downloads: blocklist + request a re-search (all clients).
	queueSvc.SetFailureHandler(failedgrab.New(blocklistSvc, bus, component("queue")))
	remotePathSvc := remotepath.NewService(queries)
	queueSvc.SetPathMapper(remotePathSvc)
	stallWatcher := stallwatcher.NewService(queries, blocklistSvc, downloaderSvc, bus, component("stallwatcher"))
	stallWatcher.Instrument(appMetrics.Registerer())

	importerSvc := importer.NewService(queries, bus, component("importer"), mediaManagementSvc, animeListSvc, blocklistSvc)
	importerSvc.Instrument(appMetrics.Registerer())
	importerSvc.Subscribe()

	activitySvc := activity.NewService(queries, component("activity"))
	activitySvc.Subscribe(bus)

	statsSvc := stats.NewService(queries)

	var traktClient *trakt.Client
	if !cfg.Trakt.ClientID.IsEmpty() {
		traktClient = trakt.New(cfg.Trakt.ClientID.Value(), component("metadata"))
		traktClient.Instrument(metadataMetrics.For("trakt"))
	}

	importListSvc := importlist.NewService(queries, registry.Default, showSvc, tmdbClient, traktClient, component("importlist"))
	importListSvc.Instrument(appMetrics.Registerer())

	sonarrImportSvc := sonarrimport.NewService(showSvc, qualitySvc, librarySvc, indexerSvc, downloaderSvc)

	wsHub := ws.NewHub(component("api"))
	bus.Subscribe(wsHub.HandleEvent)
	// Re-search after the stall watcher or failed-download handler
	// blocklists a dead automatic grab.
	bus.Subscribe(apiv1.NewAutoSearchRetryHandler(showSvc, indexerSvc, downloaderSvc, blocklistSvc, qualitySvc, component("search")))
	// Search for episodes a metadata refresh found after they aired.
	bus.Subscribe(apiv1.NewSearchRequestHandler(queries, showSvc, indexerSvc, downloaderSvc, blocklistSvc, qualitySvc, component("search")))

	// Scheduler
	sched := scheduler.New(component("scheduler"))
	sched.Add(jobs.QueuePoll(queueSvc, 30*time.Second, component("queue")))
	availabilitySvc := availability.NewService(mediaServerSvc, queueSvc, showSvc, component("mediaserver"))
	availabilitySvc.Instrument(appMetrics.Registerer())
	availabilitySvc.UseDisplaySettings(availability.NewDisplaySettings(queries))
	sched.Add(jobs.AvailabilityRefresh(availabilitySvc))
	go func() {
		// Read the media servers once at start so the first page load is right.
		_ = availabilitySvc.Refresh(context.Background()) // it logs its own failure
	}()
	unmappedSvc := unmapped.New(queries, showSvc)
	sched.Add(jobs.LibraryScan(librarySvc, showSvc, unmappedSvc, queries, component("library")))
	sched.Add(jobs.RSSSync(indexerSvc, queries, downloaderSvc, blocklistSvc, qualitySvc, component("search")))
	sched.Add(jobs.DownloadCleanup(queries, downloaderSvc, blocklistSvc, component("downloader")))
	sched.Add(jobs.RefreshMetadata(showSvc, component("show")))
	sched.Add(jobs.StatsSnapshot(statsSvc, component("stats")))
	sched.Add(jobs.ImportListSync(importListSvc))
	sched.Add(jobs.ActivityPrune(activitySvc, component("activity")))
	sched.Add(jobs.FileExistenceReconciler(queries, bus, component("importer")))
	sched.Add(jobs.ImportRetry(importerSvc, component("importer")))
	healthSvc := health.NewService(queries, downloaderSvc, indexerSvc)
	healthSvc.SetLogger(component("health"))
	var backupSvc *backup.Service
	if cfg.Database.Path != "" {
		backupSvc = backup.NewService(database.SQL, queries, cfg.Database.Path)
		sched.Add(jobs.ScheduledBackup(backupSvc, component("backup")))
	}
	sched.Add(jobs.HealthCheck(healthSvc))
	sched.Add(jobs.RecycleBinCleanup(recycleSvc, component("recyclebin")))
	sched.Instrument(appMetrics.Registerer())

	// Pulse integration (optional)
	pulseIntegration, err := pulseint.New(cfg.Pulse, cfg.Server.Host, cfg.Server.Port, cfg.Auth.APIKey.Value(), component("pulse"))
	if err != nil {
		logger.Warn("pulse integration failed — continuing without it", "error", err)
	}
	if pulseIntegration != nil {
		defer pulseIntegration.Close()
		pulseIntegration.Instrument(appMetrics.Registerer())
	}

	// Subtitles: Morse, when the Pulse this app is connected to has one.
	if pulseIntegration != nil && pulseIntegration.Client != nil {
		subs := subtitles.New("pilot", func(ctx context.Context) (subtitles.Endpoint, bool, error) {
			found, err := pulseIntegration.Client.DiscoverByCapability(ctx, subtitles.Capability)
			if err != nil {
				return subtitles.Endpoint{}, false, err
			}
			for _, svc := range found {
				if svc.Status == "online" && svc.APIURL != "" {
					return subtitles.Endpoint{URL: svc.APIURL, APIKey: svc.APIKey}, true, nil
				}
			}
			return subtitles.Endpoint{}, false, nil
		}, nil, component("subtitles"))
		subs.Instrument(appMetrics.Registerer())
		importerSvc.SetSubtitles(subs)
		showSvc.SetSubtitles(subs)
	}

	// Notifications
	// Through Pulse when connected to one that has channels, otherwise from
	// Pilot's own channels (pulse/pkg/notify).
	notifyStore, notifyOutbox, err := notifications.Setup(context.Background(), notifications.Deps{
		DB: database.SQL, Q: queries, Bus: bus, Log: component("notifications"),
		Hub: func() notify.Hub {
			if pulseIntegration == nil || pulseIntegration.Client == nil {
				return nil
			}
			return pulseIntegration.Client.NotifyHub()
		},
	})
	if err != nil {
		logger.Error("notifications unavailable", "error", err)
		os.Exit(1)
	}

	notifyOutbox.Instrument(appMetrics.Registerer())

	appmetrics.Register(appMetrics, appmetrics.Deps{
		DB:              database.SQL,
		Queries:         queries,
		Profiles:        qualitySvc,
		Queue:           queueSvc,
		Indexers:        indexerSvc,
		Health:          healthSvc,
		Backups:         backupSvc,
		WSClients:       wsHub.Clients,
		AnimeListLoaded: animeListSvc.LastLoaded,
	})

	// HTTP router
	startTime := time.Now()
	router := api.NewRouter(api.RouterConfig{
		Metrics:                appMetrics,
		Auth:                   cfg.Auth.APIKey,
		Gate:                   gate,
		AllowedHosts:           cfg.Server.AllowedHosts,
		Logger:                 component("api"),
		StartTime:              startTime,
		DB:                     database.SQL,
		NotifyStore:            notifyStore,
		NotifyOutbox:           notifyOutbox,
		DBType:                 "sqlite",
		DBPath:                 cfg.Database.Path,
		ConfigFile:             cfg.ConfigFile,
		TMDBKeyConfigured:      !cfg.TMDB.APIKey.IsEmpty(),
		TMDBKeyIsDefault:       cfg.TMDBKeyIsDefault,
		LogSystem:              logSystem,
		DockerLogs:             dockerLogs,
		Queries:                queries,
		ShowService:            showSvc,
		TMDB:                   suggestTMDB,
		QualityService:         qualitySvc,
		LibraryService:         librarySvc,
		IndexerService:         indexerSvc,
		DownloaderService:      downloaderSvc,
		MediaServerService:     mediaServerSvc,
		Availability:           availabilitySvc,
		BlocklistService:       blocklistSvc,
		MediaManagementService: mediaManagementSvc,
		QualityDefService:      qualityDefSvc,
		QueueService:           queueSvc,
		ImporterService:        importerSvc,
		ActivityService:        activitySvc,
		StatsService:           statsSvc,
		ImportListService:      importListSvc,
		SonarrImportService:    sonarrImportSvc,
		ProviderResolver:       providerResolver,
		ReleaseProfileService:  releaseprofile.NewService(queries),
		RemotePathService:      remotePathSvc,
		WSHub:                  wsHub,
		Scheduler:              sched,
		HealthService:          healthSvc,
		BackupService:          backupSvc,
		RecycleBinService:      recycleSvc,
		RemovalService:         removalSvc,
		SeriesBulkService:      seriesbulk.New(database.SQL, recycleSvc, bus, component("show")),
		UnmappedService:        unmappedSvc,
		PulseSyncHandler:       pulseSyncHandler(pulseIntegration, indexerSvc, downloaderSvc),
	})

	logStartup(logger, cfg.Log.Level, gate.Settings().Mode(), pulseIntegration != nil,
		librarySvc, indexerSvc, downloaderSvc, mediaServerSvc)

	// Background services
	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	// Anime-Lists XML — fetch + daily refresh. Disk fallback means
	// startup is fast; the network fetch happens asynchronously.
	animeListSvc.Start(appCtx)
	go notifyOutbox.Run(appCtx)
	go (&notify.HealthWatcher{Outbox: notifyOutbox, Check: notifications.HealthCheck(func(ctx context.Context) []health.Issue {
		return healthSvc.Report(ctx).Issues
	})}).Run(appCtx)

	// One-shot anime backfill sweep — catches series added before anime
	// detection existed and upgrades their series_type + populates
	// absolute_number on episodes. Idempotent; safe to run on every
	// startup. Runs in a goroutine so it doesn't block HTTP server
	// readiness; the disk-cached XML is loaded synchronously at New()
	// so the lookup is already populated even if the network fetch is
	// still in flight.
	go showSvc.BackfillAnimeForAllSeries(appCtx)

	// Pulse sync — pull indexers, download clients, quality profiles, and shared settings from the control plane.
	if pulseIntegration != nil {
		go pulseIntegration.StartSyncLoop(appCtx, indexerSvc, downloaderSvc, qualitySvc, mediaManagementSvc, 30*time.Second)
	}

	// Stall watcher: poll Haul every 60s for dead torrents and blocklist
	// the corresponding releases.
	go stallWatcher.Run(appCtx)

	go sched.Start(appCtx)

	// Series added before Pilot stored IMDb/TVDB ids get them a minute
	// after start (the 12-hour metadata job also catches any it missed).
	go func() {
		select {
		case <-appCtx.Done():
			return
		case <-time.After(time.Minute):
		}
		if _, err := showSvc.BackfillExternalIDs(appCtx); err != nil {
			logger.Warn("external ids backfill failed", "error", err)
		}
	}()

	// HTTP server
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("HTTP server listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serverErr:
		return fmt.Errorf("server error: %w", err)
	case sig := <-quit:
		logger.Info("shutdown signal received", "signal", sig)
	}

	// Stop the scheduler and background goroutines.
	appCancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutCancel()

	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("graceful shutdown failed: %w", err)
	}

	logger.Info("server stopped cleanly")
	return nil
}

// logStartup writes the one line that says what this instance is and what
// it has to work with.
func logStartup(logger *slog.Logger, level, authMode string, pulse bool, libraries *library.Service,
	indexers *indexer.Service, clients *downloader.Service, servers *mediaserver.Service) {
	ctx := context.Background()
	if level == "" {
		level = "info"
	}
	logger.InfoContext(ctx, appinfo.AppName+" ready",
		"version", version.Version, "log_level", level, "auth", authMode, "pulse_connected", pulse,
		"libraries", count(libraries.List(ctx)), "indexers", count(indexers.List(ctx)),
		"download_clients", count(clients.List(ctx)), "media_servers", count(servers.List(ctx)))
}

// count is the length of a list, or -1 when it could not be read.
func count[T any](list []T, err error) int {
	if err != nil {
		return -1
	}
	return len(list)
}

// pulseSyncHandler returns the Pulse sync webhook handler, or nil if disabled.
func pulseSyncHandler(integration *pulseint.Integration, indexerSvc *indexer.Service, dlSvc *downloader.Service) http.HandlerFunc {
	if integration == nil {
		return nil
	}
	return integration.SyncHandler(indexerSvc, dlSvc)
}

// animeLookupAdapter satisfies show.AnimeLookup by wrapping
// animelist.Service. The IsAnime and TVDBSeasonToAbsolute methods are
// promoted directly from the embedded *Service; only CourBounds needs
// a real conversion because the interface uses the show-package's
// CourBound type while animelist exposes its own native Mapping.
type animeLookupAdapter struct {
	*animelist.Service
}

func (a animeLookupAdapter) CourBounds(tmdbID int) []show.CourBound {
	mappings := a.Service.Mappings(tmdbID)
	if len(mappings) == 0 {
		return nil
	}
	out := make([]show.CourBound, len(mappings))
	for i, m := range mappings {
		out[i] = show.CourBound{
			TVDBSeason: m.DefaultTVDBSeason,
			TMDBSeason: m.TMDBSeason,
			TMDBOffset: m.TMDBOffset,
			Name:       m.Name,
		}
	}
	return out
}

// envOr returns the environment variable, or def when it's unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
