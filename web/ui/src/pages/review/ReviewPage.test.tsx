import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import type { ReactNode } from "react";
import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import type { RemovalRequest, RemovedFile } from "@/api/removal-requests";
import ReviewIcon from "@/components/ReviewIcon";
import ReviewPage, { episodeLabel, reasonText } from "./ReviewPage";

const request: RemovalRequest = {
  id: "r1",
  path: "/data/tv/Show (2022)/Season 01/Show.S01E02.720p.mkv",
  size_bytes: 1_500_000_000,
  reason: "duplicate_title",
  keep_path: "/data/tv/Show (2022)/Season 01/Show - S01E02.mkv",
  also_paths: [],
  requested_by: "atlas",
  status: "pending",
  created_at: "2026-01-01T00:00:00Z",
  episode_file_id: "ef1",
  episode_id: "e2",
  series_id: "s1",
  series_title: "Show",
  season_number: 1,
  episode_number: 2,
  episode_title: "The Second",
  only_file: false,
};

const removedFile: RemovedFile = {
  id: "rf1",
  path: "/data/tv/Show (2022)/Season 01/Show.S01E02.720p.mkv",
  also_paths: [],
  size_bytes: 1_500_000_000,
  series_id: "s1",
  episode_id: "e2",
  series_title: "Show",
  season_number: 1,
  episode_number: 2,
  episode_title: "The Second",
  quality: { name: "WEBDL-720p" },
  bin_path: "/data/recycle/Show (2022)/Season 01/Show.S01E02.720p.mkv",
  removed_at: "2026-01-02T00:00:00Z",
  requested_by: "atlas",
  reason: "duplicate_title",
  state: "in_bin",
  release: { link: "recorded", title: "Show.S01E02.720p.WEB-DL-GRP", season_pack: false },
};

/**
 * serve answers the page's requests: the removal requests and removed
 * files given, and records each POST as "<action> <id>".
 */
function serve(requests: RemovalRequest[], removed: RemovedFile[] = []) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const json = (body: unknown, status = 200) =>
        new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
      if (init?.method === "POST") {
        const m = url.match(/\/(removal-requests|removed-files)\/([^/]+)\/([^/?]+)$/);
        if (m) calls.push(`${m[3]} ${m[2]}`);
        if (m?.[3] === "grab") {
          return json({ result: "grabbed", same_release: true, release_title: "Show.S01E02.720p.WEB-DL-GRP" });
        }
        if (m?.[1] === "removed-files") return json({ ...removed[0], state: "restoring" }, 202);
        return json({ ...requests[0], status: "removed" });
      }
      if (url.includes("/removed-files")) return json({ items: removed });
      if (url.includes("/removal-requests")) return json({ items: requests, pending: requests.length });
      return json({});
    }),
  );
  return calls;
}

function wrap(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ConfirmProvider>
        <MemoryRouter>{node}</MemoryRouter>
      </ConfirmProvider>
    </QueryClientProvider>,
  );
}

