import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Queue from "./Queue";
import type { QueueItem } from "@/types";

const item: QueueItem = {
  id: "grab-1",
  series_id: "series-1",
  release_title: "Slow.Horses.S01E01.2160p.WEB-DL",
  protocol: "torrent",
  size: 8_000_000_000,
  downloaded_bytes: 1_000_000_000,
  status: "downloading",
  client_item_id: "abc",
  download_client_id: "haul",
  grabbed_at: "2026-12-02T10:00:00Z",
};

type Call = { url: string; method: string };

function renderQueue(items: QueueItem[]) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      calls.push({ url, method });
      if (method === "DELETE") return new Response(null, { status: 204 });
      const body = url.endsWith("/queue") ? items : [];
      return new Response(JSON.stringify(body), { status: 200 });
    }),
  );
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <Queue />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("Queue", () => {
  it("shows speed and connected seeders for a measured download", async () => {
    renderQueue([
      {
        ...item,
        health: {
          slow: false,
          download_rate: 5 * 1024 * 1024,
          eta_seconds: 3 * 3600,
          tracker_known: true,
          tracker_seeders: 40,
          connected_seeds: 25,
          checked_at: "2026-12-02T12:00:00Z",
        },
      },
    ]);
    expect(await screen.findByText(/about 3 hours left · connected to 25 of 40 seeders/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("warns about a slow download and offers to find a faster release", async () => {
    renderQueue([
      {
        ...item,
        health: {
          slow: true,
          reason: "About 21 hours left at this speed: connected to 3 of the 32 seeders trackers report.",
          download_rate: 600000,
          eta_seconds: 21 * 3600,
          tracker_known: true,
          tracker_seeders: 32,
          connected_seeds: 3,
          checked_at: "2026-12-02T12:00:00Z",
        },
      },
    ]);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Slow download. About 21 hours left at this speed: connected to 3 of the 32 seeders trackers report.");
    expect(screen.getByRole("button", { name: "Find a faster release" })).toBeInTheDocument();
  });

  // The API names the grab's UUID "id"; removing must send that.
  it("removes a download by its grab ID", async () => {
    const calls = renderQueue([item]);
    await userEvent.click(await screen.findByRole("button", { name: "Remove" }));
    await userEvent.click(screen.getByRole("button", { name: "Yes, Remove" }));
    await waitFor(() =>
      expect(calls.some((c) => c.method === "DELETE" && c.url.includes("/queue/grab-1?"))).toBe(true),
    );
  });
});
