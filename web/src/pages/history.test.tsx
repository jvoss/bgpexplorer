import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Fleet, ListedRoute, VersionInfo, View } from "../lib/api";
import { as, fill, open, press } from "../test/page";
import { on, recording, sent } from "../test/server";
import { some } from "../test/some";

const one = some(recording<{ items: ListedRoute[] }>("GET /routes").items[0]);
const URL_ = "/history?family=ipv4-unicast&nlri=20.0.0.0/18";
const route = (more: Partial<ListedRoute> = {}): ListedRoute => ({
  ...one,
  router_name: "ber-pe1",
  peer_id: "p",
  as_path: "1 2",
  local_pref: 100,
  communities: ["1:2"],
  ...more,
});
const version = (minutes: number, kind: VersionInfo["kind"], more: Partial<VersionInfo> = {}): VersionInfo => ({
  id: String(1000 - minutes),
  time: new Date(Date.now() - minutes * 60_000).toISOString(),
  began: new Date(Date.now() - minutes * 60_000).toISOString(),
  kind,
  routers: 1,
  router_names: ["ber-pe1"],
  changes: 1,
  route: route(),
  ...more,
});
const story = () => [
  version(1, "back", {
    lasted_seconds: 240,
    route: route({ as_path: "1 3", local_pref: 200, communities: ["1:1"] }),
    before: route(),
  }),
  version(5, "withdrawn", { lasted_seconds: 420, route: route({ kind: "withdraw", as_path: "" }), before: route() }),
  version(12, "first"),
];
const asked = () => sent.filter((s) => s.path === "/routes/versions");
const entries = () => within(screen.getByRole("list", { name: "Changes" })).getAllByRole("article");

describe("the history of a route", () => {
  test("says field by field what changed", async () => {
    on("GET /routes/versions", { items: story() });
    await open(URL_);
    expect(Object.fromEntries(some(asked()[0]).query)).toMatchObject({ nlri: "20.0.0.0/18", family: "ipv4-unicast" });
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
    expect(within(some(first)).getByText("Nothing is known of before.")).toBeInTheDocument();
    expect(within(some(back)).getByRole("link", { name: "Open at this moment" })).toHaveAttribute(
      "href",
      expect.stringMatching(/^\/reach\?.*nlri=20\.0\.0\.0%2F18.*at=/),
    );
  });
  test("does not claim to know since when", async () => {
    on("GET /routes/versions", {
      items: [version(5, "withdrawn", { lasted_seconds: 420, lasted_longer: true, before: route() })],
    });
    await open(URL_);
    expect(within(some(entries()[0])).getByText(/after more than 7 min in place/)).toBeInTheDocument();
  });
  test("is narrowed by field, and asks for what was sent again", async () => {
    on("GET /routes/versions", (s: { query: URLSearchParams }) => ({
      items: s.query.get("again") === "true" ? [version(9, "again", { before: route() })] : story(),
    }));
    const { user, url } = await open(URL_);
    await press(user, /^AS path/);
    await waitFor(() => expect(url()).toContain("field=AS+path"));
    expect(entries()).toHaveLength(1);
    await press(user, /^All/);
    await waitFor(() => expect(url()).not.toContain("field="));
    await press(user, "Sent again");
    await waitFor(() => expect(entries()).toHaveLength(1));
    expect(within(some(entries()[0])).getByText(/nothing differs/)).toBeInTheDocument();
  });
  test("one change of thousands of routers is one entry", async () => {
    const names = Array.from({ length: 50 }, (_, i) => `r${i}`);
    on("GET /routes/versions", {
      items: [
        version(1, "changed", { routers: 3000, router_names: names, changes: 6000, before: route({ med: 7 }) }),
        version(2, "changed", { routers: 2, router_names: ["a", "b"], changes: 9, before: route() }),
      ],
    });
    await open(URL_);
    const [many, few] = entries();
    expect(within(some(many)).getByText("On 3,000 routers")).toBeInTheDocument();
    expect(within(some(many)).getByText(/r49 and 2,950 more/)).toBeInTheDocument();
    expect(within(some(few)).getByText("On a, b, 9 times")).toBeInTheDocument();
    expect(within(some(few)).getByText(/Only the order of its attributes differs/)).toBeInTheDocument();
  });
  test("of one router asks the server for it, and has all attributes", async () => {
    on("GET /routes/versions", { items: story() });
    // One name begins like the other, and nobody means the short one while typing the long one.
    on("GET /search/suggestions", {
      items: ["ber-pe", "ber-pe1"].map((name) => ({ kind: "router", term: `router:${name}`, name, hint: "" })),
    });
    const { user, url } = await open(URL_);
    await fill(user, "Router", "ber-pe1");
    expect(screen.getByLabelText("Router")).toHaveFocus();
    expect(screen.getByLabelText("Router")).toHaveValue("ber-pe1");
    expect(url()).not.toContain("router=");
    await user.click(await screen.findByRole("option", { name: "ber-pe1" }));
    await waitFor(() => expect(url()).toContain("router=ber-pe1"));
    await waitFor(() => expect(asked().at(-1)?.query.get("router")).toBe("ber-pe1"));
    expect(sent.findLast((s) => s.path === "/search/suggestions")?.query.get("q")).toMatch(/^router:/);
    const [back] = entries();
    expect(within(some(back)).getByRole("link", { name: "Open at this moment" })).toHaveAttribute(
      "href",
      expect.stringContaining("router=ber-pe1"),
    );
    await user.click(within(some(back)).getByText("Every attribute after this change"));
    expect(await within(some(back)).findByText("Next hop")).toBeInTheDocument();
    await user.click(screen.getByLabelText("Router"));
    await user.click(await screen.findByRole("option", { name: "All routers" }));
    await waitFor(() => expect(url()).not.toContain("router="));
  });
  test("says whose table changed", async () => {
    const given = { source: "bmp", rib: "adj-in-pre", peer_as: 174, peer_address: "10.0.0.9" } as const;
    on("GET /routes/versions", {
      items: [
        version(1, "withdrawn", { route: route({ ...given, kind: "withdraw" }) }),
        version(2, "first", { route: route({ source: "bmp", rib: "loc-rib" }) }),
      ],
    });
    await open(URL_);
    const [neighbor, own] = entries();
    expect(within(some(neighbor)).getByText(/What AS174 \(10\.0\.0\.9\) sent/)).toBeInTheDocument();
    expect(within(some(own)).getByText(/What the router selected for itself/)).toBeInTheDocument();
  });
  test("goes further back, and counts only once it has all", async () => {
    const page = Array.from({ length: 50 }, (_, i) =>
      version(i, "changed", { route: route({ med: i + 1 }), before: route({ med: i }) }),
    );
    on("GET /routes/versions", (s: { query: URLSearchParams }) => ({
      items: s.query.has("before") ? [version(700, "first")] : page,
    }));
    const { user } = await open(URL_);
    expect(screen.getByRole("button", { name: "MED" })).toBeInTheDocument();
    await press(user, "Show older changes");
    await waitFor(() => expect(asked().some((s) => s.query.get("before") === "951")).toBe(true));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Show older changes" })).toBeNull());
    expect(screen.getByRole("button", { name: "MED 50" })).toBeInTheDocument();
    const from = some(asked()[0]).query.get("from") ?? "";
    await press(user, "7 days");
    await waitFor(() => expect(Date.parse(asked().at(-1)?.query.get("from") ?? "")).toBeLessThan(Date.parse(from)));
  });
  test("has words for nothing, for no route, and for no access", async () => {
    on("GET /routes/versions", { items: [] });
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
