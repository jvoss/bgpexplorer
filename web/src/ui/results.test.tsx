import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Fleet, Found, Route } from "../lib/api";
import { media } from "../test/media";
import { as, closed, fill, open, press } from "../test/page";
import { last, on, recording, refuse, sent } from "../test/server";
import { some } from "../test/some";

type Summary = Fleet["routers"][number];
type PathUse = Fleet["paths"][number];

const WIDE = "(min-width: 1280px)";
const [one] = recording<{ items: Found[] }>("GET /routes/destinations").items;
const list = (...items: Partial<Found>[]) =>
  on("GET /routes/destinations", { items: items.map((d) => ({ ...some(one), ...d })) });
const three = () => list({ nlri: "20.1.0.0/16" }, { nlri: "20.2.0.0/16", rd: "65000:1" }, { nlri: "20.3.0.0/16" });
const rows = () =>
  within(screen.getByRole("region", { name: "Destinations" }))
    .getAllByRole("row")
    .slice(1);
const panel = () => screen.queryByRole("complementary", { name: "Chosen route" });
const minutes = (n: number) => new Date(Date.now() - n * 60_000 - 1_000).toISOString();

describe("filters", () => {
  test("choose the routing table with tabs", async () => {
    const { user, url } = await open("/search?q=AS174");
    const tabs = within(screen.getByRole("group", { name: "Routing tables" }));
    expect(tabs.getAllByRole("button").map((b) => b.textContent)).toEqual(["All tables", "Global", "VRFs"]);
    await press(user, "VRFs");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+table%3Avpn"));
    expect(screen.getByRole("button", { name: "VRFs" })).toHaveAttribute("aria-pressed", "true");
    await press(user, "All tables");
    await waitFor(() => expect(url()).toBe("/search?q=AS174"));
  });
  test("are chips that can be taken away", async () => {
    const { user, url } = await open('/search?q=AS174 vrf:"a b" table:global');
    expect(screen.queryByRole("button", { name: "Remove table global" })).toBeNull();
    await press(user, "Remove vrf a b");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+table%3Aglobal"));
    await press(user, "Remove AS174");
    await waitFor(() => expect(url()).toBe("/search?q=table%3Aglobal"));
  });
  test("are added with suggestions", async () => {
    on("GET /search/suggestions", (s: { query: URLSearchParams }) => ({
      items: (s.query.get("q") ?? "").startsWith("vrf:")
        ? [{ kind: "vrf", term: "vrf:RED", name: "RED", hint: "Acme" }]
        : [{ kind: "key", term: "vrf:", name: "vrf:", hint: "A VRF" }],
    }));
    const { user, url } = await open("/search?q=AS174");
    await press(user, "Add filter");
    const box = screen.getByRole("combobox", { name: "Filter" });
    expect(box).toHaveFocus();
    await user.click(await screen.findByRole("option", { name: /A VRF/ }));
    expect(box).toHaveValue("vrf:");
    await screen.findByRole("option", { name: /RED/ });
    await user.keyboard("{ArrowDown}{Enter}");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+vrf%3ARED"));
    expect(screen.queryByRole("combobox", { name: "Filter" })).toBeNull();
    await press(user, "Add filter");
    await user.keyboard("med:>10{Enter}");
    await waitFor(() => expect(url()).toContain("med%3A%3E10"));
    await press(user, "Add filter");
    await user.keyboard("{Enter}{Escape}");
    expect(screen.queryByRole("combobox", { name: "Filter" })).toBeNull();
  });
  test("leave names to the server for people with limited access", async () => {
    as("limited", { vrfs: ["RED"], search: true });
    on("GET /search/suggestions", {
      items: [{ kind: "key", term: "within:", name: "within:", hint: "Everything inside a prefix" }],
    });
    const { user } = await open("/search?q=vrf:RED");
    await press(user, "Add filter");
    expect(await screen.findByRole("option", { name: /within:/ })).toBeInTheDocument();
    expect(sent.some((s) => s.path === "/search/suggestions")).toBe(true);
    expect(screen.queryByRole("button", { name: "Every path" })).toBeNull();
    expect(screen.queryByRole("group", { name: "Routing tables" })).toBeNull();
  });
});

