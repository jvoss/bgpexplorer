import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { FakeStream, on, recording, refuse } from "../test/server";
import { ApiError, call, client, type Exit, type Fleet, type Place, type Route } from "./api";
import {
  byEgress,
  communityHelp,
  differences,
  exitHelp,
  exitKey,
  exitName,
  evpnType,
  familyName,
  follow,
  isDestination,
  kindName,
  neighbors,
  routeName,
  summarize,
  viewName,
} from "./bgp";
import { follow as followFeed } from "./feed";
import { some } from "../test/some";
import { ago, bytes, count, day, fromInput, plural, short, stamp, toInput } from "./format";
import { answer, asSearch, one, term, terms, wordAt } from "./scope";

const exit = (kind: Exit["kind"], more: Partial<Place> = {}): Place => ({ kind, routers: 1, ...more });
const as = (n: number) => `AS${n}`;

describe("format", () => {
  test("numbers", () => {
    expect([count(1234567), short(9999), short(12_345), plural(1, "route"), plural(2, "entry", "entries")]).toEqual([
      "1,234,567",
      "9,999",
      "12.3K",
      "1 route",
      "2 entries",
    ]);
    expect([bytes(12), bytes(1500), bytes(25_000_000), bytes(3e15)]).toEqual(["12 B", "1.5 KB", "25 MB", "3000 TB"]);
  });
  test("times are UTC", () => {
    const t = "2026-03-04T05:06:07Z";
    expect([day(t), stamp(t), toInput(t), fromInput("2026-03-04T05:06"), fromInput("x")]).toEqual([
      "4 Mar",
      "4 Mar 05:06:07 UTC",
      "2026-03-04T05:06:07",
      "2026-03-04T05:06:00.000Z",
      undefined,
    ]);
    const now = Date.parse(t);
    expect([5, 65, 7200, 86_400, 200_000].map((s) => ago(now - s * 1000, now))).toEqual([
      "5 s ago",
      "1 min ago",
      "2 h ago",
      "1 day ago",
      "2 days ago",
    ]);
  });
});

describe("search terms", () => {
  test("are split at spaces outside quotation marks", () => {
    expect(terms('vrf:"A B" 10.0.0.1')).toEqual(['vrf:"A B"', "10.0.0.1"]);
    expect(terms("")).toEqual([]);
    expect(wordAt("vrf:RED loc", 11)).toBe("loc");
    expect([term("vrf", "RED"), term("vrf", 'A "B"')]).toEqual(["vrf:RED", 'vrf:"A B"']);
    expect([one("a", ["a", "b"]), one("c", ["a", "b"])]).toEqual(["a", undefined]);
  });
  test.each([
    ["10.0.0.1", { to: "/reach", search: { address: "10.0.0.1" } }],
    [
      'vrf:"A B" 10.0.0.0/8 location:Berlin router:r1',
      { to: "/reach", search: { address: "10.0.0.0/8", vrf: "A B", location: "Berlin", router: "r1" } },
    ],
    ["table:global 2001:db8::1", { to: "/reach", search: { address: "2001:db8::1" } }],
    ["AS174", { to: "/search", search: { q: "AS174" } }],
    ["vrf:RED", { to: "/search", search: { q: "vrf:RED" } }],
    ["10.0.0.1 10.0.0.2", { to: "/search", search: { q: "10.0.0.1 10.0.0.2" } }],
  ])("%s", (text, want) => expect(answer(text)).toEqual(want));
  test("a destination turns back into its search", () => {
    expect(asSearch({ address: "10.0.0.1", vrf: "A B", location: "x", router: "r" })).toBe(
      'vrf:"A B" location:x router:r 10.0.0.1',
    );
    expect(answer("10.0.0.1", "2026-01-01T00:00:00Z").search).toHaveProperty("at");
  });
  test.each([
    ["10.0.0.0/8", true],
    ["2001:db8::/32", true],
    ["1:2:3:4:5:6:7:8", true],
    ["10.0.0", false],
    ["2001:db8::/x", false],
    ["::/1/2", false],
    ["AS1", false],
  ])("%s is a destination: %s", (t, want) => expect(isDestination(t)).toBe(want));
});

