import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";
import type { Fleet, ListedRoute, Route, Summary, VersionInfo, View } from "../../lib/api";
import { byLocation, byPath, guess, NOWHERE } from "../../lib/groups";
import { showBGP } from "../../lib/showbgp";
import { media } from "../../test/media";
import { as, closed, open, press } from "../../test/page";
import { last, on, recording, sent } from "../../test/server";
import { some } from "../../test/some";
import { rivals } from "../../ui/Versus";

const URL20 = "/reach?address=20.0.0.1";
const fleet = () => recording<Fleet>("GET /routes/routers");
const view = () => recording<View>("GET /routes/router");
const route = (more: Partial<Route> = {}): Route => ({ ...some(fleet().paths[0]).route, ...more });
const router = (name: string, location: string, path: number, more: Partial<Summary> = {}): Summary => ({
  ...some(fleet().routers[0]),
  router: name,
  location,
  path,
  exit: Math.max(0, path),
  up: true,
  paths: 1,
  prefix: "20.0.0.0/18",
  also: [],
  ...more,
});
const LONG = "174 3356 1299 6453 2914 7018 7018 7018 13335";
/** Berlin agrees with itself, Oslo does not, and Rome has one router. */
const places = (more: Partial<Fleet> = {}): Fleet => ({
  ...fleet(),
  exits: [
    { kind: "neighbor", router: "ber-1", neighbor_as: 174, next_hop: "10.0.0.1", routers: 3 },
    { kind: "neighbor", router: "osl-1", neighbor_as: 3356, next_hop: "10.0.0.2", routers: 2 },
  ],
  routers: [
    router("ber-1", "Berlin", 0),
    router("ber-2", "Berlin", 0),
    router("osl-1", "Oslo", 1),
    router("osl-2", "Oslo", 0),
    router("rom-1", "Rome", 1),
  ],
  paths: [
    { ...some(fleet().paths[0]), route: route({ as_path: "174 13335", communities: ["64500:100", "64500:1"] }) },
    { ...some(fleet().paths[0]), route: route({ as_path: LONG, local_pref: 200 }) },
  ],
  ...more,
});
const nowhere = (f: Fleet): Fleet => ({ ...f, routers: f.routers.map((r) => ({ ...r, location: "" })) });
const of = (name: string, more: Partial<Route> = {}): View => ({
  ...view(),
  router: name,
  selected: [{ ...some(view().selected[0]), communities: ["64500:100"], ...more }],
});
const pair = (reasons: string[], a: View, b: View) => ({
  same: false,
  headline: "They leave in two places.",
  reasons,
  routers: [a, b],
});
const list = (name: string) => screen.getByRole("region", { name });
const lines = (name: string) => within(list(name)).getAllByRole("row").slice(1);

describe("groups", () => {
  test("of locations put those first that somebody looks for", () => {
    const f = places();
    expect(byLocation(f).map((g) => g.name)).toEqual(["Oslo", "Berlin", "Rome"]);
    const broken = { ...f, routers: f.routers.map((r) => (r.router === "rom-1" ? { ...r, up: false } : r)) };
    expect(byLocation(broken)[0]?.name).toBe("Rome");
    const some_ = { ...f, routers: [...f.routers, router("x", "", 0, { up: false })] };
    expect(byLocation(some_).at(-1)?.name).toBe(NOWHERE);
  });
  test("of paths keep those without a route for the end", () => {
    const f = places();
    const gone = router("d", "", -1);
    const groups = byPath({ ...f, routers: [...f.routers, gone] });
    expect(groups.map((g) => g.routers.length)).toEqual([3, 2, 1]);
    expect(groups.at(-1)?.key).toBe("none");
  });
  test("of a path hold routers that use it besides another", () => {
    const f = places();
    const both = router("s", "", 0, { also: [{ path: 1, next_hop: "10.1.1.1" }] as never });
    const groups = byPath({ ...f, routers: [both] });
    expect(groups.map((g) => g.routers.length)).toEqual([1, 1]);
    expect(groups.map((g) => g.ways[0]?.path)).toEqual([0, 1]);
  });
  test("are guessed from names only where these tell something", () => {
    const f = nowhere(places());
    expect(guess(f)?.map((g) => g.name)).toEqual(["osl", "ber", "rom"]);
    const as_ = (names: string[]) => guess({ ...f, routers: names.map((n) => router(n, "", 0)) });
    expect(as_(["core-1", "core-2"])).toBeUndefined();
    expect(as_(["10.0.0.1", "10.0.0.2", "a-1", "b-1"])).toBeUndefined();
    expect(as_(["a-1", "b-1"])).toBeUndefined();
  });
});

