import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Fleet, ListedRoute, View } from "../lib/api";
import { as, fill, open, press } from "../test/page";
import { on, recording, sent } from "../test/server";
import { some } from "../test/some";

const one = some(recording<{ items: ListedRoute[] }>("GET /routes").items[0]);
const URL_ = "/history?family=ipv4-unicast&nlri=20.0.0.0/18";
const event = (minutes: number, more: Partial<ListedRoute>): ListedRoute => ({
  ...one,
  id: String(1000 - minutes),
  time: new Date(Date.now() - minutes * 60_000).toISOString(),
  router_name: "ber-pe1",
  peer_id: "p",
  ...more,
});
const story = () => [
  event(1, { as_path: "1 3", local_pref: 200, communities: ["1:1"] }),
  event(5, { kind: "withdraw", as_path: "" }),
  event(9, { as_path: "1 2", local_pref: 100, communities: ["1:2"] }),
  event(12, { as_path: "1 2", local_pref: 100, communities: ["1:2"] }),
];
const asked = () => sent.filter((s) => s.path === "/events");
const entries = () => within(screen.getByRole("list", { name: "Changes" })).getAllByRole("article");

describe("the history of a route", () => {
  test("says field by field what changed", async () => {
    on("GET /events", { items: story() });
    await open(URL_);
    expect(Object.fromEntries(some(asked()[0]).query)).toMatchObject({ nlri: "20.0.0.0/18", q: "family:ipv4-unicast" });
    const [back, away, first] = entries();
    expect(within(some(back)).getByText("Announced again")).toBeInTheDocument();
    expect(within(some(back)).getByText(/after 4 min without a route/)).toBeInTheDocument();
    const row = within(some(back)).getByRole("row", { name: /^Local preference/ });
    expect(within(row).getByText("100")).toBeInTheDocument();
    expect(within(row).getByText("200")).toBeInTheDocument();
    const communities = within(some(back)).getByRole("row", { name: /^Communities/ });
    expect(communities).toHaveTextContent(/1:2/);
    expect(within(communities).getByText("Removed")).toBeInTheDocument();
    expect(within(communities).getByText("Added")).toBeInTheDocument();
    expect(within(some(away)).getByText("Withdrawn")).toBeInTheDocument();
    expect(within(some(first)).getByText("Before this is not loaded.")).toBeInTheDocument();
    expect(screen.getByText(/Sent again once without a difference/)).toBeInTheDocument();
    expect(within(some(back)).getByRole("link", { name: "Open at this moment" })).toHaveAttribute(
      "href",
      expect.stringMatching(/^\/reach\?.*nlri=20\.0\.0\.0%2F18.*at=/),
    );
  });
  test("is narrowed by field, and shows what was sent again", async () => {
    on("GET /events", { items: story() });
    const { user, url } = await open(URL_);
    await press(user, /^AS path/);
    await waitFor(() => expect(url()).toContain("field=AS+path"));
    expect(entries()).toHaveLength(1);
    await press(user, /^All/);
    await waitFor(() => expect(url()).not.toContain("field="));
    await press(user, "Show them");
    await waitFor(() => expect(entries()).toHaveLength(1));
    expect(within(some(entries()[0])).getByText(/nothing differs/)).toBeInTheDocument();
  });
  test("of one router asks the server for it, and has all attributes", async () => {
    on("GET /events", { items: story() });
    const { user, url } = await open(URL_);
    await fill(user, "Router", "ber-pe1");
    await waitFor(() => expect(url()).toContain("router=ber-pe1"));
    await waitFor(() => expect(asked().at(-1)?.query.get("q")).toBe("family:ipv4-unicast router:ber-pe1"));
    const [back] = entries();
    expect(within(some(back)).getByRole("link", { name: "Open at this moment" })).toHaveAttribute(
      "href",
      expect.stringContaining("router=ber-pe1"),
    );
    await user.click(within(some(back)).getByText("Every attribute after this change"));
    expect(await within(some(back)).findByText("Next hop")).toBeInTheDocument();
    await user.clear(screen.getByLabelText("Router"));
    await waitFor(() => expect(url()).not.toContain("router="));
  });
  test("says whose table changed", async () => {
    const sent = { source: "bmp", rib: "adj-in-pre", peer_as: 174, peer_address: "10.0.0.9" } as const;
    on("GET /events", {
      items: [event(1, { ...sent, kind: "withdraw" }), event(2, { source: "bmp", rib: "loc-rib" })],
    });
    await open(URL_);
    const [neighbor, own] = entries();
    expect(within(some(neighbor)).getByText(/What AS174 \(10\.0\.0\.9\) sent/)).toBeInTheDocument();
    expect(within(some(own)).getByText(/What the router selected for itself/)).toBeInTheDocument();
  });
  test("goes further back", async () => {
    const page = Array.from({ length: 500 }, (_, i) => event(i, { med: i }));
    on("GET /events", (s: { query: URLSearchParams }) => ({
      items: s.query.has("before") ? [event(700, { med: 1 })] : page,
    }));
    const { user } = await open(URL_);
    await press(user, "Show older changes");
    await waitFor(() => expect(asked().some((s) => s.query.get("before") === "501")).toBe(true));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Show older changes" })).toBeNull());
    const from = some(asked()[0]).query.get("from") ?? "";
    await press(user, "7 days");
    await waitFor(() => expect(Date.parse(asked().at(-1)?.query.get("from") ?? "")).toBeLessThan(Date.parse(from)));
  });
  test("has words for nothing, for no route, and for no access", async () => {
    on("GET /events", { items: [] });
    await open(URL_);
    expect(screen.getByText("No change in this time")).toBeInTheDocument();
    await open("/history");
    expect(screen.getByText("Search for a route first")).toBeInTheDocument();
    as("limited", { vrfs: ["RED"], history: true });
    await open(URL_);
    expect(screen.getByText("Your access does not include this page")).toBeInTheDocument();
  });
});

describe("one router on the page of a route", () => {
  test("has a history, and in the past what differs now", async () => {
    const f = recording<Fleet>("GET /routes/routers");
    const name = some(f.routers[0]).router;
    const v = recording<View>("GET /routes/router");
    const r = some(v.selected[0]);
    on("GET /routes/router", (s: { query: URLSearchParams }) => ({
      ...v,
      router: name,
      selected: [{ ...r, local_pref: s.query.has("at") ? 100 : 200 }],
    }));
    await open(`/reach?address=20.0.0.1&router=${name}&at=2026-01-01T00:00:00Z`);
    const panel = within(screen.getByRole("complementary", { name: `Router ${name}` }));
    const since = within(await panel.findByRole("region", { name: "Since then on this router" }));
    expect(since.getByRole("row", { name: /^Local preference/ })).toHaveTextContent(/100.*200/);
    expect(panel.getByRole("link", { name: "History on this router" })).toHaveAttribute(
      "href",
      expect.stringMatching(new RegExp(`^/history\\?.*router=${name}`)),
    );
    expect(screen.getByRole("link", { name: "What changed" })).toHaveAttribute(
      "href",
      expect.stringMatching(/^\/history\?/),
    );
  });
});
