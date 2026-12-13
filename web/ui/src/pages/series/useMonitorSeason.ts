import { toast } from "sonner";
import { apiFetch } from "@/api/client";
import { useSearchMissing, useUpdateSeasonMonitored } from "@/api/series";
import type { Episode } from "@/types";

// missingEpisodeCount is how many of the episodes have aired by today
// (a YYYY-MM-DD date), have no file and are not held. A held episode's
// file was removed on request; Search missing leaves it alone.
export function missingEpisodeCount(episodes: Episode[], today: string): number {
  return episodes.filter((ep) => !ep.has_file && !ep.held_since && !!ep.air_date && ep.air_date <= today).length;
}

function localDate(now: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
}

// useMonitorSeason returns a function that switches a season's
// monitoring on or off.
//
// Monitoring a season only makes its episodes eligible for releases
// posted from then on, so episodes that have already aired would wait
// for a manual search. When a season of a monitored series is switched
// on and has such episodes, a toast offers to search for them.
export function useMonitorSeason(seriesId: string, seriesMonitored: boolean) {
  const update = useUpdateSeasonMonitored(seriesId);
  const searchMissing = useSearchMissing(seriesId);

  function search(seasonNumber: number) {
    searchMissing.mutate(seasonNumber, {
      onSuccess: (res) => toast.success(res.message),
      onError: (err) => toast.error((err as Error).message),
    });
  }

  async function offerSearch(seasonNumber: number) {
    let missing: number;
    try {
      const episodes = await apiFetch<Episode[]>(`/series/${seriesId}/seasons/${seasonNumber}/episodes`);
      missing = missingEpisodeCount(episodes, localDate(new Date()));
    } catch {
      return; // The season is monitored; the offer is only a convenience.
    }
    if (missing === 0) return;
    const name = seasonNumber === 0 ? "Specials" : `Season ${seasonNumber}`;
    toast(`${name} is monitored`, {
      description: `Search for ${missing} missing episode${missing === 1 ? "" : "s"} now?`,
      duration: 15000,
      action: { label: "Search", onClick: () => search(seasonNumber) },
    });
  }

  return (season: { id: string; season_number: number }, monitored: boolean) => {
    update.mutate(
      { seasonId: season.id, monitored },
      {
        onSuccess: () => {
          if (monitored && seriesMonitored) void offerSearch(season.season_number);
        },
        onError: (err) => toast.error((err as Error).message),
      },
    );
  };
}
