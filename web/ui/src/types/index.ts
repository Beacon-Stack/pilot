export interface SystemStatus {
  app_name: string;
  version: string;
  build_time: string;
  go_version: string;
  db_type: string;
  db_path?: string;
  uptime_seconds: number;
  start_time: string;
}

export interface Series {
  id: string;
  tmdb_id: number;
  imdb_id?: string;
  title: string;
  sort_title: string;
  year: number;
  overview: string;
  runtime_minutes?: number;
  genres: string[];
  poster_url?: string;
  fanart_url?: string;
  status: "continuing" | "ended" | "upcoming";
  series_type: "standard" | "daily" | "anime";
  monitor_type: string;
  network?: string;
  monitored: boolean;
  /** Whether a season announced after the series was added starts out monitored. */
  monitor_new_seasons: boolean;
  library_id: string;
  quality_profile_id: string;
  path?: string;
  added_at: string;
  updated_at: string;
  episode_count: number;
  episode_file_count: number;
  availability?: string;            // the most active state among its episodes
  available_episode_count?: number; // episodes on the media server
  download_progress?: number;       // 0..1 while downloading
  /** Alternate marketing/translated names from TMDB used for release-title matching. */
  alternate_titles?: string[];
}

export interface Season {
  id: string;
  series_id: string;
  season_number: number;
  monitored: boolean;
  episode_count: number;
  episode_file_count: number;
  total_size_bytes: number;
}

// Cour is the anime presentation projection — multi-cour shows like
// Jujutsu Kaisen have one Season row in TMDB but multiple cours per
// the Anime-Lists XML. The backend computes cours at read time; the
// UI renders them as if they were seasons.
export interface Cour {
  tvdb_season: number;
  // tmdb_season is the season we should fetch episodes from for this
  // cour. 0 for specials, otherwise normally 1.
  tmdb_season: number;
  // episode_offset is subtracted from TMDB-relative episode numbers
  // to display cour-relative ones (3x48 → 3x01 for cour 3 of JJK).
  episode_offset: number;
  name: string;
  monitored: boolean;
  episode_count: number;
  episode_file_count: number;
  total_size_bytes: number;
  episode_ids: string[];
}

export interface Episode {
  id: string;
  series_id: string;
  season_id: string;
  season_number: number;
  episode_number: number;
  absolute_number?: number;
  air_date?: string;
  title: string;
  overview: string;
  monitored: boolean;
  has_file: boolean;
  availability?: string;      // available, downloaded, downloading, wanted, upcoming or unmonitored
  download_progress?: number; // 0..1 while downloading
  still_path?: string;
  runtime_minutes?: number;
  /**
   * Set while the episode is held: its last file was removed through a
   * removal request, and nothing automatic fetches it again until a
   * person asks (a search or grab, Grab again or Restore on the Review
   * page, or Fetch it again).
   */
  held_since?: string;
}

export interface EpisodeFile {
  id: string;
  episode_id: string;
  series_id: string;
  path: string;
  size_bytes: number;
  quality: Quality;
  imported_at: string;
  indexed_at: string;
}

export interface Library {
  id: string;
  name: string;
  root_path: string;
  default_quality_profile_id: string;
  naming_format?: string;
  folder_format?: string;
  min_free_space_gb: number;
  tags: string[];
  created_at: string;
  updated_at: string;
}

export interface QualityProfile {
  id: string;
  name: string;
  cutoff: Quality;
  qualities: Quality[];
  upgrade_allowed: boolean;
  upgrade_until?: Quality;
  min_custom_format_score: number;
  upgrade_until_cf_score: number;
  managed_by_pulse?: boolean;
}

export interface Quality {
  name: string;
  resolution: string;
  source: string;
  codec: string;
  hdr: string;
}

export interface SeriesListResponse {
  series: Series[];
  total: number;
  page: number;
  per_page: number;
}

export interface IndexerConfig {
  id: string;
  name: string;
  kind: string; // "newznab" or "torznab"
  enabled: boolean;
  priority: number;
  settings: Record<string, unknown>; // { url: string, api_key: string, ... }
  created_at: string;
  updated_at: string;
  // Set once the indexer's listed seed counts have been compared with
  // what trackers report.
  seed_accuracy?: SeedAccuracy;
}

export interface SeedAccuracy {
  samples: number; // releases compared in the last 60 days
  ratio: number; // tracker-reported seeds per listed seed
  discounted: boolean; // unchecked counts are scaled down by ratio
}