describe("routes in words", () => {
  test("names", () => {
    expect(routeName("[5]:[0]:[24]:[10.1.0.0]")).toBe("10.1.0.0/24");
    expect(routeName("[2]:[0]:[48]:[00:50:56:00:00:01]:[32]:[10.0.0.7]")).toBe("10.0.0.7 (00:50:56:00:00:01)");
    expect(routeName("[2]:[0]:[48]:[00:50:56:00:00:01]")).toBe("00:50:56:00:00:01");
    expect(routeName("10.0.0.0/8")).toBe("10.0.0.0/8");
    expect([
      evpnType(5),
      evpnType(9),
      familyName("vpnv4"),
      familyName("x"),
      kindName("route-leak"),
      kindName("x"),
    ]).toEqual(["IP prefix", "EVPN type 9", "VPNv4", "x", "Route leak", "x"]);
    expect(viewName({ source: "bmp", rib: "loc-rib" })).toBe("BMP Loc-RIB");
    expect(communityHelp("NO-EXPORT")).toContain("must not leave".replace("m", "M"));
  });
  test("exits", () => {
    const all: [Exit, string, string][] = [
      [
        exit("neighbor", { router: "r1", neighbor_as: 174, next_hop: "10.0.0.1" }),
        "AS174",
        "leaves at r1, next hop 10.0.0.1",
      ],
      [exit("neighbor", { neighbor_as: 174 }), "AS174", "leaves at a router"],
      [exit("local", { router: "r1" }), "r1", "ends here, the router originates the route"],
      [exit("local"), "Local", "ends here, the router originates the route"],
      [
        exit("unresolved", { next_hop: "10.9.9.9", router: "r1" }),
        "10.9.9.9",
        "last seen at r1. No peered router owns this next hop",
      ],
      [exit("unresolved"), "Unknown next hop", "last seen at a router. No peered router owns this next hop"],
      [exit("loop", { router: "r1" }), "Forwarding loop", "comes back to r1"],
      [exit("no-route"), "No route", "nothing to follow"],
      [exit("no-route", { router: "r2" }), "No route", "r2 has no route to pass it on"],
      [exit("local", { router: "r1", leaves: [] }), "r1", "ends here, the router originates the route"],
      [
        exit("local", { leaves: [1, 2, 3, 4].map((n) => exit("neighbor", { neighbor_as: n })) }),
        "Unknown router",
        "hands over to AS1, AS2, AS3 and 1 more",
      ],
    ];
    for (const [e, name, help] of all) expect([exitName(e, as), exitHelp(e, as)]).toEqual([name, help]);
    expect(new Set(all.map(([e]) => exitKey(e))).size).toBeGreaterThan(8);
    expect(neighbors(all.slice(0, 1).map(([e]) => e))).toEqual([174]);
  });
  test("where traffic goes", () => {
    const says = (kind: Exit["kind"], more: Partial<Exit> = {}, trail = ["a"]) =>
      follow({ trail: trail.map((router) => ({ router })) as never, exit: exit(kind, more) }, as);
    expect(says("neighbor", { neighbor_as: 174 }, ["a", "b", "c"])).toBe(
      "Traffic goes to b, then c and leaves to AS174.",
    );
    expect(says("local")).toBe("Traffic stays there, because the router originates the route.");
    expect(says("unresolved", { next_hop: "10.0.0.9" })).toContain("sent to 10.0.0.9");
    expect(says("loop", { router: "b" })).toContain("comes back to b");
    expect(says("loop")).toContain("already passed");
    expect(says("no-route")).toBe("Traffic is dropped, because the router has no route.");
  });
  test("all routers in one sentence", () => {
    const says = (...e: Place[]) => summarize(e, as);
    expect(says()).toContain("No router has shown");
    expect(says(exit("no-route"))).toContain("No router has a route");
    expect(says(exit("neighbor", { router: "r1", neighbor_as: 174 }))).toBe(
      "The only router with a view leaves through r1 to AS174.",
    );
    expect(says(exit("neighbor", { neighbor_as: 174, routers: 3 }))).toBe(
      "All 3 routers leave through one router to AS174.",
    );
    expect(says(exit("local", { router: "r1", routers: 2 }))).toBe("All 2 routers deliver to r1.");
    expect(says(exit("local"))).toContain("delivers");
    expect(says(exit("loop"))).toContain("is caught");
    expect(says(exit("loop", { routers: 2 }))).toContain("are caught");
    expect(says(exit("unresolved", { next_hop: "x" }))).toContain("uses next hop x");
    expect(says(exit("unresolved", { next_hop: "x", routers: 2 }))).toContain("use next hop x");
    expect(says(exit("neighbor", { neighbor_as: 1, routers: 3 }), exit("no-route"))).toBe(
      "3 of 4 routers reach it through AS1, and one router has no route.",
    );
    expect(
      says(
        exit("neighbor", { neighbor_as: 1, routers: 3 }),
        exit("neighbor", { neighbor_as: 2, router: "r2" }),
        exit("no-route", { routers: 2 }),
      ),
    ).toBe("4 routers use 2 different exits. AS1 at an unknown router is the most common, and 2 have no route.");
    expect(
      says(exit("neighbor", { neighbor_as: 1, router: "r1" }), exit("neighbor", { neighbor_as: 2, router: "r2" })),
    ).toMatch(/common\.$/);
  });
  test("exits of one router are one egress", () => {
    const f = recording<Fleet>("GET /routes/routers");
    const g = byEgress({
      ...f,
      exits: [
        exit("neighbor", { router: "a", neighbor_as: 1 }),
        exit("no-route"),
        exit("neighbor", { router: "a", neighbor_as: 2, routers: 4 }),
        exit("neighbor", { router: "b", neighbor_as: 1, routers: 2 }),
      ],
      routers: f.routers.slice(0, 4).map((r, i) => ({ ...r, exit: i })),
      paths: f.paths.slice(0, 1).map((p) => ({ ...p, exits: [0, 2, 3] })),
    });
    expect(g.exits.map((e) => [e.router, e.routers, e.leaves?.length])).toEqual([
      ["a", 5, 2],
      ["b", 2, 1],
      [undefined, 1, undefined],
    ]);
    expect(g.routers.map((r) => r.exit)).toEqual([0, 2, 0, 1]);
    expect(g.paths[0]?.exits).toEqual([0, 1]);
  });
  test("differences between versions", () => {
    const [r] = recording<{ items: Route[] }>("GET /routes").items as [Route];
    expect(differences(r, r)).toEqual([]);
    const other = {
      ...r,
      med: 7,
      communities: [],
      other_attributes: [
        { type: 99, raw: "00ff", flags: [] },
        { type: 1, name: "x", raw: "", flags: [] },
      ],
    };
    expect(differences({ ...r, communities: ["1:2"], other_attributes: [] }, other).map((d) => [d.name, d.to])).toEqual(
      expect.arrayContaining([
        ["MED", "7"],
        ["Communities", "none"],
        ["Other attributes", "type 99 00ff x "],
      ]),
    );
  });
});

