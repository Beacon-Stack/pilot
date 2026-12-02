import { useState, useMemo, useEffect } from "react";
import { X, Loader2, ArrowUp, ArrowDown, RefreshCw } from "lucide-react";
import { toast } from "sonner";
import { useSearchReleases, useGrabRelease } from "@/api/releases";
import Modal from "@beacon-shared/Modal";
import { useConfirm } from "@/shared/ConfirmDialog";
import type { ReleaseResult } from "@/types";
import ReleaseRow from "./ReleaseRow";

type SortField = "seeds" | "size" | "quality";
type SortDir = "asc" | "desc";

type PackFilter = "season" | "episodes" | "all";

// Helpers

// shouldCloseOnGrab returns the user's preference for whether the modal
// should close after a successful grab. Persisted in localStorage so users
// can flip the default (stay-open) without a backend setting. Mirrors the
// same key Prism's modal reads.
function shouldCloseOnGrab(): boolean {
  if (typeof window === "undefined") return false;
  return window.localStorage.getItem("manualSearchModal.closeOnGrab") === "true";
}

// Filter pill

function FilterPill({
  active,
  onClick,
  label,
  count,
}: {
  active: boolean;
  onClick: () => void;
  label: string;
  count: number;
}) {
  return (
    <button
      onClick={onClick}
      style={{
        display: "inline-flex",
        alignItems: "center",
        gap: 6,
        padding: "5px 12px",
        borderRadius: 20,
        border: active
          ? "1px solid var(--color-accent)"
          : "1px solid var(--color-border-default)",
        background: active ? "var(--color-accent-muted)" : "transparent",
        color: active ? "var(--color-accent)" : "var(--color-text-secondary)",
        fontSize: 12,
        fontWeight: 500,
        cursor: "pointer",
        transition: "all 100ms ease",
      }}
    >
      {label}
      <span
        style={{
          fontSize: 10,
          fontWeight: 600,
          opacity: 0.7,
        }}
      >
        {count}
      </span>
    </button>
  );
}

// Pack type badge

interface ManualSearchModalProps {
  seriesId: string;
  // seasonNumber/episodeNumber are TMDB-relative — passed straight to
  // the backend's release-search endpoint.
  seasonNumber?: number;
  episodeNumber?: number;
  // episodeId is the episode UUID for the (season, episode) being
  // searched. Set when the modal is opened from a specific episode
  // row. Used at grab time so grab_history rows carry episode_id —
  // without it, downstream features (orphaned-grab badge,
  // per-episode history queries) miss the row.
  episodeId?: string;
  // displaySeasonNumber/displayEpisodeNumber override the modal title
  // labels for cour-shaped anime (cour 3 ep 1 reads "S03E01" even
  // though the API call uses TMDB-relative S01E48). Falls back to the
  // API values when omitted, which is correct for non-anime series.
  displaySeasonNumber?: number;
  displayEpisodeNumber?: number;
  // replacing marks a search opened to swap out a slow download: the
  // window says so, and onGrabbed (which removes the old download) runs
  // after a successful grab.
  replacing?: boolean;
  onGrabbed?: () => void;
  onClose: () => void;
}