export interface ReleaseResult {
  title: string;
  guid: string;
  indexer: string;
  indexer_id: string;
  download_url: string;
  info_url: string;
  size: number;
  protocol: string; // "usenet" or "torrent"
  seeds: number;
  peers: number;
  // True when seeds and peers are what trackers reported just now; the
  // indexer's own figure is then in advertised_seeds.
  seeds_verified?: boolean;
  // True when seeds is the indexer's figure scaled down by its record of
  // inflating seed counts; advertised_seeds holds what it listed.
  seeds_estimated?: boolean;
  advertised_seeds?: number;
  age_days: number;
  quality: {
    name: string;
    resolution: string;
    source: string;
    codec: string;
    hdr: string;
  };
  quality_score: number;
  // pack_type classifies the release by what it covers. Backend values:
  // "season" | "multi_episode" | "episode" | "" (unknown).
  pack_type?: "season" | "multi_episode" | "episode" | "";
  // episode_count is how many episodes the release covers. 0 for season
  // packs (count not derivable from title) and for unknown classifications.
  episode_count?: number;
  multi_indexer?: boolean;
  low_confidence?: boolean;
  // filter_reasons is populated by the backend when a release fails a
  // safety filter (below min_seeders, previously stalled, ...). The UI
  // renders such rows grayed at the bottom with an "override" button.
  filter_reasons?: string[];
  // Audio languages tagged in the title. Absent when untagged.
  languages?: string[];
  // already_grabbed_at, when set, means the user has previously grabbed
  // this exact release (by GUID match in grab_history). The UI badges
  // the row and asks for confirmation before re-grabbing.
  already_grabbed_at?: string;
  already_grabbed_id?: string;
  already_grabbed_status?: string;
}

// Per-indexer search breakdown: how many results each enabled indexer
// contributed, or why it failed. Lets the UI distinguish "nothing
// matched" from "half the indexers are broken".
interface IndexerSearchOutcome {
  indexer_id: string;
  indexer_name: string;
  results: number;
  error?: string;
  // The indexer's scrape is still running server-side (Cloudflare
  // solving) and will be cached — re-searching shortly returns its
  // results. Rendered as "still searching", never as a failure.
  pending?: boolean;
  // No answer yet — only while a search is still streaming.
  searching?: boolean;
}

export interface ReleaseSearchResponse {
  releases: ReleaseResult[];
  indexers?: IndexerSearchOutcome[];
  // False on the partial results sent while indexers are still answering.
  done?: boolean;
  // True once every indexer has answered, while the best-ranked releases'
  // seed counts are being checked with trackers.
  checking_seeds?: boolean;
}

// Download Clients

export interface DownloadClientConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  priority: number;
  settings: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface DownloadClientRequest {
  name: string;
  kind: string;
  enabled?: boolean;
  priority?: number;
  settings: Record<string, unknown>;
}

export interface TestResult {
  ok: boolean;
  message?: string;
}

// Notifications

// Media Servers

export interface MediaServerConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface MediaServerRequest {
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
}

// Blocklist

interface BlocklistEntry {
  id: string;
  series_id?: string;
  series_title?: string;
  episode_info?: string;
  release_guid: string;
  release_title: string;
  indexer_id?: string;
  protocol: string;
  size: number;
  added_at: string;
  notes?: string;
}

export interface BlocklistPage {
  items: BlocklistEntry[];
  total: number;
  page: number;
  per_page: number;
}

// Quality Definitions

export interface QualityDefinition {
  id: string;
  name: string;
  resolution: string;
  source: string;
  codec: string;
  hdr: string;
  min_size: number;
  max_size: number;
  preferred_size: number;
  sort_order: number;
}

export interface QualityDefinitionUpdate {
  id: string;
  min_size: number;
  max_size: number;
  preferred_size: number;
}

// Custom Formats

// Queue

export interface QueueItem {
  id: string; // grab history UUID
  series_id: string;
  episode_id?: string;
  // The season a pack covers; absent for single episodes.
  season_number?: number;
  release_title: string;
  protocol: string;
  size: number;
  downloaded_bytes: number;
  status: string; // "queued" | "downloading" | "completed" | "paused" | "failed" | "removed"
  client_item_id: string;
  download_client_id: string;
  grabbed_at: string;
  // Set once the download has been measured, for download clients that
  // report speed and swarm (Haul).
  health?: QueueHealth;
}

export interface QueueHealth {
  // True when the download would take many hours at its current speed.
  slow: boolean;
  reason?: string;
  download_rate: number; // bytes per second
  eta_seconds?: number; // absent when it isn't moving
  // False when no tracker answered, so tracker_seeders means nothing.
  tracker_known: boolean;
  tracker_seeders: number;
  connected_seeds: number;
  checked_at: string;
}

// Calendar

export interface CalendarEpisode {
  episode_id: string;
  series_id: string;
  series_title: string;
  series_poster_url?: string;
  season_number: number;
  episode_number: number;
  episode_title: string;
  air_date: string; // "2024-01-15"
  has_file: boolean;
  monitored: boolean;
}

// Wanted

// Matches wantedEpisodeBody in internal/api/v1/wanted.go.
export interface WantedEpisode {
  episode_id: string;
  series_id: string;
  series_title: string;
  season_number: number;
  episode_number: number;
  episode_title: string;
  air_date?: string;
  has_file: boolean;
  monitored: boolean;
  /**
   * Missing list only: set while the episode is held after its file was
   * removed on request. Search all missing skips it.
   */
  held_since?: string;
  /** Cutoff-unmet list only. */
  current_quality?: string;
  cutoff_quality?: string;
}