describe("ReviewPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows a marked file with why it was marked, its episode and the copy that is kept", async () => {
    serve([request]);
    wrap(<ReviewPage />);
    expect(await screen.findByText("Show.S01E02.720p.mkv")).toBeInTheDocument();
    expect(screen.getByText("Atlas found another copy of the same title.")).toBeInTheDocument();
    expect(screen.getByText("/data/tv/Show (2022)/Season 01/Show - S01E02.mkv")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Show S01E02 · The Second" })).toHaveAttribute(
      "href",
      "/series/s1/episodes/e2",
    );
    expect(screen.getByText("Waiting (1)")).toBeInTheDocument();
    expect(screen.getByText("Space is freed only when the recycle bin is emptied.")).toBeInTheDocument();
  });

  it("removes a file only after a confirmation", async () => {
    const calls = serve([request]);
    wrap(<ReviewPage />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Remove file" }));
    expect(calls).toEqual([]);
    const confirmButtons = await screen.findAllByRole("button", { name: "Remove file" });
    await user.click(confirmButtons[confirmButtons.length - 1]);
    await waitFor(() => expect(calls).toEqual(["remove r1"]));
  });

  it("keeps a file without asking twice", async () => {
    const calls = serve([request]);
    wrap(<ReviewPage />);
    await userEvent.click(await screen.findByRole("button", { name: "Keep file" }));
    await waitFor(() => expect(calls).toEqual(["dismiss r1"]));
  });

  it("warns before an episode loses its only file, and says why a removal was refused", async () => {
    serve([{ ...request, only_file: true, last_error: "the file has changed since it was marked" }]);
    wrap(<ReviewPage />);
    expect(await screen.findByText(/This is the only file of Show S01E02/)).toHaveTextContent(
      "Pilot will not fetch it again until you ask",
    );
    expect(screen.getByRole("alert")).toHaveTextContent("Not removed: the file has changed since it was marked");
  });

  it("lists the other names removed with a file, and warns of a name outside the library", async () => {
    serve([{ ...request, also_paths: ["/data/tv/Show dup/Show.S01E02.mkv"], link_count: 3, names_elsewhere: 1 }]);
    wrap(<ReviewPage />);
    expect(await screen.findByText("/data/tv/Show dup/Show.S01E02.mkv")).toBeInTheDocument();
    expect(
      screen.getByText(
        "This file has another name outside the library, usually the download still being seeded. Removing it here frees no space until that one is gone too.",
      ),
    ).toBeInTheDocument();
  });

  it("does not warn when every other name is removed with the file", async () => {
    serve([{ ...request, also_paths: ["/data/tv/b.mkv"], link_count: 2 }]);
    wrap(<ReviewPage />);
    expect(await screen.findByText("/data/tv/b.mkv")).toBeInTheDocument();
    expect(screen.queryByText(/another name outside the library/)).toBeNull();
  });

  it("shows a file being checked, with nothing to press", async () => {
    serve([{ ...request, status: "checking" }]);
    wrap(<ReviewPage />);
    expect(await screen.findByText(/Checking the file and moving it to the recycle bin/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Remove file" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Keep file" })).toBeDisabled();
  });

  it("lists removed files, and puts one back or downloads it again", async () => {
    const calls = serve([], [removedFile]);
    wrap(<ReviewPage />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Removed" }));
    expect(await screen.findByText("Downloaded as Show.S01E02.720p.WEB-DL-GRP")).toBeInTheDocument();
    expect(screen.getByText("/data/recycle/Show (2022)/Season 01/Show.S01E02.720p.mkv")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Restore" }));
    await user.click(screen.getByRole("button", { name: "Grab again" }));
    await waitFor(() => expect(calls).toEqual(["restore rf1", "grab rf1"]));
  });

  it("says a season pack is not grabbed again for one episode", async () => {
    serve([], [{ ...removedFile, release: { link: "guessed", title: "Show.S01.1080p.WEB", season_pack: true } }]);
    wrap(<ReviewPage />);
    await userEvent.click(await screen.findByRole("button", { name: "Removed" }));
    expect(await screen.findByText(/Probably downloaded as Show.S01.1080p.WEB/)).toHaveTextContent(
      "That was a season pack: Grab again searches for this episode alone",
    );
    expect(screen.getByRole("button", { name: "Grab again" })).toHaveAttribute(
      "title",
      "Search for this episode alone and download the best release",
    );
  });

  it("offers only a new download once a file has left the recycle bin", async () => {
    serve([], [{ ...removedFile, state: "gone" }]);
    wrap(<ReviewPage />);
    await userEvent.click(await screen.findByRole("button", { name: "Removed" }));
    expect(await screen.findByText(/No longer in the recycle bin/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Restore" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Grab again" })).toBeInTheDocument();
  });

  it("says so when nothing waits", async () => {
    serve([]);
    wrap(<ReviewPage />);
    expect(await screen.findByText(/Nothing is waiting/)).toBeInTheDocument();
  });
});

describe("reasonText and episodeLabel", () => {
  it("names the app and what it found", () => {
    expect(reasonText({ ...request, reason: "duplicate_identical" })).toMatch(/^Atlas found an identical copy/);
    expect(reasonText({ ...request, reason: "other", requested_by: undefined })).toBe(
      "Another app marked this file for removal.",
    );
  });
  it("names the episode", () => {
    expect(episodeLabel(request)).toBe("Show S01E02 · The Second");
    expect(episodeLabel({ series_title: "Show", season_number: 0, episode_number: 3 })).toBe("Show S00E03");
    expect(episodeLabel({})).toBe("its episode");
  });
});

describe("ReviewIcon", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("carries a dot only while something waits", async () => {
    serve([request]);
    const { unmount } = wrap(<ReviewIcon />);
    expect(await screen.findByTestId("review-waiting")).toBeInTheDocument();
    unmount();

    serve([]);
    wrap(<ReviewIcon />);
    await waitFor(() => expect(screen.queryByTestId("review-waiting")).not.toBeInTheDocument());
  });
});
