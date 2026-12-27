import { AVAILABILITY, asAvailability, availabilityLabel, type Availability } from "@/lib/availability";
import { useMemo, useState } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useSeriesList } from "@/api/series";
import { useLibraries } from "@/api/libraries";
import {
  useCollectionStats,
  useStorageStats,
  useSeriesByQualityTier,
} from "@/api/stats";
import { Poster } from "@/components/Poster";
import { formatBytes } from "@/lib/utils";
import type { Series } from "@/types";
import SeriesBulkBar from "./SeriesBulkBar";
import {
  DEFAULT_LIBRARY_FILTERS,
  LibraryFilterBar,
  filterLibrary,
  hasLibraryFilters,
  type LibraryFilterState,
} from "@beacon-shared/LibraryFilters";

function SeriesCard({
  series,
  selecting = false,
  selected = false,
  onToggle,
}: {
  series: Series;
  selecting?: boolean;
  selected?: boolean;
  onToggle?: () => void;
}) {
  const navigate = useNavigate();
  // With a media server to check against, the count is episodes ready to
  // watch there; without one, episodes on disk.
  const state = asAvailability(series.availability);
  const ready = state ? (series.available_episode_count ?? 0) : series.episode_file_count;
  const hasAll = series.episode_count > 0 && ready >= series.episode_count;

  return (
    <div
      onClick={() => (selecting ? onToggle?.() : navigate(`/series/${series.id}`))}
      role={selecting ? "checkbox" : undefined}
      aria-checked={selecting ? selected : undefined}
      aria-label={selecting ? `Select ${series.title}` : undefined}
      style={{
        cursor: "pointer",
        display: "flex",
        flexDirection: "column",
        gap: 8,
        borderRadius: 8,
        outline: selected ? "2px solid var(--color-accent)" : "none",
        outlineOffset: 3,
      }}
    >
      <div style={{ position: "relative" }}>
        {selecting && (
          <input
            type="checkbox"
            readOnly
            tabIndex={-1}
            aria-hidden="true"
            checked={selected}
            style={{ position: "absolute", top: 8, right: 8, zIndex: 1, width: 16, height: 16, pointerEvents: "none" }}
          />
        )}
        <Poster
          src={series.poster_url}
          title={series.title}
          year={series.year}
          style={{
            transition: "opacity 150ms ease",
          }}
        />
        {/* Episode count badge */}
        {series.episode_count > 0 && (
          <div
            style={{
              position: "absolute",
              bottom: 8,
              right: 8,
              background: "rgba(0,0,0,0.75)",
              backdropFilter: "blur(4px)",
              borderRadius: 4,
              padding: "2px 6px",
              fontSize: 11,
              fontWeight: 600,
              color: hasAll ? "var(--color-success)" : "var(--color-text-secondary)",
              border: "1px solid rgba(255,255,255,0.1)",
            }}
            title={
              state
                ? `${ready} of ${series.episode_count} episodes on your media server; ${series.episode_file_count} downloaded`
                : `${ready} of ${series.episode_count} episodes downloaded`
            }
          >
            {ready}/{series.episode_count}
          </div>
        )}
        {/* Where the series stands */}
        {state && series.monitored && (
          <div
            title={AVAILABILITY[state].hint}
            style={{
              position: "absolute",
              top: 8,
              left: 8,
              background: "rgba(0,0,0,0.75)",
              backdropFilter: "blur(4px)",
              borderRadius: 4,
              padding: "2px 6px",
              fontSize: 10,
              fontWeight: 600,
              color: AVAILABILITY[state].color,
              border: "1px solid rgba(255,255,255,0.1)",
            }}
          >
            {availabilityLabel(state, series.download_progress)}
          </div>
        )}
        {/* Status indicator */}
        {!series.monitored && (
          <div
            style={{
              position: "absolute",
              top: 8,
              left: 8,
              background: "rgba(0,0,0,0.7)",
              borderRadius: 4,
              padding: "2px 6px",
              fontSize: 10,
              fontWeight: 500,
              color: "var(--color-text-muted)",
            }}
          >
            Unmonitored
          </div>
        )}
      </div>

      <div style={{ paddingBottom: 4 }}>
        <div
          style={{
            fontSize: 13,
            fontWeight: 500,
            color: "var(--color-text-primary)",
            overflow: "hidden",
            whiteSpace: "nowrap",
            textOverflow: "ellipsis",
            lineHeight: 1.3,
          }}
        >
          {series.title}
        </div>
        <div
          style={{
            fontSize: 12,
            color: "var(--color-text-muted)",
            marginTop: 2,
          }}
        >
          {series.year}
          {series.network && (
            <span style={{ marginLeft: 6, color: "var(--color-text-muted)" }}>
              · {series.network}
            </span>
          )}
        </div>
      </div>
    </div>
  );
}