describe("the list", () => {
  test("has the columns that matter, and more can be hidden", async () => {
    const heads = () => screen.getAllByRole("columnheader").map((h) => h.textContent);
    const { user } = await open("/search?q=AS174");
    expect(heads()).toEqual(["Destination", "Routing table", "AS path", "Routers", "Changed"]);
    await press(user, "Columns");
    expect(screen.queryByRole("menuitemcheckbox", { name: "Destination" })).toBeNull();
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Routers" }));
    expect(heads()).not.toContain("Routers");
    await open("/search?q=AS174");
    expect(heads()).not.toContain("Routers");
    await press(user, "Columns");
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Routers" }));
    expect(heads()).toContain("Routers");
  });
  test("marks what changed just now", async () => {
    list({ nlri: "20.1.0.0/16", changed_at: minutes(9) }, { nlri: "20.2.0.0/16", changed_at: minutes(11) });
    await open("/search?q=AS174");
    expect(some(screen.getByText("9 min ago").closest(".recent")).querySelector("svg")).not.toBeNull();
    expect(screen.getByText("11 min ago").closest(".recent")).toBeNull();
  });
  test("folds a long path, and opens it in place", async () => {
    const long = Array.from({ length: 30 }, (_, i) => 65_000 + i);
    list({ nlri: "20.1.0.0/16", as_paths: [`${long.join(" ")} 65029 65029`], as_path_count: 4, used_paths: 0 });
    const { user } = await open("/search?q=AS174");
    const cell = within(some(some(rows()[0]).querySelector<HTMLElement>(".path-cell")));
    const shown = () => cell.getAllByRole("link").map((a) => a.textContent);
    expect(shown()).toEqual(["65000", "65001", "65028", "65029"]);
    expect(cell.getByText("×3")).toBeInTheDocument();
    expect(cell.getByText("and 3 more paths")).toBeInTheDocument();
    await user.click(cell.getByRole("button", { name: "Show 26 more networks" }));
    expect(shown()).toHaveLength(30);
    await user.click(cell.getByRole("button", { name: "Show less" }));
    expect(shown()).toHaveLength(4);
  });
  test("leaves a short path whole, and names an empty one", async () => {
    list({ nlri: "20.1.0.0/16", as_paths: ["1 2 3 4 5"], as_path_count: 1 }, { nlri: "20.2.0.0/16", as_paths: [""] });
    await open("/search?q=AS174");
    expect(screen.queryByRole("button", { name: /more networks/ })).toBeNull();
    expect(screen.getByText("Inside your AS")).toBeInTheDocument();
  });
});

