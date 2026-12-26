import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Fleet, Place, Route, Summary, View } from "../lib/api";
import { exact } from "../lib/scope";
import { as, open } from "../test/page";
import { on, recording, refuse, sent } from "../test/server";
import { some } from "../test/some";
import { fitting } from "../ui/FleetMap";
import { moved } from "./reach/Since";

const fleet = () => recording<Fleet>("GET /routes/routers");
const THEN = "2026-01-01T00:00:00Z";
const to = (router: string, routers = 1): Place => ({ kind: "local", router, routers });
const gone: Place = { kind: "no-route", routers: 1 };
/** Seven routers, each with the exit of its number. */
const seven = (exits: Place[], ...each: number[]): Fleet => ({
  ...fleet(),
  exits,
  routers: each.map((exit, i): Summary => ({ ...some(fleet().routers[0]), router: `r${i}`, exit })),
});

describe("what moved since then", () => {
  const then = seven([to("lon-pe1")], 0, 0, 0, 0, 0, 0, 0);
  test.each<[string, Fleet, string]>([
    [
      "one way",
      seven([to("fra-pe1"), to("lon-pe1")], 0, 0, 0, 0, 0, 1, 1),
      "5 of 7 routers moved from lon-pe1 to fra-pe1.",
    ],
    ["several ways", seven([to("fra-pe1"), to("ber-pe1")], 0, 0, 0, 0, 1), "7 of 7 routers use another exit now."],
    ["not at all", then, "Every router uses the same exit now."],
    ["away", seven([gone, to("lon-pe1")], 0, 0, 1, 1, 1, 1, 1), "2 of 7 routers have no route now."],
  ])("%s", (_, now, text) => expect(moved(then, now).text).toBe(text));
  test("says it for each router", () => {
    const { exits } = moved(then, seven([to("fra-pe1"), gone, to("lon-pe1")], 0, 1, 2));
    expect([exits.get("r0"), exits.get("r1"), exits.get("r2"), exits.get("r3")]).toEqual([
      "fra-pe1",
      "No route",
      undefined,
      "No route",
    ]);
  });
  test("where no router had a route", () => {
    expect(moved(seven([]), seven([to("a"), gone], 0, 0, 1)).text).toBe("2 of 3 routers have a route now.");
    expect(moved(seven([]), seven([])).text).toBe("Still no router has a route.");
  });
  test("coming back", () => {
    expect(moved(seven([gone], 0, 0), seven([to("a")], 0, 0)).text).toBe("2 of 2 routers have a route again.");
  });
});

test("one route is written as a search", () => {
  expect(exact({ family: "vpnv4", nlri: "10.0.0.0/24", rd: "1:1" })).toBe("family:vpnv4 rd:1:1 prefix:10.0.0.0/24");
  expect(exact({ family: "ipv4-unicast", nlri: "20.0.0.0/18" })).toBe("family:ipv4-unicast prefix:20.0.0.0/18");
  expect(exact({ family: "l2vpn-evpn", nlri: "[5]:[0]:[24]:[10.0.0.0]", rd: "1:1" })).toBe(
    "family:l2vpn-evpn rd:1:1 type:5 prefix:10.0.0.0/24",
  );
  expect(exact({ family: "l2vpn-evpn", nlri: "[3]:x", rd: "1:1" })).toBeUndefined();
});