function SkeletonCard() {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
      <div
        className="skeleton"
        style={{ aspectRatio: "2/3", width: "100%", borderRadius: 8 }}
      />
      <div className="skeleton" style={{ height: 14, width: "80%", borderRadius: 4 }} />
      <div className="skeleton" style={{ height: 12, width: "50%", borderRadius: 4 }} />
    </div>
  );
}

function StatCard({
  label,
  value,
  accent,
}: {
  label: string;
  value: string | number | undefined;
  accent?: string;
}) {
  return (
    <div
      style={{
        flex: 1,
        minWidth: 120,
        background: "var(--color-bg-surface)",
        border: "1px solid var(--color-border-subtle)",
        borderRadius: 8,
        padding: "14px 18px",
      }}
    >
      <div
        style={{
          fontSize: 22,
          fontWeight: 700,
          color: accent ?? "var(--color-text-primary)",
          lineHeight: 1,
          marginBottom: 5,
        }}
      >
        {value ?? (
          <span
            className="skeleton"
            style={{ display: "inline-block", width: 48, height: 22, borderRadius: 4, verticalAlign: "middle" }}
          />
        )}
      </div>
      <div style={{ fontSize: 11, color: "var(--color-text-muted)", fontWeight: 500, textTransform: "uppercase", letterSpacing: "0.06em" }}>
        {label}
      </div>
    </div>
  );
}