describe("the panel of the chosen route", () => {
  test("opens beside the list and says what matters", async () => {
    media(WIDE);
    three();
    const fleet = recording<Fleet>("GET /routes/routers");
    on("GET /routes/routers", {
      ...fleet,
      vrfs: [{ id: 1, name: "ACME", customer: "Acme", target: "65000:100" }],
      vrf_count: 3,
    });
    const { user, url } = await open("/search?q=AS174&at=2026-12-26T01:00:00Z");
    expect(panel()).toBeNull();
    await user.click(within(some(rows()[1])).getByText("Global"));
    await waitFor(() => expect(url()).toContain("pick="));
    const text = await screen.findByText(fleet.answer.headline);
    const shown = within(some(panel()));
    expect(panel()).toContainElement(text);
    expect(sent.filter((s) => s.path === "/routes/routers")).toHaveLength(1);
    const asked =
      last("GET").path === "/routes/routers" ? last("GET") : some(sent.find((s) => s.path === "/routes/routers"));
    expect(Object.fromEntries(asked.query)).toEqual({
      family: "ipv4-unicast",
      nlri: "20.2.0.0/16",
      rd: "65000:1",
      at: "2026-12-26T01:00:00Z",
    });
    expect(shown.getByText("In VRF ACME")).toBeInTheDocument();
    expect(shown.getByText("65000:100")).toBeInTheDocument();
    expect(shown.getByText(/2 other VRFs import it too/)).toBeInTheDocument();
    expect(await shown.findByRole("region", { name: "Paths in use" })).toBeInTheDocument();
    expect(shown.getByRole("link", { name: "Open route" })).toHaveAttribute(
      "href",
      expect.stringContaining("nlri=20.2.0.0%2F16"),
    );
    expect(rows()[1]).toHaveAttribute("aria-current", "true");
    await press(user, "Close");
    await waitFor(() => expect(url()).not.toContain("pick="));
    expect(panel()).toBeNull();
  });
  test("follows the arrow keys, and Enter opens the route", async () => {
    media(WIDE);
    three();
    const { user, url } = await open("/search?q=AS174");
    screen.getByRole("region", { name: "Destinations" }).focus();
    await user.keyboard("{Enter}{ArrowDown}");
    await waitFor(() => expect(rows()[0]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{ArrowDown}{ArrowDown}");
    await waitFor(() => expect(rows()[2]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{ArrowDown}{ArrowUp}");
    await waitFor(() => expect(rows()[1]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(url()).toMatch(/^\/reach\?.*20\.2\.0\.0/));
  });
  test("works for one path, and says when the server does not answer", async () => {
    media(WIDE);
    on("GET /routes/routers", refuse(400, "Broken."));
    const { user } = await open("/search?q=AS174&by=path");
    const [first] = within(screen.getByRole("region", { name: "Routes" }))
      .getAllByRole("row")
      .slice(1);
    await user.click(some(some(first).querySelectorAll("td")[3]));
    expect(await within(some(panel())).findByText(/Broken/)).toBeInTheDocument();
    expect(within(some(panel())).getByText("Next hop")).toBeInTheDocument();
  });
  test("stays away for a row that is not on the page", async () => {
    media(WIDE);
    three();
    await open("/search?q=AS174&pick=ipv4-unicast||9.9.9.0/24");
    expect(rows()).toHaveLength(3);
    expect(panel()).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });
  test("lies over the page in a narrow window, and Back closes it", async () => {
    three();
    const { user, url, router } = await open("/search?q=AS174");
    await user.click(within(some(rows()[1])).getByText("Global"));
    const sheet = await screen.findByRole("dialog", { name: "20.2.0.0/16" });
    expect(await within(sheet).findByRole("link", { name: "Open route" })).toBeInTheDocument();
    router.history.back();
    await closed();
    await press(user, /routers/, 1);
    await screen.findByRole("dialog", { name: "20.2.0.0/16" });
    await press(user, "Close");
    await closed();
    expect(url()).not.toContain("pick=");
  });
  test("is there for guests too", async () => {
    media(WIDE);
    three();
    as("guest", { global: true, search: true });
    const { user } = await open("/search?q=AS174");
    await user.click(within(some(rows()[1])).getByText("Global"));
    expect(await screen.findByRole("link", { name: "Open route" })).toBeInTheDocument();
  });
});

describe("how the routers have the chosen route", () => {
  const recorded = recording<Fleet>("GET /routes/routers");
  const [path] = recorded.paths;
  const [router] = recorded.routers;
  const way = (as_path: string, more: Partial<Route> = {}): PathUse => ({
    routers: 0,
    exits: [],
    route: { ...some(path).route, as_path, communities: [], ...more },
  });
  const at = (name: string, path: number, exit: number, next_hop: string, more: Partial<Summary> = {}): Summary => ({
    ...some(router),
    router: name,
    path,
    exit,
    next_hop,
    paths: 1,
    ...more,
  });
  const exit = (router: string, neighbor_as: number) => ({
    kind: "neighbor" as const,
    router,
    neighbor_as,
    routers: 1,
  });
  const show = async (fleet: Partial<Fleet>, url = "/search?q=AS174") => {
    media(WIDE);
    three();
    on("GET /routes/routers", { ...recorded, ...fleet });
    const page = await open(url);
    await press(page.user, /routers/, 0);
    await within(some(panel())).findByRole("list", { name: "Paths" });
    return page;
  };
  const ways = () => within(some(panel())).getAllByRole("listitem", { name: /^Path / });

  test("is grouped by path, then by where traffic leaves", async () => {
    await show({
      exits: [exit("ams-edge1", 3356), exit("fra-edge1", 3356), { kind: "no-route", routers: 1 }],
      paths: [
        way("3356 15169", { local_pref: 200 }),
        way("174 15169", { local_pref: 100, originator_id: "10.0.0.7", next_hop: "10.0.0.8" }),
      ],
      routers: [
        at("pe1", 0, 0, "10.0.0.1"),
        at("pe2", 0, 0, "10.0.0.1", { paths: 2 }),
        at("pe3", 0, 1, "10.0.0.2"),
        at("pe4", 1, 1, "10.0.0.2"),
        at("pe5", -1, 2, "", { basis: "none", paths: 0 }),
      ],
    });
    expect(within(some(panel())).getByText("4 routers, 2 paths")).toBeInTheDocument();
    const [first, second] = ways();
    expect(first).toHaveTextContent("3 of 4 routers");
    expect(first).toHaveTextContent(
      /at ams-edge1.*Next hop 10\.0\.0\.1.*pe1.*pe2.*at fra-edge1.*Next hop 10\.0\.0\.2.*pe3/,
    );
    expect(first).toHaveTextContent("1 of them shares traffic over several paths");
    expect(second).toHaveTextContent("1 of 4 routers");
    expect(second).toHaveTextContent("Differs from the first in AS path and local preference");
    expect(within(some(panel())).getByText("1 router has no route")).toBeInTheDocument();
    expect(second).not.toHaveTextContent("riginator");
  });
  test("can be read for one router, and goes back to all", async () => {
    const { user } = await show({ paths: [way("1 2")], routers: [at("pe1", 0, 0, "10.0.0.1")] });
    expect(within(some(panel())).getByText("1 router, 1 path")).toBeInTheDocument();
    await press(user, "pe1");
    const one = await screen.findByRole("complementary", { name: "Router pe1" });
    expect(await within(one).findByText("Attributes")).toBeInTheDocument();
    const asked = some(sent.findLast((s) => s.path === "/routes/router"));
    expect(Object.fromEntries(asked.query)).toEqual({ family: "ipv4-unicast", nlri: "20.1.0.0/16", router: "pe1" });
    expect(screen.getByRole("button", { name: "All routers" })).toHaveFocus();
    await press(user, "All routers");
    expect(ways()).toHaveLength(1);
    await press(user, "pe1");
    await press(user, /routers/, 2);
    await waitFor(() => expect(ways()).toHaveLength(1));
  });
  test("stays short with many routers, and finds one of them", async () => {
    const { user } = await show({
      paths: [way("1 2"), way("1 3")],
      routers: [
        ...Array.from({ length: 300 }, (_, i) => at(`pe${i}`, 0, 0, `10.0.0.${i}`)),
        at("far-1", 1, 0, "10.9.9.9"),
      ],
    });
    const names = () => within(some(ways()[0])).getAllByRole("button", { name: /^pe/ });
    expect(names()).toHaveLength(6);
    expect(ways()[0]).toHaveTextContent("Next hop 10.0.0.0, 10.0.0.1, 10.0.0.2 and 297 more");
    await press(user, "Show 100 more");
    expect(names()).toHaveLength(106);
    await fill(user, "Find a router", "FAR");
    expect(ways()).toHaveLength(1);
    expect(screen.getByRole("button", { name: "far-1" })).toBeInTheDocument();
    await fill(user, "Find a router", "nowhere");
    expect(within(some(panel())).getByText("No router here has this in its name.")).toBeInTheDocument();
  });
  test("names every path of a router that shares traffic, and does not guess for one that only offers", async () => {
    await show({
      exits: [exit("ams-edge1", 3356)],
      paths: [way("1 9"), way("2 9")],
      routers: [
        at("pe1", 0, 0, "10.0.0.1", {
          paths: 3,
          also: [
            { path: 0, next_hop: "10.0.0.2" },
            { path: 1, next_hop: "10.0.0.3" },
          ],
        }),
        at("rr1", 0, 0, "10.0.0.1", { basis: "estimated", offers: 4 }),
      ],
    });
    const [first, second] = ways();
    expect(first).toHaveTextContent("2 of 2 routers");
    expect(first).toHaveTextContent("Next hop 10.0.0.1, 10.0.0.2");
    expect(first).toHaveTextContent("1 of them shares traffic over several paths");
    expect(first).toHaveTextContent(
      "1 of them offers several paths and does not say which it uses. This is the likely one.",
    );
    expect(second).toHaveTextContent("1 of 2 routers");
    expect(second).toHaveTextContent(/Shares traffic with another path.*Next hop 10\.0\.0\.3.*pe1/);
  });
  test("says where traffic ends when it does not leave", async () => {
    await show({
      exits: [
        { kind: "local", router: "pe1", routers: 1 },
        { kind: "unresolved", next_hop: "10.0.0.9", routers: 1 },
        { kind: "loop", router: "pe3", routers: 1 },
        { kind: "no-route", router: "pe4", routers: 1 },
        { kind: "unresolved", router: "pe5", routers: 1 },
      ],
      paths: [way("")],
      routers: [0, 1, 2, 3, 4].map((i) => at(`r${i}`, 0, i, "10.0.0.9")),
    });
    for (const t of [
      /^Ends at pe1/,
      /^Goes to 10\.0\.0\.9, which no peered router owns/,
      /^Last seen at pe5, which reports no next hop/,
      /^Loops back to pe3/,
      /^Stops at pe4, which has no route/,
    ])
      expect(within(some(panel())).getByText(t)).toBeInTheDocument();
  });
  test("is there on the page of a VRF too", async () => {
    const { url } = await show({}, "/vrfs/1");
    expect(url()).toMatch(/^\/vrfs\/1\?pick=/);
    expect(ways().length).toBeGreaterThan(1);
  });
  test("opens on the router that the search names", async () => {
    media(WIDE);
    list({ nlri: "20.1.0.0/16" });
    on("GET /routes/routers", { ...recorded, paths: [way("1 2")], routers: [at("pe1", 0, 0, "10.0.0.1")] });
    const { user } = await open("/search?q=router:PE1 AS174");
    await press(user, "PE1");
    expect(await screen.findByRole("complementary", { name: "Router pe1" })).toBeInTheDocument();
    await press(user, "All routers");
    expect(ways()).toHaveLength(1);
  });
  test("is counted in the list, unless nobody says what is in use", async () => {
    list({ nlri: "20.1.0.0/16", routers: 30, used_paths: 2 }, { nlri: "20.2.0.0/16", routers: 3, used_paths: 0 });
    await open("/search?q=AS174");
    expect(within(some(rows()[0])).getByRole("button", { name: "30 routers, 2 paths" })).toBeInTheDocument();
    expect(within(some(rows()[1])).getByRole("button", { name: "3 routers" })).toBeInTheDocument();
  });
});