describe("a router that shares traffic", () => {
  test("shows under each path what belongs to that path", async () => {
    const stderr = vi.spyOn(console, "error").mockImplementation(() => undefined);
    const f = places();
    some(f.paths[0]).route.communities = ["64500:9"];
    const share = { also: [{ path: 1, next_hop: "10.1.1.1" }], paths: 2 } as never;
    on("GET /routes/routers", { ...f, routers: [router("s-1", "Oslo", 0, share), router("s-2", "Oslo", 0, share)] });
    on("GET /routes/router", of("s-1"));
    const { user } = await open(`${URL20}&by=path&router=s-1`);
    const second = some(lines("Paths").find((l) => l.textContent.includes("Local pref 200")));
    expect(second).not.toHaveTextContent("64500:9");
    expect(second).toHaveTextContent("Shared with another path");
    expect(within(list("Paths")).getAllByRole("button", { name: "s-1" })).toHaveLength(2);
    expect(stderr.mock.calls.flat().join(" ")).not.toContain("same key");
    stderr.mockRestore();
    await user.click(some(within(second).getAllByRole("cell")[2]));
    const chosen = await screen.findByRole("complementary", { name: "Chosen path" });
    expect(within(chosen).getByText("200")).toBeInTheDocument();
  });
});

describe("the list by location", () => {
  const show = (path = URL20, f = places()) => {
    on("GET /routes/routers", f);
    on("GET /routes/router", (s: { query: URLSearchParams }) => of(s.query.get("router") ?? ""));
    on(
      "GET /routes/compare",
      pair(
        ["osl-1 has a higher local preference."],
        of("osl-1", { communities: ["64500:100", "64500:7"] }),
        of("osl-2"),
      ),
    );
    on("GET /communities", { items: [{ community: "64500:100", text: "Learned from transit" }] });
    return open(path);
  };
  test("says where routers differ, and why when it is chosen", async () => {
    const { user, url } = await show();
    expect(lines("Locations")[0]).toHaveTextContent(/^Oslo 2 routers\s*Routers differ/);
    // Until somebody chooses, the first is open.
    const oslo = within(screen.getByRole("complementary", { name: "Location Oslo" }));
    expect(await oslo.findByText("osl-1 has a higher local preference.")).toBeInTheDocument();
    const table = within(oslo.getByRole("table", { name: "Side by side" }));
    const row = some(table.getByRole("rowheader", { name: /^Communities/ }).closest("tr"));
    expect(row).toHaveClass("differs");
    expect(row).toHaveTextContent(/64500:7\s*, not on all/);
    expect(await within(row).findAllByText("Learned from transit")).toHaveLength(2);
    await user.click(oslo.getByLabelText("Only what differs"));
    expect(table.queryByRole("rowheader", { name: "Origin" })).toBeNull();
    // The whole row leads to the details, not only the name.
    await user.click(some(within(some(lines("Locations")[1])).getAllByRole("cell")[2]));
    await waitFor(() => expect(url()).toContain("pick=Berlin"));
    expect(await screen.findByRole("complementary", { name: "Location Berlin" })).toBeInTheDocument();
    // One router needs no comparison.
    await press(user, "Rome");
    await waitFor(() => expect(url()).toContain("router=rom-1"));
    expect(await screen.findByRole("complementary", { name: "Router rom-1" })).toBeInTheDocument();
  });
  test("unfolds to its routers, which have details of their own", async () => {
    const { user, url } = await show();
    expect(lines("Locations")).toHaveLength(3);
    await press(user, "Routers of Oslo");
    expect(lines("Locations")).toHaveLength(5);
    await user.click(within(list("Locations")).getByRole("button", { name: "osl-2" }));
    await waitFor(() => expect(url()).toContain("router=osl-2"));
    expect(await screen.findByRole("complementary", { name: "Router osl-2" })).toBeInTheDocument();
    await press(user, "Routers of Oslo");
  });
  test("starts with the place of the router that was asked for", async () => {
    await show(`${URL20}&router=rom-1`);
    expect(lines("Locations")[0]).toHaveTextContent(/^Rome/);
  });
  test("does not draw every router of a large place", async () => {
    const many = Array.from({ length: 200 }, (_, i) => router(`big-${i}`, "Oslo", i % 2));
    const { user } = await show(URL20, places({ routers: many }));
    await press(user, "Routers of Oslo");
    expect(lines("Locations")).toHaveLength(12);
    expect(list("Locations")).toHaveTextContent("and 190 more. The details list them all.");
    await user.type(screen.getByLabelText("Find a router"), "big-199{Enter}");
    expect(await screen.findByRole("complementary", { name: "Router big-199" })).toBeInTheDocument();
  });
  test("lies over the page in a narrow window", async () => {
    media("(max-width: 74.99rem)");
    const { user, url } = await show();
    expect(screen.queryByRole("dialog")).toBeNull();
    await press(user, "Berlin");
    expect(await screen.findByRole("dialog", { name: "20.0.0.1" })).toBeInTheDocument();
    await press(user, "Close");
    await closed();
    expect(url()).not.toContain("pick=");
  });
  test("without locations starts with paths, and groups by names only when asked", async () => {
    const { user } = await show(URL20, nowhere(places()));
    expect(list("Paths")).toBeInTheDocument();
    await press(user, "Locations");
    expect(screen.getByText(/No router has a location yet/)).toBeInTheDocument();
    expect(lines("Locations")).toHaveLength(1);
    await press(user, "Group them by that for now");
    expect(lines("Locations").map((l) => l.textContent.slice(0, 3))).toEqual(["osl", "ber", "rom"]);
  });
});