describe("answers of the server", () => {
  const ask = () => call(client.GET("/api/v1/overview"));
  const fails = async (status: number, body: object) => {
    on("GET /overview", { ...refuse(status, ""), body });
    return ask().then(
      () => "no error",
      (e: unknown) => (e instanceof ApiError ? `${e.status} ${e.message}` : String(e)),
    );
  };
  test("errors say what is wrong", async () => {
    expect(await fails(422, { errors: [{ message: "too long" }] })).toBe("422 too long");
    expect(await fails(409, { detail: "Taken." })).toBe("409 Taken.");
    expect(await fails(404, {})).toBe("404 The request failed (404).");
    expect(await fails(502, {})).toContain("Try again in a moment");
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("offline")));
    await expect(ask()).rejects.toThrow("cannot be reached");
  });
});

describe("the live stream", () => {
  const seen: string[] = [];
  let stop: () => void;
  const latest = () => some(FakeStream.all.at(-1));
  const settle = () => vi.advanceTimersByTimeAsync(0);
  const hide = (hidden: boolean) => {
    Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
    document.dispatchEvent(new Event("visibilitychange"));
  };
  beforeEach(async () => {
    vi.useFakeTimers();
    seen.length = 0;
    stop = followFeed("10.0.0.0/8", {
      open: (again) => seen.push(again ? "again" : "open"),
      change: (c) => seen.push(`change ${c.topics.join()}`),
      state: (s) => seen.push(s),
      refused: () => seen.push("refused"),
    });
    await settle();
  });
  afterEach(() => {
    stop();
    hide(false);
    vi.useRealTimers();
  });
  test("passes changes on", () => {
    expect(latest().url).toBe("/api/v1/stream?watch=10.0.0.0%2F8");
    latest().send({ topics: ["routes"] });
    expect(seen).toEqual(["live", "open", "change routes"]);
  });
  test("starts again when the server falls silent", async () => {
    await vi.advanceTimersByTimeAsync(49_000);
    latest().dispatchEvent(new Event("beat"));
    await vi.advanceTimersByTimeAsync(49_000);
    expect(FakeStream.all).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(FakeStream.all).toHaveLength(2);
    expect(seen.slice(2)).toEqual(["live", "again"]);
  });
  test("says when it is late, and why a refusal happened", async () => {
    latest().readyState = 0;
    latest().dispatchEvent(new Event("error"));
    latest().dispatchEvent(new Event("error"));
    await vi.advanceTimersByTimeAsync(4_100);
    expect(seen.at(-1)).toBe("late");
    latest().close();
    latest().dispatchEvent(new Event("error"));
    expect(seen.at(-1)).toBe("refused");
    hide(false); // Coming back to the tab does not wait for the retry.
    await settle();
    expect(seen.slice(-2)).toEqual(["live", "again"]);
  });
  test("rests in a hidden tab", async () => {
    hide(true);
    await vi.advanceTimersByTimeAsync(61_000);
    expect([seen.at(-1), latest().readyState]).toEqual(["paused", 2]);
    hide(false);
    await settle();
    expect(seen.at(-1)).toBe("again");
  });
});
