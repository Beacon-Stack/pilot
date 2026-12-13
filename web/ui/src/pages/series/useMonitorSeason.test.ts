import { describe, expect, it } from "vitest";
import type { Episode } from "@/types";
import { missingEpisodeCount } from "./useMonitorSeason";

function episode(over: Partial<Episode>): Episode {
  return {
    id: "e",
    series_id: "s",
    season_id: "se",
    season_number: 1,
    episode_number: 1,
    title: "",
    overview: "",
    monitored: true,
    has_file: false,
    ...over,
  };
}

describe("missingEpisodeCount", () => {
  it("counts aired episodes without a file", () => {
    const episodes = [
      episode({ air_date: "2026-11-01" }),
      episode({ air_date: "2026-12-04" }), // airs today
      episode({ air_date: "2026-11-08", has_file: true }),
      episode({ air_date: "2026-12-05" }), // not aired yet
      episode({}), // no air date announced
    ];
    expect(missingEpisodeCount(episodes, "2026-12-04")).toBe(2);
  });

  it("is zero for a season that is complete or has not started", () => {
    expect(missingEpisodeCount([episode({ air_date: "2020-01-01", has_file: true })], "2026-12-04")).toBe(0);
    expect(missingEpisodeCount([episode({ air_date: "2027-01-01" })], "2026-12-04")).toBe(0);
    expect(missingEpisodeCount([], "2026-12-04")).toBe(0);
  });
});

describe("missingEpisodeCount and held episodes", () => {
  it("leaves out an episode held after its file was removed", () => {
    const held = { ...episode({ air_date: "2020-01-01" }), held_since: "2026-12-01T00:00:00Z" };
    expect(missingEpisodeCount([held, episode({ air_date: "2020-01-02" })], "2026-12-04")).toBe(1);
  });
});