export default function ManualSearchModal({
  seriesId,
  seasonNumber,
  episodeNumber,
  episodeId,
  displaySeasonNumber,
  displayEpisodeNumber,
  replacing,
  onGrabbed,
  onClose,
}: ManualSearchModalProps) {
  const { data, isLoading, isError, error, refetch, isFetching } = useSearchReleases(
    { seriesId, season: seasonNumber, episode: episodeNumber },
    true
  );
  const releases = data?.releases;
  const indexerOutcomes = data?.indexers ?? [];
  const failedIndexers = indexerOutcomes.filter((o) => o.error);
  const pendingIndexers = indexerOutcomes.filter((o) => o.pending && !o.error);
  // Results stream in as indexers answer; the last update has done=true.
  const streaming = isFetching && data !== undefined && !data.done;
  const waitingOn = streaming ? indexerOutcomes.filter((o) => o.searching) : [];
  const answered = indexerOutcomes.length - waitingOn.length;
  const nothingYet = isLoading || (streaming && (!releases || releases.length === 0));

  // While Cloudflare-walled indexers are still solving server-side,
  // silently re-search every 30s — their results land in Pulse's cache
  // and merge in. Capped so a genuinely stuck indexer doesn't poll
  // forever; previous results stay on screen during each refetch.
  const [pendingRetries, setPendingRetries] = useState(0);
  const maxPendingRetries = 5;
  useEffect(() => {
    if (pendingIndexers.length === 0 || pendingRetries >= maxPendingRetries || isFetching) return;
    const t = setTimeout(() => {
      setPendingRetries((n) => n + 1);
      refetch();
    }, 30_000);
    return () => clearTimeout(t);
  }, [pendingIndexers.length, pendingRetries, isFetching, refetch]);
  const grab = useGrabRelease(seriesId);
  const confirm = useConfirm();
  const [sort, setSort] = useState<{ field: SortField; dir: SortDir } | null>(null);

  // Pack-type filter. When the search is season-scoped, default to showing
  // only season packs — that's why the user clicked "Interactive Search" at
  // the season level. Episode-scoped searches default to all.
  const isSeasonScoped = seasonNumber !== undefined && episodeNumber === undefined;
  const [packFilter, setPackFilter] = useState<PackFilter>(isSeasonScoped ? "season" : "all");

  const sorted = useMemo(() => {
    if (!releases) return [];
    if (!sort) return releases;
    // Quality sorts on `quality_score` (the int Quality.Score() produces:
    // resolution*100 + source*10 + codec) and tiebreaks on seeds-desc so
    // two same-quality releases land in seed-rank order — same convention
    // as auto-search.
    return [...releases].sort((a, b) => {
      const sortKey = sort.field === "quality" ? "quality_score" : sort.field;
      const av = (a[sortKey] as number | undefined) ?? 0;
      const bv = (b[sortKey] as number | undefined) ?? 0;
      const primary = sort.dir === "desc" ? bv - av : av - bv;
      if (primary !== 0 || sort.field !== "quality") return primary;
      return (b.seeds ?? 0) - (a.seeds ?? 0);
    });
  }, [releases, sort]);

  // Apply the pack-type filter. "season" keeps only season packs;
  // "episodes" keeps single + multi-episode releases; "all" keeps everything.
  const packCounts = useMemo(() => {
    const c = { season: 0, episodes: 0, all: sorted.length };
    for (const r of sorted) {
      if (r.pack_type === "season") c.season++;
      else if (r.pack_type === "episode" || r.pack_type === "multi_episode") c.episodes++;
    }
    return c;
  }, [sorted]);

  const packFiltered = useMemo(() => {
    if (packFilter === "all") return sorted;
    if (packFilter === "season") return sorted.filter((r) => r.pack_type === "season");
    return sorted.filter((r) => r.pack_type === "episode" || r.pack_type === "multi_episode");
  }, [sorted, packFilter]);

  // Split into active (top of list) and filtered (grayed, shown below).
  // Keeping filtered results visible with an override button prevents
  // "content loss traps" when false-positive blocklists hide a release
  // forever — the user can always see what was filtered and why.
  const active = packFiltered.filter((r) => !r.filter_reasons?.length);
  const filtered = packFiltered.filter((r) => r.filter_reasons && r.filter_reasons.length > 0);

  function toggleSort(field: SortField) {
    setSort((prev) => {
      if (prev?.field !== field) return { field, dir: "desc" };
      if (prev.dir === "desc") return { field, dir: "asc" };
      return null; // third click resets
    });
  }

  async function handleGrab(release: ReleaseResult, override?: boolean) {
    // Already-grabbed guardrail: if grab_history has a row for this
    // release's GUID, prompt the user to confirm before re-grabbing.
    // The status determines the message: a previously-completed grab
    // implies "the file already exists, you probably want re-import";
    // a still-active grab implies "this is already in progress".
    if (release.already_grabbed_at) {
      const ageDays = Math.max(
        0,
        Math.floor((Date.now() - new Date(release.already_grabbed_at).getTime()) / 86400000),
      );
      const ageLabel = ageDays === 0 ? "today" : ageDays === 1 ? "1 day ago" : `${ageDays} days ago`;
      const status = release.already_grabbed_status || "unknown";
      const ok = await confirm({
        title: "Already grabbed",
        message: `You grabbed this exact release ${ageLabel} (status: ${status}). Grab it again?`,
        confirmLabel: "Grab again",
        danger: false,
      });
      if (!ok) return;
    }
    grab.mutate({
      guid: release.guid,
      title: release.title,
      indexer_id: release.indexer_id,
      protocol: release.protocol,
      download_url: release.download_url,
      size: release.size,
      quality: release.quality,
      episode_id: episodeId,
      season_number: seasonNumber,
      override,
      unchecked_seeds: release.seeds_verified
        ? undefined
        : release.seeds_estimated
          ? release.advertised_seeds
          : release.seeds,
    }, {
      onSuccess: () => {
        const isSeasonPack = episodeNumber === undefined;
        if (override) {
          toast.warning(
            `Overriding filter — sent ${release.title.slice(0, 40)}... to download client. If it stalls, it'll be re-blocklisted.`,
          );
        } else {
          toast.success(isSeasonPack ? "Season pack sent to download client" : "Release sent to download client");
        }
        if (onGrabbed) {
          onGrabbed();
          return;
        }
        if (shouldCloseOnGrab()) {
          onClose();
        }
      },
      onError: (err) => toast.error(err.message),
    });
  }

  // Title labels use display values when provided so cour-shaped
  // anime renders "S03E01" instead of the TMDB-relative S01E48 the
  // backend actually queries with.
  const titleSeason = displaySeasonNumber ?? seasonNumber;
  const titleEpisode = displayEpisodeNumber ?? episodeNumber;
  const title = titleEpisode !== undefined
    ? `Search — S${String(titleSeason).padStart(2, "0")}E${String(titleEpisode).padStart(2, "0")}`
    : titleSeason !== undefined
      ? `Search — Season ${titleSeason}`
      : "Search Releases";

  const liveCount = releases?.filter((r) => r.seeds > 0).length ?? 0;

  const sortIcon = (field: SortField) => {
    if (sort?.field !== field) return null;
    return sort.dir === "desc"
      ? <ArrowDown size={10} strokeWidth={2.5} />
      : <ArrowUp size={10} strokeWidth={2.5} />;
  };

  const thStyle: React.CSSProperties = {
    textAlign: "left",
    padding: "8px 12px",
    fontSize: 11,
    fontWeight: 600,
    letterSpacing: "0.06em",
    textTransform: "uppercase",
    color: "var(--color-text-muted)",
    borderBottom: "1px solid var(--color-border-subtle)",
    position: "sticky",
    top: 0,
    background: "var(--color-bg-surface)",
  };

  const sortableThStyle = (field: SortField): React.CSSProperties => ({
    ...thStyle,
    cursor: "pointer",
    userSelect: "none",
    color: sort?.field === field ? "var(--color-accent)" : "var(--color-text-muted)",
  });

  return (
    <Modal onClose={onClose} width={1040} maxHeight="calc(100vh - 64px)">
      {/* Header */}
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          padding: "18px 20px",
          borderBottom: "1px solid var(--color-border-subtle)",
          flexShrink: 0,
        }}
      >
        <div>
          <h2 style={{ margin: 0, fontSize: 16, fontWeight: 600, color: "var(--color-text-primary)" }}>
            {title}
          </h2>
          {!isLoading && releases && releases.length > 0 && (
            <div style={{ fontSize: 12, color: "var(--color-text-muted)", marginTop: 2 }}>
              {releases.length} results · {liveCount} with seeders
            </div>
          )}
        </div>
        <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
          <button
            onClick={() => refetch()}
            disabled={isFetching}
            title="Re-run search across all enabled indexers (bypasses cache)"
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: 6,
              padding: "6px 12px",
              border: "1px solid var(--color-border-default)",
              borderRadius: 6,
              background: "none",
              cursor: isFetching ? "default" : "pointer",
              fontSize: 12,
              fontWeight: 500,
              color: "var(--color-text-secondary)",
              opacity: isFetching ? 0.6 : 1,
            }}
          >
            <RefreshCw
              size={13}
              style={{ animation: isFetching ? "spin 1s linear infinite" : "none" }}
            />
            {isFetching ? "Searching…" : "Re-search"}
          </button>
          <button
            onClick={onClose}
            style={{
              background: "none",
              border: "none",
              cursor: "pointer",
              color: "var(--color-text-muted)",
              display: "flex",
              padding: 4,
            }}
          >
            <X size={18} />
          </button>
        </div>
      </div>

      {/* Pack-type filter pills */}
      {!isLoading && !isError && releases && releases.length > 0 && (
        <div
          style={{
            display: "flex",
            gap: 6,
            padding: "10px 16px",
            borderBottom: "1px solid var(--color-border-subtle)",
            flexShrink: 0,
            background: "var(--color-bg-surface)",
          }}
        >
          <FilterPill
            active={packFilter === "season"}
            onClick={() => setPackFilter("season")}
            label="Season Packs"
            count={packCounts.season}
          />
          <FilterPill
            active={packFilter === "episodes"}
            onClick={() => setPackFilter("episodes")}
            label="Episodes"
            count={packCounts.episodes}
          />
          <FilterPill
            active={packFilter === "all"}
            onClick={() => setPackFilter("all")}
            label="All"
            count={packCounts.all}
          />
        </div>
      )}

      {/* Body */}
      <div style={{ overflow: "auto", flex: 1 }}>
        {/* Loading */}
        {nothingYet && !isError && (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              justifyContent: "center",
              padding: "56px 24px",
              gap: 12,
              color: "var(--color-text-muted)",
              fontSize: 13,
            }}
          >
            <Loader2
              size={28}
              strokeWidth={1.5}
              style={{
                color: "var(--color-accent)",
                animation: "spin 1s linear infinite",
              }}
            />
            {indexerOutcomes.length > 0
              ? `Searching indexers… ${answered} of ${indexerOutcomes.length} answered`
              : "Searching indexers..."}
          </div>
        )}

        {/* Error */}
        {isError && (
          <div style={{ margin: 20 }}>
            <div
              style={{
                padding: 16,
                background: "color-mix(in srgb, var(--color-danger) 10%, transparent)",
                border: "1px solid color-mix(in srgb, var(--color-danger) 30%, transparent)",
                borderRadius: 8,
                color: "var(--color-danger)",
                fontSize: 13,
              }}
            >
              {(error as Error).message ?? "Search failed. Check that indexers are configured and reachable."}
            </div>
            <div style={{ display: "flex", justifyContent: "center", marginTop: 12 }}>
              <button
                onClick={() => refetch()}
                style={{
                  background: "var(--color-bg-elevated)",
                  border: "1px solid var(--color-border-default)",
                  borderRadius: 6,
                  padding: "6px 14px",
                  fontSize: 12,
                  fontWeight: 500,
                  color: "var(--color-text-secondary)",
                  cursor: "pointer",
                }}
              >
                Retry
              </button>
            </div>
          </div>
        )}

        {/* Still-searching notice — Cloudflare-walled indexers keep
            solving server-side; their results merge in automatically. */}
        {!isLoading && !isError && pendingIndexers.length > 0 && pendingRetries < maxPendingRetries && (
          <div
            style={{
              margin: "12px 20px 0",
              padding: "10px 14px",
              background: "color-mix(in srgb, var(--color-accent) 8%, transparent)",
              border: "1px solid color-mix(in srgb, var(--color-accent) 25%, transparent)",
              borderRadius: 8,
              fontSize: 12,
              color: "var(--color-text-secondary)",
              display: "flex",
              alignItems: "center",
              gap: 8,
            }}
          >
            <Loader2 size={13} style={{ color: "var(--color-accent)", animation: "spin 1s linear infinite", flexShrink: 0 }} />
            <span>
              Still searching {pendingIndexers.map((o) => o.indexer_name).join(", ")} — Cloudflare
              solving takes a minute or two; results appear here automatically.
            </span>
          </div>
        )}
        {!isLoading && !isError && pendingIndexers.length > 0 && pendingRetries >= maxPendingRetries && (
          <div
            style={{
              margin: "12px 20px 0",
              padding: "10px 14px",
              background: "color-mix(in srgb, var(--color-warning) 8%, transparent)",
              border: "1px solid color-mix(in srgb, var(--color-warning) 30%, transparent)",
              borderRadius: 8,
              fontSize: 12,
              color: "var(--color-warning)",
            }}
          >
            {pendingIndexers.map((o) => o.indexer_name).join(", ")} did not respond after several
            attempts — they may be down. Use Search Again to retry.
          </div>
        )}

        {replacing && (
          <div role="note" style={{ margin: "12px 20px 0", fontSize: 12, color: "var(--color-warning)" }}>
            Grabbing a release here replaces the current download and deletes what it has downloaded so far.
          </div>
        )}

        {!nothingYet && !isError && streaming && data?.checking_seeds && (
          <div role="status" style={{ margin: "12px 20px 0", fontSize: 12, color: "var(--color-text-muted)" }}>
            Checking seed counts with trackers…
          </div>
        )}

        {/* Results so far, with the indexers still being waited on. */}
        {!nothingYet && !isError && waitingOn.length > 0 && (
          <div
            style={{
              margin: "12px 20px 0",
              fontSize: 12,
              color: "var(--color-text-muted)",
              display: "flex",
              alignItems: "center",
              gap: 8,
            }}
          >
            <Loader2 size={13} style={{ color: "var(--color-accent)", animation: "spin 1s linear infinite", flexShrink: 0 }} />
            <span>
              Waiting on {waitingOn.map((o) => o.indexer_name).join(", ")}. More results are added as they arrive.
            </span>
          </div>
        )}

        {/* Per-indexer failures — shown whenever any indexer errored, so
            partial results never silently hide a broken fleet. */}
        {!isLoading && !isError && failedIndexers.length > 0 && (
          <div
            style={{
              margin: "12px 20px 0",
              padding: "10px 14px",
              background: "color-mix(in srgb, var(--color-warning) 8%, transparent)",
              border: "1px solid color-mix(in srgb, var(--color-warning) 30%, transparent)",
              borderRadius: 8,
              fontSize: 12,
              color: "var(--color-warning)",
            }}
          >
            <div style={{ fontWeight: 600, marginBottom: 4 }}>
              {failedIndexers.length} of {indexerOutcomes.length} indexer{indexerOutcomes.length === 1 ? "" : "s"} failed
            </div>
            {failedIndexers.map((o) => (
              <div key={o.indexer_id} style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                <span style={{ fontWeight: 500 }}>{o.indexer_name}</span>: {o.error}
              </div>
            ))}
          </div>
        )}

        {/* Empty */}
        {!isLoading && !streaming && !isError && releases && releases.length === 0 && (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              padding: "56px 24px",
              gap: 12,
              fontSize: 14,
              color: "var(--color-text-muted)",
            }}
          >
            <div>
              No releases found.
              {indexerOutcomes.length > 0 && failedIndexers.length === 0 && (
                <span> {indexerOutcomes.length} indexer{indexerOutcomes.length === 1 ? "" : "s"} searched successfully.</span>
              )}
            </div>
            <button
              onClick={() => refetch()}
              style={{
                background: "var(--color-bg-elevated)",
                border: "1px solid var(--color-border-default)",
                borderRadius: 6,
                padding: "6px 14px",
                fontSize: 12,
                fontWeight: 500,
                color: "var(--color-text-secondary)",
                cursor: "pointer",
              }}
            >
              Search Again
            </button>
          </div>
        )}

        {/* Empty filter */}
        {!isLoading && !streaming && !isError && releases && releases.length > 0 && packFiltered.length === 0 && (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              padding: "48px 24px",
              gap: 10,
              fontSize: 13,
              color: "var(--color-text-muted)",
            }}
          >
            <div>No {packFilter === "season" ? "season packs" : packFilter === "episodes" ? "episodes" : "results"} match this filter.</div>
            <button
              onClick={() => setPackFilter("all")}
              style={{
                background: "var(--color-bg-elevated)",
                border: "1px solid var(--color-border-default)",
                borderRadius: 6,
                padding: "6px 14px",
                fontSize: 12,
                fontWeight: 500,
                color: "var(--color-text-secondary)",
                cursor: "pointer",
              }}
            >
              Show all ({releases.length})
            </button>
          </div>
        )}

        {/* Results table */}
        {!isLoading && !isError && releases && releases.length > 0 && packFiltered.length > 0 && (
          <table
            style={{
              width: "100%",
              borderCollapse: "collapse",
              fontSize: 13,
            }}
          >
            <thead>
              <tr>
                <th style={thStyle}>Release</th>
                <th style={thStyle}>Type</th>
                <th style={sortableThStyle("size")} onClick={() => toggleSort("size")}>
                  <span style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>Size {sortIcon("size")}</span>
                </th>
                <th style={sortableThStyle("quality")} onClick={() => toggleSort("quality")}>
                  <span style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>Quality {sortIcon("quality")}</span>
                </th>
                <th style={sortableThStyle("seeds")} onClick={() => toggleSort("seeds")}>
                  <span style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>Seeds (indexer) {sortIcon("seeds")}</span>
                </th>
                <th style={thStyle}>Age</th>
                <th style={thStyle}></th>
              </tr>
            </thead>
            <tbody>
              {active.map((release) => (
                <ReleaseRow
                  key={release.guid}
                  release={release}
                  onGrab={handleGrab}
                  isGrabbing={grab.isPending}
                />
              ))}
              {filtered.length > 0 && (
                <tr>
                  <td
                    colSpan={7}
                    style={{
                      padding: "12px 16px 6px",
                      fontSize: 11,
                      fontWeight: 600,
                      letterSpacing: "0.06em",
                      textTransform: "uppercase",
                      color: "var(--color-text-muted)",
                      borderTop: "1px solid var(--color-border-subtle)",
                      background: "var(--color-bg-elevated)",
                    }}
                  >
                    Filtered ({filtered.length}) — below min_seeders, outside the quality profile, rejected by a release profile, or previously stalled. Click Override to grab anyway.
                  </td>
                </tr>
              )}
              {filtered.map((release) => (
                <ReleaseRow
                  key={release.guid}
                  release={release}
                  onGrab={handleGrab}
                  isGrabbing={grab.isPending}
                />
              ))}
            </tbody>
          </table>
        )}
      </div>
    </Modal>
  );
}
