import { describe, it, expect } from "vitest";
import { DEFAULT_LIBRARY_FILTERS, filterLibrary, type LibraryEntry } from "./LibraryFilters";

const entry = (title: string, year: number, added_at: string): LibraryEntry => ({
  title,
  year,
  added_at,
  monitored: true,
  library_id: "lib-1",
});

const titles = (entries: LibraryEntry[]) => entries.map((e) => e.title);

describe("filterLibrary sort order", () => {
  // Added in a different order from both title and year.
  const library = [
    entry("Alien", 1979, "2026-02-01T00:00:00Z"),
    entry("Brazil", 1985, "2026-03-01T00:00:00Z"),
    entry("Casablanca", 1942, "2026-01-01T00:00:00Z"),
  ];

  it("sorts by date added, either way round", () => {
    const newest = filterLibrary(library, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "desc" });
    expect(titles(newest)).toEqual(["Brazil", "Alien", "Casablanca"]);
    const oldest = filterLibrary(library, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "asc" });
    expect(titles(oldest)).toEqual(["Casablanca", "Alien", "Brazil"]);
  });

  it("compares dates as moments, not as text", () => {
    // Text order puts these wrong: "…00.5Z" sorts before "…00Z", and the
    // offset one reads as the latest though it is the earliest.
    const mixed = [
      entry("Whole second", 2000, "2026-01-01T10:00:00Z"),
      entry("Half second later", 2000, "2026-01-01T10:00:00.5Z"),
      entry("Earlier, with an offset", 2000, "2026-01-01T11:30:00+02:00"),
    ];
    const oldest = filterLibrary(mixed, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "asc" });
    expect(titles(oldest)).toEqual(["Earlier, with an offset", "Whole second", "Half second later"]);
  });

  it("orders entries added at the same moment by title, whichever way round", () => {
    const same = [
      entry("Zodiac", 2007, "2026-01-01T00:00:00Z"),
      entry("Arrival", 2016, "2026-01-01T00:00:00Z"),
      entry("Later", 2000, "2026-06-01T00:00:00Z"),
    ];
    const newest = filterLibrary(same, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "desc" });
    expect(titles(newest)).toEqual(["Later", "Arrival", "Zodiac"]);
    const oldest = filterLibrary(same, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "asc" });
    expect(titles(oldest)).toEqual(["Arrival", "Zodiac", "Later"]);
  });

  it("puts an entry with no added date last when newest is first", () => {
    const withBlank = [entry("Undated", 2000, ""), ...library];
    const newest = filterLibrary(withBlank, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "desc" });
    expect(titles(newest).at(-1)).toBe("Undated");
  });

  it("leaves the list it was given as it was", () => {
    const before = titles(library);
    filterLibrary(library, { ...DEFAULT_LIBRARY_FILTERS, sortField: "added_at", sortDir: "desc" });
    expect(titles(library)).toEqual(before);
  });
});