export interface WantedSearchResult {
  queued: number;
  message: string;
}

export interface WantedResponse {
  episodes: WantedEpisode[];
  total: number;
  page: number;
  per_page: number;
}

// Media Management

export interface MediaManagement {
  rename_episodes: boolean;
  standard_episode_format: string;
  daily_episode_format: string;
  anime_episode_format: string;
  series_folder_format: string;
  season_folder_format: string;
  colon_replacement: "delete" | "dash" | "space-dash" | "smart";
  import_extra_files: boolean;
  extra_file_extensions: string;
  unmonitor_deleted_episodes: boolean;
  /** Folder replaced and deleted episode files go to; "" deletes them permanently. */
  recycle_bin_path: string;
  /** Files older than this in the recycle bin are deleted; 0 = never. */
  recycle_bin_cleanup_days: number;
}

// Import Lists
export interface ImportListConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  search_on_add: boolean;
  monitor: boolean;
  monitor_type: string;
  quality_profile_id: string;
  library_id: string;
  created_at: string;
  updated_at: string;
}

export interface ImportListRequest {
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  search_on_add: boolean;
  monitor: boolean;
  monitor_type: string;
  quality_profile_id: string;
  library_id: string;
}

export interface ImportExclusion {
  id: string;
  tmdb_id: number;
  title: string;
  year: number;
  created_at: string;
}

export interface ImportListSyncResult {
  lists_processed: number;
  series_added: number;
  series_skipped: number;
  errors: string[];
}

// Sonarr Import
export interface SonarrPreviewResult {
  version: string;
  series_count: number;
  quality_profiles: { id: number; name: string }[];
  root_folders: { path: string; free_space_gb: number }[];
  indexers: { id: number; name: string; kind: string }[];
  download_clients: { id: number; name: string; kind: string }[];
}

export interface SonarrImportOptions {
  quality_profiles: boolean;
  libraries: boolean;
  indexers: boolean;
  download_clients: boolean;
  series: boolean;
}

export interface SonarrImportResult {
  quality_profiles: CategoryResult;
  libraries: CategoryResult;
  indexers: CategoryResult;
  download_clients: CategoryResult;
  series: CategoryResult;
  errors: string[];
}

export interface CategoryResult {
  imported: number;
  skipped: number;
  failed: number;
}

// Custom Format Scoring

interface ScoreDimension {
  name: string;
  score: number;
  max: number;
  matched: boolean;
  got: string;
  want: string;
}

export interface ScoreBreakdown {
  total: number;
  dimensions: ScoreDimension[];
}

// Filesystem Browsing

interface FsDirEntry {
  name: string;
  path: string;
}

export interface FsBrowseResult {
  path: string;
  parent: string | null;
  dirs: FsDirEntry[];
}

// Matches releaseProfileBody in internal/api/v1/release_profiles.go.
export interface ReleaseProfile {
  id: string;
  name: string;
  enabled: boolean;
  /** Must contain: a release must match at least one. */
  required: string[];
  /** Must not contain: a release must match none. */
  ignored: string[];
  /** "" = all indexers. */
  indexer_id: string;
  created_at: string;
  updated_at: string;
}

export interface ReleaseProfileRequest {
  name: string;
  enabled: boolean;
  required: string[];
  ignored: string[];
  indexer_id: string;
}

// Matches delayProfileBody in internal/api/v1/delay_profile.go.
export interface RemotePathMapping {
  id: string;
  /** "" = any download client. */
  download_client_id: string;
  remote_path: string;
  local_path: string;
}

export type RemotePathMappingRequest = Omit<RemotePathMapping, "id">;

export interface BackupInfo {
  name: string;
  kind: "scheduled" | "manual";
  size: number;
  created_at: string;
}

export interface BackupList {
  /** Newest first. */
  backups: BackupInfo[];
  folder: string;
}

export interface BackupSettings {
  /** 0 turns scheduled backups off. */
  interval_days: number;
  retention_days: number;
}

export interface HealthIssue {
  source: "library" | "download_client" | "indexer";
  level: "error" | "warning";
  message: string;
}

export interface HealthReport {
  /** Errors first. Empty when healthy. */
  issues: HealthIssue[];
  /** When clients and indexers were last tested (RFC3339); "" if never. */
  connectivity_checked_at: string;
}

export interface LanguagePreference {
  /** Wanted audio languages; empty means any language. */
  languages: string[];
  /** Languages that can be chosen (GET only). */
  available: string[];
}

export interface DelayProfile {
  usenet_enabled: boolean;
  torrent_enabled: boolean;
  preferred_protocol: "usenet" | "torrent";
  usenet_delay_minutes: number;
  torrent_delay_minutes: number;
  bypass_if_highest_quality: boolean;
}

// Matches pendingReleaseBody in internal/api/v1/delay_profile.go.
export interface PendingRelease {
  id: string;
  series_id: string;
  series_title: string;
  episode_id: string;
  season_number: number;
  episode_number: number;
  release_title: string;
  protocol: string;
  quality: string;
  eligible_at: string;
  added_at: string;
}
