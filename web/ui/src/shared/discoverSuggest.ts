import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { apiFetch } from "./api";
import type { DiscoverPivot } from "./discoverState";

// What a Discover search finds besides titles, in Pilot and Prism: people,
// collections, keywords and studios, from the app's
// GET /api/v1/discover/suggest (pulse/pkg/tmdbsuggest).

/** A person, collection, keyword or studio a list of titles can be built from. */
export interface DiscoverRef {
  id: number;
  name: string;
  image_path?: string;
  /** What a person is known for ("Directing"). */
  detail?: string;
}

/** A kind the app has no list for is always empty. */
export interface DiscoverSuggestions {
  people: DiscoverRef[];
  collections: DiscoverRef[];
  keywords: DiscoverRef[];
  companies: DiscoverRef[];
}

/** The Discover address that lists the titles with a keyword, from a studio or in a collection. */
export function pivotLink(kind: DiscoverPivot["kind"], ref: DiscoverRef): string {
  const qs = new URLSearchParams({ [kind]: String(ref.id), pivot: ref.name });
  // A collection is its own list; the others narrow Popular.
  if (kind !== "collection") qs.set("category", "popular");
  return `/discover?${qs}`;
}

export function useDiscoverSuggest(query: string, enabled = true) {
  const q = query.trim();
  return useQuery({
    queryKey: ["discover", "suggest", q],
    queryFn: () => apiFetch<DiscoverSuggestions>(`/discover/suggest?q=${encodeURIComponent(q)}`),
    enabled: enabled && q.length > 0,
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
  });
}