describe("the list by path", () => {
  test("asks for every community and network in one request, the way the server reads it", async () => {
    // Of a list that is not separated by commas, the server sees the first.
    const asked = (s: { query: URLSearchParams }, key: string) => (s.query.get(key) ?? "").split(",");
    on("GET /routes/routers", places());
    on("GET /communities", (s: { query: URLSearchParams }) => ({
      items: asked(s, "community").map((community) => ({ community, text: `Means ${community}` })),
    }));
    on("GET /as-names", (s: { query: URLSearchParams }) => ({
      items: asked(s, "asn").map((asn) => ({ asn: Number(asn), name: `Net ${asn}`, source: "own" })),
    }));
    await open(`${URL20}&by=path`);
    const rows = within(list("Paths"));
    expect(await rows.findAllByText("Means 64500:100")).not.toHaveLength(0);
    expect(rows.getAllByText("Means 64500:1")).not.toHaveLength(0);
    expect(rows.getAllByText(/^Net 174 \(AS174\)/)).not.toHaveLength(0);
    expect(rows.getAllByText(/^Net 3356 \(AS3356\)/)).not.toHaveLength(0);
  });
  test("shows communities by meaning, and a path with all its networks", async () => {
    on("GET /routes/routers", places());
    on("GET /communities", { items: [{ community: "64500:100", text: "Learned from transit" }] });
    const { user, url } = await open(`${URL20}&by=path`);
    expect(await within(list("Paths")).findAllByText(/Learned from transit/)).not.toHaveLength(0);
    expect(lines("Paths")[0]).toHaveTextContent("3 60%");
    await user.click(some(within(some(lines("Paths")[1])).getAllByRole("cell")[2]));
    await waitFor(() => expect(url()).toContain("pick="));
    const one = within(screen.getByRole("complementary", { name: "Chosen path" }));
    expect(one.getByText("2 of 5 routers")).toBeInTheDocument();
    await user.click(one.getByRole("button", { name: "osl-1" }));
    await waitFor(() => expect(url()).toContain("router=osl-1"));
  });
  test("says origins where every path starts inside", async () => {
    const f = places();
    const paths = f.paths.map((p) => ({ ...p, route: { ...p.route, as_path: "", as_path_asns: [] } }));
    // Routers share a path, but not the way over which each has learned it.
    const routers = f.routers.map((r) => (r.router === "ber-2" ? { ...r, clusters: ["10.9.9.9"] } : r));
    on("GET /routes/routers", { ...f, paths, routers });
    const { user } = await open(`${URL20}&by=path`);
    expect(screen.getByText(/so there is no AS path/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Origins" })).toBeInTheDocument();
    await press(user, "Routers");
    const heads = within(list("Routers"))
      .getAllByRole("columnheader")
      .map((h) => h.textContent);
    expect(heads).toEqual(expect.arrayContaining(["Announced by", "Learned through"]));
    expect(heads).not.toContain("AS path");
    const learned = lines("Routers").filter((l) => l.textContent.includes("Cluster 10.9.9.9"));
    expect(learned.map((l) => l.textContent.slice(0, 5))).toEqual(["ber-2"]);
  });
});

describe("seen from", () => {
  test("a location narrows the answer, its past and its stability", async () => {
    const points: Fleet["answer"]["points"] = [{ tone: "good", text: "Stable.", topic: "stability", brief: "Stable" }];
    on("GET /routes/routers", places({ answer: { headline: "Fine.", points } }));
    on("GET /search/suggestions", { items: [{ kind: "location", term: "location:Oslo", name: "Oslo", hint: "" }] });
    const { user, url } = await open(URL20);
    await user.type(screen.getByLabelText("Seen from"), "osl");
    await user.click(await screen.findByRole("option", { name: /^Oslo/ }));
    await waitFor(() => expect(url()).toContain("location=Oslo"));
    await waitFor(() =>
      expect(sent.findLast((s) => s.path === "/routes/history")?.query.get("q")).toBe("location:Oslo"),
    );
    expect(screen.getByRole("region", { name: "Stability in Oslo" })).toBeInTheDocument();
    await user.click(screen.getByLabelText("Seen from"));
    await user.click(await screen.findByRole("option", { name: "All routers" }));
    await waitFor(() => expect(url()).not.toContain("location="));
  });
  test("works by keyboard, also for people who may not ask for names", async () => {
    as("limited", { global: true, search: false });
    on("GET /routes/routers", places());
    const { user, url } = await open(URL20);
    const box = screen.getByLabelText("Seen from");
    await user.type(box, "zzz{Enter}");
    expect(screen.getByText("Nothing has this name")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(box).toHaveAttribute("aria-expanded", "false");
    await user.type(box, "osl-");
    await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
    await waitFor(() => expect(url()).toContain("router=osl-2"));
    expect(sent.some((s) => s.path === "/search/suggestions")).toBe(false);
  });
});

describe("one router", () => {
  test("is compared with its neighbors first", () => {
    const all = places().routers;
    expect(rivals(all, "osl-1", "").map((o) => o.name)).toEqual(["osl-2", "ber-1", "ber-2", "rom-1"]);
    expect(rivals(all, "osl-1", "")[0]?.hint).toBe("same location, other route");
    expect(rivals(all, "osl-1", "rom").map((o) => o.name)).toEqual(["rom-1"]);
  });
  test("offers a few of hundreds, and says that there are more", async () => {
    const many = Array.from({ length: 300 }, (_, i) => router(`r-${i}`, "", 0));
    on("GET /routes/routers", places({ routers: many }));
    on("GET /routes/router", of("r-0"));
    const { user } = await open(`${URL20}&router=r-0`);
    await user.click(some(within(screen.getByRole("group", { name: "Show as" })).getAllByRole("button")[2]));
    await user.click(screen.getByLabelText("Compare r-0 with"));
    expect(screen.getAllByRole("option")).toHaveLength(8);
    expect(within(screen.getByRole("listbox")).getByText(/More match/)).toBeInTheDocument();
  });
  test("is written the way routers print it", async () => {
    const v = of("osl-1", {
      nlri: "20.0.0.0/18",
      as_path: "174 13335",
      med: 5,
      local_pref: 100,
      originator_id: "10.1.1.1",
      cluster_list: ["10.2.2.2"],
    });
    const text = showBGP({ ...v, candidates: [] }, "2026-01-01T00:00:00Z");
    expect(text).toContain("BGP routing table entry for 20.0.0.0/18");
    expect(text).toContain("As of 2026-01-01 00:00:00 UTC");
    expect(text).toMatch(/\n {2}174 13335\n/);
    expect(text).toContain("metric 5, localpref 100, best");
    expect(text).toContain("Community: 64500:100");
    expect(text).toContain("Originator: 10.1.1.1, cluster list: 10.2.2.2");
    expect(showBGP({ ...v, selected: [], candidates: [], prefix: "" }, undefined)).toMatch(
      /this destination[^]*No route/,
    );
    const none = { ...v, selected: [], candidates: [] };
    delete none.prefix;
    expect(showBGP(none, undefined)).toMatch(/entry for this destination/);
    on("GET /routes/routers", places());
    on("GET /routes/router", v);
    const { user } = await open(`${URL20}&router=osl-1`);
    await press(user, "Text");
    expect(document.querySelector("pre")).toHaveTextContent("BGP routing table entry for 20.0.0.0/18");
    expect(screen.getByRole("button", { name: "Copy text" })).toBeInTheDocument();
  });
});

describe("a change", () => {
  const event = (more: Partial<ListedRoute> = {}): ListedRoute => ({
    ...some(recording<{ items: ListedRoute[] }>("GET /events").items[0]),
    kind: "announce",
    ...more,
  });
  const version = (e: ListedRoute, more: Partial<VersionInfo>): VersionInfo => ({
    ...some(recording<{ items: VersionInfo[] }>("GET /routes/versions").items[0]),
    route: e,
    ...more,
  });
  const show = async (e: ListedRoute, items: VersionInfo[]) => {
    on("GET /events", { items: [e] });
    on("GET /routes/versions", { items });
    on("GET /communities", { items: [{ community: "64500:100", text: "Learned from transit" }] });
    const { user } = await open("/changes");
    await user.click(some(within(list("Changes")).getAllByRole("cell")[1]));
    return within(await screen.findByRole("region", { name: "What changed" }));
  };
  test("shows what was before and after, with the meaning of communities", async () => {
    const e = event({ communities: ["64500:100"], med: 5 });
    const what = await show(e, [version(e, { kind: "changed", before: { ...e, communities: [], med: 9 } })]);
    const table = within(await what.findByRole("table"));
    expect(table.getByRole("row", { name: /^MED 9 5/ })).toBeInTheDocument();
    expect(await table.findByText("Learned from transit")).toBeInTheDocument();
    expect(last("GET")).toBeDefined();
    expect(sent.find((s) => s.path === "/routes/versions")?.query.get("router")).toBe(e.router_name);
  });
  test("shows what was withdrawn", async () => {
    const e = event({ kind: "withdraw", as_path: "" });
    const what = await show(e, [
      version(e, { kind: "withdrawn", lasted_seconds: 120, before: { ...e, next_hop: "10.8.8.8" } }),
    ]);
    expect(await what.findByText(/^Withdrawn after 2 min\. Until then it was:/)).toBeInTheDocument();
    expect(what.getByText("10.8.8.8")).toBeInTheDocument();
  });
  test("says so when nothing is known", async () => {
    const what = await show(event({ kind: "withdraw" }), []);
    expect(await what.findByText(/What it was before is not known/)).toBeInTheDocument();
    const again = await show(event(), []);
    expect(await again.findByText("It was sent again without a difference.")).toBeInTheDocument();
    const e = event();
    const first = await show(e, [version(e, { kind: "first" })]);
    expect(await first.findByText("Nothing is known of before.")).toBeInTheDocument();
  });
  test("between two times is compared on its router", async () => {
    const e = event();
    const at = "2026-01-01T00:00:00.000Z";
    on("GET /diff", {
      items: [
        {
          ...e,
          change: "changed",
          old_as_path: "1",
          new_as_path: "2",
          old_next_hop: "10.0.0.1",
          new_next_hop: "10.0.0.2",
        },
      ],
    });
    on("GET /routes/router", (s: { query: URLSearchParams }) => of(e.router_name, { med: s.query.has("at") ? 9 : 5 }));
    const { user } = await open(`/changes?from=${at}`);
    await user.click(some(within(list("Differences")).getAllByRole("cell")[1]));
    const what = within(await screen.findByRole("region", { name: "What changed" }));
    expect(await what.findByRole("row", { name: /^MED 9 5/ })).toBeInTheDocument();
    // The same at both times, then gone at one of them.
    on("GET /routes/router", of(e.router_name));
    const same = await open(`/changes?from=${at}`);
    await same.user.click(some(within(list("Differences")).getAllByRole("cell")[1]));
    expect(await screen.findByText(/has the same attributes at both times/)).toBeInTheDocument();
    on("GET /routes/router", (s: { query: URLSearchParams }) =>
      s.query.has("at") ? of(e.router_name) : { ...of(e.router_name), selected: [] },
    );
    const gone = await open(`/changes?from=${at}`);
    await gone.user.click(some(within(list("Differences")).getAllByRole("cell")[1]));
    expect(await screen.findByText("Removed. Until then:")).toBeInTheDocument();
  });
});