export default function Dashboard() {
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const { data, isLoading, isError } = useSeriesList();
  const { data: collStats } = useCollectionStats();
  const { data: storStats } = useStorageStats();
  const [selecting, setSelecting] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [filters, setFilters] = useState<LibraryFilterState>(DEFAULT_LIBRARY_FILTERS);
  const { data: libraries } = useLibraries();

  function toggle(id: string) {
    setSelected((cur) => {
      const next = new Set(cur);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }
  function stopSelecting() {
    setSelecting(false);
    setSelected(new Set());
  }

  const qualityResolution = searchParams.get("quality_resolution") ?? "";
  const qualitySource = searchParams.get("quality_source") ?? "";
  const hasQualityFilter = !!qualityResolution || !!qualitySource;
  const { data: filterIDs } = useSeriesByQualityTier(
    qualityResolution,
    qualitySource,
    hasQualityFilter,
  );

  // The statuses to offer: the ones some series is in, in the usual order.
  const statuses = useMemo(() => {
    const present = new Set((data?.series ?? []).map((s) => s.availability));
    return (Object.keys(AVAILABILITY) as Availability[])
      .filter((a) => present.has(a))
      .map((a) => ({ value: a, label: AVAILABILITY[a].label }));
  }, [data]);

  const visibleSeries = useMemo(() => {
    let all = data?.series ?? [];
    if (hasQualityFilter) {
      if (!filterIDs) return [];
      const allow = new Set(filterIDs);
      all = all.filter((s) => allow.has(s.id));
    }
    return filterLibrary(all, filters, {
      otherTitles: (s) => s.alternate_titles ?? [],
      status: (s) => s.availability,
      sortTitle: (s) => s.sort_title,
    });
  }, [data, hasQualityFilter, filterIDs, filters]);

  const hasFilters = hasQualityFilter || hasLibraryFilters(filters);

  function clearQualityFilter() {
    const next = new URLSearchParams(searchParams);
    next.delete("quality_resolution");
    next.delete("quality_source");
    setSearchParams(next);
  }

  function clearFilters() {
    // The sort order isn't a filter, so it stays as chosen.
    setFilters((f) => ({ ...DEFAULT_LIBRARY_FILTERS, sortField: f.sortField, sortDir: f.sortDir }));
    if (hasQualityFilter) clearQualityFilter();
  }

  return (
    <div style={{ padding: "24px 28px" }}>
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          marginBottom: 16,
        }}
      >
        <h1
          style={{
            margin: 0,
            fontSize: 20,
            fontWeight: 600,
            color: "var(--color-text-primary)",
            letterSpacing: "-0.01em",
          }}
        >
          Series
        </h1>
        <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
          {data && (
            <span style={{ fontSize: 13, color: "var(--color-text-muted)" }}>
              {hasFilters
                ? `${visibleSeries.length} of ${data.total} series`
                : `${data.total} series`}
            </span>
          )}
          {selecting && (
            <button
              onClick={() => setSelected(new Set(visibleSeries.map((s) => s.id)))}
              style={{ background: "transparent", border: "1px solid var(--color-border-default)", color: "var(--color-text-primary)", borderRadius: 6, padding: "6px 12px", fontSize: 13, cursor: "pointer" }}
            >
              Select all
            </button>
          )}
          <button
            onClick={() => (selecting ? stopSelecting() : setSelecting(true))}
            aria-pressed={selecting}
            style={{ background: "transparent", border: "1px solid var(--color-border-default)", color: "var(--color-text-primary)", borderRadius: 6, padding: "6px 12px", fontSize: 13, cursor: "pointer" }}
          >
            {selecting ? "Done" : "Select"}
          </button>
          <button
            onClick={() => navigate("/discover")}
            style={{
              background: "var(--color-accent)",
              color: "var(--color-accent-fg)",
              border: "none",
              borderRadius: 6,
              padding: "6px 14px",
              fontSize: 13,
              fontWeight: 500,
              cursor: "pointer",
            }}
          >
            + Add Series
          </button>
        </div>
      </div>

      {/* Active filter chip */}
      {hasQualityFilter && (
        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: 8,
            marginBottom: 16,
            fontSize: 12,
          }}
        >
          <span style={{ color: "var(--color-text-muted)" }}>Filtered by quality:</span>
          <span
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: 6,
              background: "color-mix(in srgb, var(--color-accent) 14%, transparent)",
              border: "1px solid color-mix(in srgb, var(--color-accent) 35%, transparent)",
              color: "var(--color-text-primary)",
              borderRadius: 999,
              padding: "3px 8px 3px 10px",
              fontWeight: 500,
            }}
          >
            {[qualityResolution, qualitySource].filter(Boolean).join(" ")}
            <button
              onClick={clearQualityFilter}
              aria-label="Clear quality filter"
              style={{
                background: "transparent",
                border: "none",
                color: "var(--color-text-muted)",
                cursor: "pointer",
                fontSize: 14,
                lineHeight: 1,
                padding: 0,
                marginLeft: 2,
              }}
            >
              ×
            </button>
          </span>
        </div>
      )}

      {/* Stats summary row */}
      <div style={{ display: "flex", gap: 12, marginBottom: 24, flexWrap: "wrap" }}>
        <StatCard label="Total Series" value={collStats?.total_series.toLocaleString()} />
        <StatCard label="Episodes on Disk" value={collStats?.with_file.toLocaleString()} />
        <StatCard
          label="Missing"
          value={collStats?.missing.toLocaleString()}
          accent={collStats && collStats.missing > 0 ? "var(--color-warning)" : undefined}
        />
        <StatCard label="Total Size" value={storStats ? formatBytes(storStats.total_bytes) : undefined} />
      </div>

      <LibraryFilterBar state={filters} onChange={setFilters} statuses={statuses} libraries={libraries} />

      {isError && (
        <div
          style={{
            padding: "20px",
            background: "color-mix(in srgb, var(--color-danger) 10%, transparent)",
            border: "1px solid color-mix(in srgb, var(--color-danger) 30%, transparent)",
            borderRadius: 8,
            color: "var(--color-danger)",
            fontSize: 14,
          }}
        >
          Failed to load series. Check that the backend is running.
        </div>
      )}

      {!isError && (
        <div
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fill, minmax(148px, 1fr))",
            gap: 16,
          }}
        >
          {isLoading
            ? Array.from({ length: 20 }).map((_, i) => <SkeletonCard key={i} />)
            : visibleSeries.map((s) => (
                <SeriesCard key={s.id} series={s} selecting={selecting} selected={selected.has(s.id)} onToggle={() => toggle(s.id)} />
              ))}
        </div>
      )}

      {selecting && <SeriesBulkBar ids={[...selected]} onClear={() => setSelected(new Set())} />}

      {!isLoading && !isError && visibleSeries.length === 0 && (
        <div
          style={{
            textAlign: "center",
            padding: "80px 24px",
            color: "var(--color-text-muted)",
          }}
        >
          {hasFilters ? (
            <>
              <p style={{ margin: 0, fontSize: 15, fontWeight: 500, color: "var(--color-text-secondary)" }}>
                No series match the current filters.
              </p>
              <button
                onClick={clearFilters}
                style={{
                  marginTop: 12,
                  background: "transparent",
                  border: "1px solid var(--color-border-default)",
                  color: "var(--color-text-primary)",
                  borderRadius: 6,
                  padding: "5px 12px",
                  fontSize: 13,
                  cursor: "pointer",
                }}
              >
                Clear filters
              </button>
            </>
          ) : (
            <>
              <div style={{ fontSize: 48, marginBottom: 16, opacity: 0.3 }}>📺</div>
              <p style={{ margin: 0, fontSize: 15, fontWeight: 500, color: "var(--color-text-secondary)" }}>
                No series yet
              </p>
              <p style={{ margin: "8px 0 0", fontSize: 13 }}>
                Add a series to get started.
              </p>
            </>
          )}
        </div>
      )}
    </div>
  );
}
