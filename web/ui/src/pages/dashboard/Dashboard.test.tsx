import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Dashboard from "./Dashboard";

const mk = (id: string, title: string, more: Record<string, unknown> = {}) => ({
  ...base(id, title),
  ...more,
});

const base = (id: string, title: string) => ({
  id,
  tmdb_id: 1,
  title,
  sort_title: title,
  year: 2020,
  overview: "",
  genres: [],
  status: "continuing",
  series_type: "standard",
  monitor_type: "all",
  monitored: true,
  library_id: "lib",
  quality_profile_id: "qp",
  added_at: "",
  updated_at: "",
  episode_count: 0,
  episode_file_count: 0,
});

type Call = { url: string; method?: string; body?: string };

const threeSeries = [mk("a", "Alpha"), mk("b", "Bravo"), mk("c", "Charlie")];

function renderPage(series: ReturnType<typeof mk>[] = threeSeries) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, method: init?.method, body: init?.body as string | undefined });
      if (url.includes("/series?page=")) {
        return new Response(JSON.stringify({ series, total: series.length, page: 1, per_page: 200 }), { status: 200 });
      }
      if (url.endsWith("/quality-profiles")) return new Response(JSON.stringify([{ id: "qp2", name: "UHD" }]), { status: 200 });
      if (url.endsWith("/libraries")) return new Response(JSON.stringify([]), { status: 200 });
      if (url.includes("/series/bulk")) return new Response(JSON.stringify({ count: 2 }), { status: 200 });
      if (url.includes("/stats/collection")) return new Response(JSON.stringify({ total_series: 3, with_file: 0, missing: 0 }), { status: 200 });
      if (url.includes("/stats/storage")) return new Response(JSON.stringify({ total_bytes: 0 }), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }),
  );
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <Dashboard />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return calls;
}

describe("Series page bulk editing", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("selects series and applies a change to exactly those", async () => {
    const calls = renderPage();
    const user = userEvent.setup();
    await screen.findAllByText("Alpha");
    expect(screen.queryByRole("toolbar", { name: "Selected series" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(screen.getByRole("checkbox", { name: "Select Alpha" }));
    await user.click(screen.getByRole("checkbox", { name: "Select Charlie" }));
    expect(screen.getByRole("toolbar", { name: "Selected series" })).toHaveTextContent("2 series");

    await user.click(screen.getByRole("button", { name: /Unmonitor/ }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const put = calls.find((c) => c.method === "PUT")!;
    expect(put.url).toMatch(/\/api\/v1\/series\/bulk$/);
    expect(JSON.parse(put.body!)).toEqual({ ids: ["a", "c"], monitored: false });

    await user.selectOptions(screen.getByLabelText("Set quality profile"), "qp2");
    await waitFor(() => expect(calls.filter((c) => c.method === "PUT")).toHaveLength(2));
    expect(JSON.parse(calls.filter((c) => c.method === "PUT")[1].body!)).toEqual({ ids: ["a", "c"], quality_profile_id: "qp2" });
  });

  it("deletes the selection, optionally with files, after confirming", async () => {
    const calls = renderPage();
    const user = userEvent.setup();
    await screen.findAllByText("Alpha");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(screen.getByRole("button", { name: "Select all" }));
    await user.click(screen.getByRole("button", { name: "Delete…" }));
    await user.click(screen.getByLabelText(/Also delete their episode files/));
    expect(calls.some((c) => c.url.includes("/bulk/delete"))).toBe(false);
    await user.click(screen.getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/series/bulk/delete"))).toBe(true));
    const del = calls.find((c) => c.url.endsWith("/series/bulk/delete"))!;
    expect(JSON.parse(del.body!)).toEqual({ ids: ["a", "b", "c"], delete_files: true });
  });
});

describe("Series page search and filters", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    // The sort order is kept in the browser; don't hand it to the next test.
    localStorage.clear();
  });

  // The titles on the page, in the order shown.
  const shown = () => screen.getAllByRole("img").map((img) => img.getAttribute("alt"));

  const library = [
    mk("a", "Amélie Street", { year: 2001, added_at: "2026-03-01T00:00:00Z", availability: "available", poster_url: "/a.jpg" }),
    mk("b", "The Bridge", { sort_title: "Bridge, The", year: 2011, added_at: "2026-01-01T00:00:00Z", availability: "wanted", alternate_titles: ["Bron"], poster_url: "/b.jpg" }),
    mk("c", "Cosmos", { year: 1980, added_at: "2026-02-01T00:00:00Z", availability: "wanted", monitored: false, poster_url: "/c.jpg" }),
  ];

  it("narrows the series to those whose title matches, whatever the case or accents", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    expect(screen.getByText("3 series")).toBeInTheDocument();

    await user.type(screen.getByRole("searchbox", { name: "Search by title" }), "amelie");
    expect(shown()).toEqual(["Amélie Street"]);
    expect(screen.getByText("1 of 3 series")).toBeInTheDocument();
  });

  it("finds a series by one of its other titles", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    await user.type(screen.getByRole("searchbox", { name: "Search by title" }), "bron");
    expect(shown()).toEqual(["The Bridge"]);
  });

  it("filters by monitored and by status", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");

    await user.selectOptions(screen.getByLabelText("Status"), "wanted");
    expect(shown()).toEqual(["The Bridge", "Cosmos"]);
    await user.selectOptions(screen.getByLabelText("Monitored"), "monitored");
    expect(shown()).toEqual(["The Bridge"]);
  });

  it("sorts by title, year or date added, either way round", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    expect(shown()).toEqual(["Amélie Street", "The Bridge", "Cosmos"]);

    await user.selectOptions(screen.getByLabelText("Sort by"), "year");
    expect(shown()).toEqual(["Cosmos", "Amélie Street", "The Bridge"]);
    // Date added starts with the newest, and the button says which way.
    await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");
    expect(shown()).toEqual(["Amélie Street", "Cosmos", "The Bridge"]);
    await user.click(screen.getByRole("button", { name: /Sort direction: Newest added first/ }));
    expect(shown()).toEqual(["The Bridge", "Cosmos", "Amélie Street"]);
    expect(screen.getByRole("button", { name: /Sort direction: Oldest added first/ })).toHaveTextContent("Oldest");
  });

  it("keeps the sort order across a reload", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");
    expect(shown()).toEqual(["Amélie Street", "Cosmos", "The Bridge"]);

    // A reload: the page is thrown away and built again from nothing.
    cleanup();
    renderPage(library);
    await screen.findByText("Cosmos");
    expect(screen.getByLabelText("Sort by")).toHaveValue("added_at");
    expect(shown()).toEqual(["Amélie Street", "Cosmos", "The Bridge"]);
  });

  it("says when nothing matches and clears the filters on request", async () => {
    renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    await user.type(screen.getByRole("searchbox", { name: "Search by title" }), "zzz");
    expect(screen.getByText("No series match the current filters.")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(shown()).toHaveLength(3);
  });

  it("selects only the series the filters show", async () => {
    const calls = renderPage(library);
    const user = userEvent.setup();
    await screen.findByText("Cosmos");
    await user.type(screen.getByRole("searchbox", { name: "Search by title" }), "cosmos");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(screen.getByRole("button", { name: "Select all" }));
    await user.click(screen.getByRole("button", { name: /Unmonitor/ }));

    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "PUT")!.body!)).toEqual({ ids: ["c"], monitored: false });
  });
});
