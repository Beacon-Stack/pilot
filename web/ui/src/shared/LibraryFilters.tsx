import type { CSSProperties, ReactNode } from "react";

// Searching, filtering and sorting the library page in Pilot and Prism:
// the bar of controls, what they are set to, and the rule that narrows
// the list. The app loads its whole library and holds the settings in
// state; nothing here asks the server.

export type MonitoredFilter = "all" | "monitored" | "unmonitored";
export type OnDiskFilter = "all" | "on_disk" | "missing";
export type LibrarySortField = "title" | "year" | "added_at";
export type LibrarySortDir = "asc" | "desc";

export interface LibraryFilterState {
  search: string;
  monitored: MonitoredFilter;
  status: string; // "all", or one of the values the app lists
  onDisk: OnDiskFilter;
  library: string; // a library id, or "" for every library
  sortField: LibrarySortField;
  sortDir: LibrarySortDir;
}

export const DEFAULT_LIBRARY_FILTERS: LibraryFilterState = {
  search: "",
  monitored: "all",
  status: "all",
  onDisk: "all",
  library: "",
  sortField: "title",
  sortDir: "asc",
};

// hasLibraryFilters says whether anything is narrowing the list. The sort
// order doesn't count: it hides nothing.
export function hasLibraryFilters(state: LibraryFilterState): boolean {
  return (
    !!state.search.trim() ||
    state.monitored !== "all" ||
    state.status !== "all" ||
    state.onDisk !== "all" ||
    !!state.library
  );
}

// What every library entry has, movie or series.
export interface LibraryEntry {
  title: string;
  year: number;
  added_at: string;
  monitored: boolean;
  library_id: string;
}

// How to read the parts of an entry that differ between the apps.
export interface LibraryReaders<T> {
  // Other names the search should match, such as the original title.
  otherTitles?: (entry: T) => (string | undefined)[];
  // The value the status filter compares against.
  status?: (entry: T) => string | undefined;
  // Whether the entry has files, for the on-disk filter.
  onDisk?: (entry: T) => boolean;
  // The title to sort by, when it isn't the one shown ("Office, The").
  sortTitle?: (entry: T) => string;
}

// fold lowers a name and drops its accents, so "amelie" finds "Amélie".
function fold(text: string): string {
  return text.normalize("NFD").replace(/[\u0300-\u036f]/g, "").toLowerCase();
}

// filterLibrary returns the entries the settings let through, in the
// chosen order. The list passed in is left as it was.
export function filterLibrary<T extends LibraryEntry>(
  entries: T[],
  state: LibraryFilterState,
  read: LibraryReaders<T> = {},
): T[] {
  const query = fold(state.search.trim());
  const result = entries.filter((entry) => {
    if (query) {
      const names = [entry.title, ...(read.otherTitles?.(entry) ?? [])];
      if (!names.some((name) => name && fold(name).includes(query))) return false;
    }
    if (state.monitored !== "all" && entry.monitored !== (state.monitored === "monitored")) return false;
    if (state.status !== "all" && read.status && read.status(entry) !== state.status) return false;
    if (state.onDisk !== "all" && read.onDisk && read.onDisk(entry) !== (state.onDisk === "on_disk")) return false;
    if (state.library && entry.library_id !== state.library) return false;
    return true;
  });

  const title = (entry: T) => read.sortTitle?.(entry) ?? entry.title;
  result.sort((a, b) => {
    let cmp = 0;
    if (state.sortField === "title") cmp = title(a).localeCompare(title(b));
    else if (state.sortField === "year") cmp = (a.year || 0) - (b.year || 0);
    else cmp = a.added_at.localeCompare(b.added_at);
    return state.sortDir === "asc" ? cmp : -cmp;
  });
  return result;
}

const control: CSSProperties = {
  background: "var(--color-bg-elevated)",
  border: "1px solid var(--color-border-default)",
  borderRadius: 6,
  padding: "7px 11px",
  fontSize: 13,
  color: "var(--color-text-primary)",
  outline: "none",
};

const select: CSSProperties = { ...control, cursor: "pointer" };

interface LibraryFilterBarProps {
  state: LibraryFilterState;
  onChange: (next: LibraryFilterState) => void;
  // The statuses to offer, in order. The select is left out when empty.
  statuses?: { value: string; label: string }[];
  // The select is shown only when there is more than one library.
  libraries?: { id: string; name: string }[];
  // Whether to offer the on-disk filter.
  onDisk?: boolean;
  // The app's own controls, placed after the sort order.
  children?: ReactNode;
}

export function LibraryFilterBar({ state, onChange, statuses = [], libraries = [], onDisk = false, children }: LibraryFilterBarProps) {
  const set = (change: Partial<LibraryFilterState>) => onChange({ ...state, ...change });
  const ascending = state.sortDir === "asc";

  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginBottom: 20, alignItems: "center" }}>
      <input
        type="search"
        placeholder="Search by title…"
        aria-label="Search by title"
        value={state.search}
        onChange={(e) => set({ search: e.currentTarget.value })}
        style={{ ...control, minWidth: 180 }}
        onFocus={(e) => { e.currentTarget.style.borderColor = "var(--color-accent)"; }}
        onBlur={(e) => { e.currentTarget.style.borderColor = "var(--color-border-default)"; }}
      />

      <select
        aria-label="Monitored"
        value={state.monitored}
        onChange={(e) => set({ monitored: e.currentTarget.value as MonitoredFilter })}
        style={select}
      >
        <option value="all">All monitored</option>
        <option value="monitored">Monitored</option>
        <option value="unmonitored">Unmonitored</option>
      </select>

      {statuses.length > 0 && (
        <select aria-label="Status" value={state.status} onChange={(e) => set({ status: e.currentTarget.value })} style={select}>
          <option value="all">All statuses</option>
          {statuses.map((s) => (
            <option key={s.value} value={s.value}>
              {s.label}
            </option>
          ))}
        </select>
      )}

      {onDisk && (
        <select
          aria-label="Files"
          value={state.onDisk}
          onChange={(e) => set({ onDisk: e.currentTarget.value as OnDiskFilter })}
          style={select}
        >
          <option value="all">All files</option>
          <option value="on_disk">On disk</option>
          <option value="missing">Missing</option>
        </select>
      )}

      {libraries.length > 1 && (
        <select aria-label="Library" value={state.library} onChange={(e) => set({ library: e.currentTarget.value })} style={select}>
          <option value="">All libraries</option>
          {libraries.map((lib) => (
            <option key={lib.id} value={lib.id}>
              {lib.name}
            </option>
          ))}
        </select>
      )}

      <select
        aria-label="Sort by"
        value={state.sortField}
        onChange={(e) => set({ sortField: e.currentTarget.value as LibrarySortField })}
        style={select}
      >
        <option value="title">Title</option>
        <option value="year">Year</option>
        <option value="added_at">Date Added</option>
      </select>

      <button
        onClick={() => set({ sortDir: ascending ? "desc" : "asc" })}
        title={ascending ? "Ascending — click to flip" : "Descending — click to flip"}
        style={{
          ...select,
          padding: "7px 10px",
          fontFamily: "var(--font-family-mono)",
          fontSize: 12,
          color: "var(--color-text-secondary)",
        }}
      >
        {ascending ? "A→Z" : "Z→A"}
      </button>

      {children}
    </div>
  );
}