describe("the page of a route", () => {
  const vpn = "/reach?family=vpnv4&nlri=10.0.0.0/24&rd=65000:1";
  const members = (n: number, customer?: string): Partial<Fleet> => ({
    vrfs: ["ACME", "SHARED", "THIRD"]
      .slice(0, n)
      .map((name, id) => ({ id, name, target: "65000:100", ...(customer !== undefined && { customer }) })),
    vrf_count: n === 3 ? 9 : n,
  });
  const strip = () => within(screen.getByRole("region", { name: "Routing table" }));

  test("answers first and explains after", async () => {
    const points: Fleet["answer"]["points"] = [
      { tone: "good", text: "Stable: no change.", topic: "stability", brief: "Stable" },
      { tone: "info", text: "Announced by AS1.", topic: "origin", brief: "AS1", detail: "RPKI valid" },
      { tone: "info", text: "Something else." },
    ];
    on("GET /routes/routers", { ...fleet(), ...members(1), answer: { headline: "Fine.", points } });
    await open(vpn);
    const names = [...document.querySelectorAll("main section[aria-label], main h2, main aside[aria-label]")].map(
      (x) => x.getAttribute("aria-label") ?? x.textContent,
    );
    const places = [
      "History",
      "In words",
      "Stability",
      "Origin",
      "Routing table",
      /routers have it$/,
      /^Location /,
      "Also worth knowing",
    ].map((n) => names.findIndex((x) => (typeof n === "string" ? x === n : n.test(x))));
    expect(places).not.toContain(-1);
    expect(places).toEqual(places.toSorted((a, b) => a - b));
  });
  test("says in which VRF it is, and why", async () => {
    on("GET /routes/routers", { ...fleet(), ...members(3, "Acme Corp") });
    await open(vpn);
    expect(strip().getByRole("link", { name: "ACME" })).toBeInTheDocument();
    for (const t of ["Customer Acme Corp", "65000:100", "65000:1", "Because it imports", "Also imported by"])
      expect(strip().getByText(t)).toBeInTheDocument();
    expect(strip().getByRole("link", { name: "SHARED" })).toBeInTheDocument();
    expect(strip().getByText("and 6 more")).toBeInTheDocument();
    expect(strip().queryByText(/VRFs of today/)).toBeNull();
    expect(screen.getByRole("link", { name: "Watch changes" })).toHaveAttribute(
      "href",
      expect.stringContaining("rd%3A65000%3A1"),
    );
  });
  test("keeps the VRF that was asked for in front", async () => {
    on("GET /routes/routers", { ...fleet(), ...members(2) });
    await open("/reach?address=10.0.0.1&vrf=SHARED");
    expect(within(some(document.querySelector<HTMLElement>(".head"))).getByText("SHARED")).toBeInTheDocument();
    expect(strip().getByRole("link", { name: "ACME" })).toBeInTheDocument();
    expect(strip().getByText("Also imported by")).toBeInTheDocument();
  });
  test("has no customer for guests, and says when no VRF is known", async () => {
    as("guest", { global: true, vrfs: ["ACME"], search: true });
    on("GET /routes/routers", { ...fleet(), ...members(1) });
    await open(vpn);
    expect(strip().queryByText(/Customer/)).toBeNull();
    on("GET /routes/routers", { ...fleet(), vrfs: [], vrf_count: 0 });
    await open(vpn);
    expect(strip().getByText("No VRF known")).toBeInTheDocument();
  });
  test("claims nothing about a route that is gone", async () => {
    on("GET /routes/routers", { ...seven([gone], 0), paths: [], vrfs: [], vrf_count: 0 });
    await open(vpn);
    expect(screen.queryByText("No VRF known")).toBeNull();
    expect(within(some(document.querySelector<HTMLElement>(".head"))).getByText("VPN")).toBeInTheDocument();
  });
  test("of the global table says so in its label alone", async () => {
    await open("/reach?address=20.0.0.1");
    expect(within(some(document.querySelector<HTMLElement>(".head"))).getByText("Global")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Routing table" })).toBeNull();
  });
  test("shows the attributes that decide first", async () => {
    const v = recording<View>("GET /routes/router");
    const r: Route = { ...some(v.selected[0]), med: 5, local_pref: 100, communities: ["1:1"], path_id: 3 };
    on("GET /routes/router", { ...v, selected: [r] });
    await open("/reach?address=20.0.0.1&by=router");
    const all = within(screen.getByRole("region", { name: "Attributes" }));
    const more = some(all.getByText("More attributes").closest("details"));
    const names = (el: Element) => [...el.querySelectorAll("dt")].map((x) => x.textContent);
    expect(names(some(all.getByText("Next hop").closest("dl")))).toEqual([
      "Next hop",
      "AS path",
      "Local preference",
      "MED",
      "Origin",
      "Communities",
    ]);
    expect(names(more)).toContain("Path ID");
    expect(names(more)).toContain("Family");
  });
});

describe("the past of a route", () => {
  const asked = () => sent.filter((s) => s.path === "/routes/routers");
  const heads = () =>
    within(screen.getByRole("region", { name: "Routers" }))
      .getAllByRole("columnheader")
      .map((h) => h.textContent);
  test("is compared with now, by one more question", async () => {
    const then = seven([to("lon-pe1")], 0, 0, 0);
    on("GET /routes/routers", (s: { query: URLSearchParams }) =>
      s.query.has("at")
        ? { ...then, vrfs: [{ id: 1, name: "ACME", target: "1:1" }], vrf_count: 1 }
        : seven([to("fra-pe1"), to("lon-pe1")], 0, 1, 1),
    );
    await open(`/reach?family=vpnv4&nlri=10.0.0.0/24&rd=1:1&by=router&at=${THEN}`);
    expect(await screen.findByText("1 of 3 routers moved from lon-pe1 to fra-pe1.")).toBeInTheDocument();
    expect(asked()).toHaveLength(2);
    expect(heads()).toContain("Now");
    expect(heads()).not.toContain("Changed");
    const rows = within(screen.getByRole("region", { name: "Routers" })).getAllByRole("row");
    expect(within(some(rows[1])).getByText("fra-pe1")).toBeInTheDocument();
    expect(within(some(rows[2])).getByText("Same")).toBeInTheDocument();
    expect(screen.getByText("By the VRFs of today.")).toBeInTheDocument();
  });
  test("has no word in the present", async () => {
    await open("/reach?address=20.0.0.1&by=router");
    expect(screen.queryByText("Since then")).toBeNull();
    expect(heads()).toContain("Changed");
  });
  test("stands alone when now is not known", async () => {
    on("GET /routes/routers", (s: { query: URLSearchParams }) =>
      s.query.has("at") ? fleet() : refuse(500, "Broken."),
    );
    await open(`/reach?address=20.0.0.1&by=router&at=${THEN}`);
    await waitFor(() => expect(asked().length).toBeGreaterThan(1));
    expect(screen.getByText(fleet().answer.headline)).toBeInTheDocument();
    expect(screen.queryByText("Since then")).toBeNull();
    expect(heads()).not.toContain("Now");
    expect(screen.queryByText(/Broken/)).toBeNull();
  });
});

test("a site with hundreds of routers draws the ones to look at, and says how many more", async () => {
  const [one] = fleet().routers;
  const routers = Array.from({ length: 300 }, (_, i): Summary => ({
    ...some(one),
    router: `big${i}`,
    location: "Frankfurt",
    exit: 0,
    up: i !== 299,
  }));
  on("GET /routes/routers", { ...fleet(), exits: [to("fra-pe1", 300)], routers });
  await open("/reach?address=20.0.0.1&by=map");
  const site = some(
    screen
      .getAllByText("Frankfurt")
      .map((e) => e.closest("li"))
      .find((e) => e !== null),
  );
  expect(within(site).getAllByRole("button")).toHaveLength(48);
  expect(within(site).getByRole("button", { name: /^big299/ })).toBeInTheDocument();
  expect(within(site).getByText("and 252 more")).toBeInTheDocument();
});

test("the map shows as many sites as fit, and the rest when asked", () => {
  const site = (n: number) => ({ name: "", routers: Array.from({ length: n }, () => some(fleet().routers[0])) });
  expect(fitting(Array.from({ length: 24 }, () => site(2)))).toBe(24);
  expect(fitting(Array.from({ length: 100 }, () => site(30)))).toBe(9);
  expect(fitting([])).toBe(0);
});

describe("VRFs that only routers know", () => {
  const table = (name: string, routers = 1) => ({ name, prefix: "1.1.1.0/24", routers });
  test("answer where the global table has nothing", async () => {
    on("GET /routes/routers", { ...fleet(), table: "AS1050", tables: [table("AS1050")] });
    await open("/reach?address=1.1.1.1");
    const where = within(screen.getByRole("region", { name: "Routing table" }));
    expect(where.getByRole("link", { name: "AS1050" })).toBeInTheDocument();
    expect(where.getByText("The global table has no route to this address.")).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "In other VRFs" })).toBeNull();
  });
  test("are offered when there are several", async () => {
    const none = { ...seven([gone], 0), paths: [], vrfs: [], vrf_count: 0 };
    on("GET /routes/routers", { ...none, tables: [table("AS1050", 2), table("0:5 on r3")] });
    await open("/reach?address=1.1.1.1");
    expect(screen.getByRole("heading", { name: "Choose a VRF" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "0:5 on r3" })).toHaveAttribute(
      "href",
      "/reach?address=1.1.1.1&vrf=0%3A5+on+r3",
    );
  });
  test("are listed beside the answer of the global table", async () => {
    on("GET /routes/routers", { ...fleet(), tables: [table("AS1050")] });
    await open("/reach?address=1.1.1.1");
    expect(screen.getByRole("heading", { name: "The same address in other VRFs" })).toBeInTheDocument();
  });
});
