import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";
import type { Fleet, Place, Route, Summary, View } from "../lib/api";
import { as, closed, fill, open, press } from "../test/page";
import { FakeStream, last, on, recording, refuse, sent } from "../test/server";
import { media } from "../test/media";
import { some } from "../test/some";

const fleet = () => recording<Fleet>("GET /routes/routers");
const view = () => recording<View>("GET /routes/router");
const URL20 = "/reach?address=20.0.0.1";
const exit = (kind: Place["kind"], routers: number, more: Partial<Place> = {}): Place => ({ kind, routers, ...more });
const router = (name: string, n: number, more: Partial<Summary> = {}): Summary => ({
  ...some(fleet().routers[0]),
  router: name,
  exit: n,
  prefix: "20.0.0.0/18",
  via: [],
  up: true,
  ...more,
});

const hop = (r: string, more = {}) => ({
  router: r,
  basis: "loc-rib",
  prefix: "20.0.0.0/18",
  labels: [],
  paths: 1,
  next_hop: "10.0.0.2",
  as_path: [],
  ...more,
});

/** A network small enough to draw every router. */
const small = (): Fleet => {
  const f = fleet();
  const [p] = f.paths;
  return {
    ...f,
    exits: [
      exit("neighbor", 2, { router: "a", neighbor_as: 174, next_hop: "10.0.0.1" }),
      exit("unresolved", 1, { next_hop: "10.9.9.9" }),
      exit("no-route", 1),
    ],
    routers: [
      router("a", 0),
      router("b", 0, { via: ["a"], up: false, basis: "estimated" }),
      router("c", 1, { prefix: "20.0.0.0/8", trouble: "Next hop is unknown" }),
      router("d", 2, { basis: "none", path: -1, prefix: "", up: true }),
    ],
    paths: [{ ...some(p), exits: [0, 1, 7] }],
  };
};

describe("how routers reach a route", () => {
  test("few routers get a strand each", async () => {
    on("GET /routes/routers", small());
    const { user, url } = await open(`${URL20}&by=map`);
    const strands = within(some(document.querySelector<HTMLElement>(".strands")));
    expect(strands.getByText("through a session down")).toBeInTheDocument();
    expect(screen.getByText(/Routers match different prefixes/)).toBeInTheDocument();
    await user.click(strands.getByRole("button", { name: /^b/ }));
    await waitFor(() => expect(url()).toContain("router=b"));
    await press(user, "By egress router");
    await press(user, "Routers");
    await user.click(screen.getByLabelText("Only problems"));
    const list = screen.getByRole("region", { name: "Routers" });
    expect(within(list).getAllByRole("row")).toHaveLength(3); // A session that is down is one too.
    await user.type(screen.getByLabelText("Find a router"), "zzz");
    expect(screen.getByText("No router has a problem")).toBeInTheDocument();
    await user.click(screen.getByLabelText("Only problems"));
    expect(screen.getByText("No router has that name")).toBeInTheDocument();
  });
  test("no answer of another question stays on the page", async () => {
    on("GET /routes/routers", small());
    const { url, router } = await open(URL20);
    expect(screen.getByRole("button", { name: "Copy for a ticket" })).toBeInTheDocument();
    // The same destination at another moment: the old answer is marked, and nobody copies it.
    on("GET /routes/routers", new Promise(() => undefined));
    await act(() => router.navigate({ to: "/reach", search: { address: "20.0.0.1", at: "2026-01-01T00:00:00Z" } }));
    await waitFor(() => expect(url()).toContain("at="));
    expect(document.querySelector("[aria-busy=true] .verdict")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Copy for a ticket" })).toBeNull();
    await act(() => router.navigate({ to: "/reach", search: { address: "30.0.0.1" } }));
    await waitFor(() => expect(document.querySelector(".verdict")).toBeNull());
  });
  test("many routers are summed up", async () => {
    const { user, url } = await open(`${URL20}&by=map`);
    const map = some(document.querySelector<HTMLElement>(".fleet, .fleet-map, [class*=fleet]"));
    for (const b of within(map).getAllByRole("button").slice(0, 4)) await user.click(b);
    // An exit of the map leads to the list of its routers.
    const [port] = [...document.querySelectorAll<HTMLElement>(".fleet-exits button")];
    if (some(port).getAttribute("aria-pressed") !== "true") await user.click(some(port));
    await press(user, "List these routers");
    expect(screen.getByRole("button", { name: "Show all exits" })).toBeInTheDocument();
    const list = screen.getByRole("region", { name: "Routers" });
    await user.click(some(within(list).getAllByRole("button")[1]));
    await waitFor(() => expect(url()).toContain("router="));
  });
  test("the map marks only a router that somebody chose, and says so", async () => {
    await open(`${URL20}&by=map`);
    const marked = () => document.querySelectorAll(".cell-router[aria-pressed=true]");
    expect(document.querySelector(".cell-router")).toBeInTheDocument();
    expect(marked()).toHaveLength(0);
    expect(screen.queryByText(/^The ring marks/)).toBeNull();
    const name = some(some(document.querySelector(".cell-router")).getAttribute("aria-label")).split(",")[0] ?? "";
    await open(`${URL20}&by=map&router=${name}`);
    expect(marked()).toHaveLength(1);
    expect(screen.getByText(`The ring marks ${name}.`)).toBeInTheDocument();
  });
  test("a prefix that differs from the one asked for", async () => {
    const f = small();
    on("GET /routes/routers", { ...f, routers: f.routers.slice(0, 1).map((r) => ({ ...r, prefix: "0.0.0.0/0" })) });
    await open(URL20);
    expect(screen.getByText(/Nothing more specific is known than the default route/)).toBeInTheDocument();
    on("GET /routes/routers", {
      ...f,
      routers: ["1", "2", "3", "4", "5"].map((n) => router(n, 0, { prefix: `20.0.0.0/${n}` })),
    });
    await open(URL20);
    expect(screen.getAllByText(/and 1 more/).length).toBeGreaterThan(0);
  });
  test("no route at all, now or then", async () => {
    on("GET /routes/routers", {
      ...small(),
      exits: [exit("no-route", 1)],
      routers: [router("d", 0, { basis: "none", prefix: "" })],
      paths: [],
    });
    await open(`${URL20}&at=2026-01-01T00:00:00Z`);
    expect(screen.getByRole("region", { name: "In words" })).toBeInTheDocument();
    expect(screen.getByText(/Move the timeline/)).toBeInTheDocument();
    await open("/reach");
    expect(screen.getByText("Search for an address or a prefix to start")).toBeInTheDocument();
  });
  test("a limited view asks which VRF is meant", async () => {
    as("limited", { vrfs: ["RED", "BLUE"], search: false });
    const { user, url } = await open("/reach?address=10.0.0.1");
    await user.click(screen.getByRole("link", { name: "BLUE" }));
    await waitFor(() => expect(url()).toContain("vrf=BLUE"));
  });
  test("moving through time", async () => {
    const { user, url } = await open(URL20);
    await user.click(screen.getByText("List the changes"));
    const changes = screen.getByRole("region", { name: "Changes" });
    await user.click(some(within(changes).getAllByRole("button")[0]));
    await waitFor(() => expect(url()).toContain("at="));
    fireEvent.change(screen.getByLabelText("Point in time"), { target: { value: String(Date.now() - 600_000) } });
    await waitFor(() => expect(url()).toMatch(/at=/), { timeout: 2000 });
    fireEvent.change(screen.getByLabelText("Point in time"), { target: { value: String(Date.now() + 5000) } });
    await press(user, "7 days");
    await waitFor(() => expect(sent.filter((s) => s.path === "/routes/history").length).toBeGreaterThan(1));
  });
});

describe("the answer in words", () => {
  test("is copied for a ticket, with a link to this moment", async () => {
    const { user } = await open(`${URL20}&vrf=RED`);
    const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    await press(user, "Copy for a ticket");
    expect(await screen.findByText("Copied")).toBeInTheDocument();
    const text = some(write.mock.calls[0])[0];
    expect(text).toMatch(/^20\.0\.0\.1 in VRF RED, .* UTC\n/);
    expect(text).toContain(fleet().answer.headline);
    expect(text).toMatch(/\/reach\?address=20\.0\.0\.1&vrf=RED&at=\d{4}-/);
    // Without HTTPS there is no clipboard, and an older way takes over.
    write.mockRejectedValue(new Error("not allowed"));
    Object.assign(document, { execCommand: () => false });
    await press(user, "Copy for a ticket");
    expect(await screen.findByText("The browser did not allow it")).toBeInTheDocument();
  });
  test("tells why two routers differ", async () => {
    on("GET /routes/routers", small());
    const [a, b] = [
      { ...view(), router: "a" },
      { ...view(), router: "b", selected: [], exit: exit("no-route", 1) },
    ];
    on("GET /routes/compare", { same: false, headline: "They differ.", reasons: ["Longer path."], routers: [a, b] });
    on("GET /routes/router", a);
    const { user, url } = await open(`${URL20}&router=a`);
    await user.click(within(screen.getByRole("group", { name: "Show as" })).getByRole("button", { name: "Compare" }));
    // The neighbor that decided otherwise is offered before anybody types.
    await user.type(screen.getByLabelText("Compare a with"), "b{Enter}");
    await waitFor(() => expect(url()).toContain("with=b"));
    expect(await screen.findByText("Longer path.")).toBeInTheDocument();
    expect(screen.getByRole("table", { name: "Side by side" })).toHaveTextContent("No route");
    const asked = () => sent.filter((x) => x.path === "/routes/compare").length;
    const before = asked();
    FakeStream.all[0]?.send({ topics: ["routes"], routes: 1, watched: true });
    await waitFor(() => expect(asked()).toBeGreaterThan(before), { timeout: 4000 });
    await user.click(screen.getByLabelText("Compare a with"));
    await user.click(await screen.findByRole("option", { name: "Choose a router" }));
    await waitFor(() => expect(url()).not.toContain("with="));
  });
});

describe("one router's decision", () => {
  const show = async (v: View) => {
    on("GET /routes/routers", small());
    on("GET /routes/router", v);
    return open(`${URL20}&router=a`);
  };
  test("why one path wins, and how traffic travels", async () => {
    const v = view();
    const route = some(v.selected[0]);
    const candidate = (more: object) => ({
      route,
      selected: false,
      verdict: { best: false, reason: "Longer AS path" },
      ...more,
    });
    const { user, url } = await show({
      ...v,
      up: false,
      basis: "loc-rib",
      learned_via: ["rr1", "b"],
      advertised_to: ["x"],
      candidates: [
        candidate({ route: { ...route, id: "1" }, selected: true, verdict: { best: true, reason: "" } }),
        candidate({ route: { ...route, id: "2" }, aspa: "invalid", leakers: [666] }),
      ] as never,
      exit: exit("neighbor", 1, { router: "b", neighbor_as: 174 }),
      trail: [
        hop("a", { labels: [16001], paths: 2 }),
        hop("b", { basis: "none", labels: [9], encapsulation: "vxlan", as_path: [174, 174, 3356], location: "Berlin" }),
      ] as never,
    });
    for (const t of [
      "In use",
      "Not used",
      "Longer AS path",
      /AS666 was not authorized/,
      /session with this router is down/,
      /which had it from b, over iBGP/,
      "Passed on to x.",
      "label 16001",
      "Shares traffic over 2 paths",
      "Prepended 2 times",
      "Origin",
      "Leaves your network",
      "Its own choice is not visible",
    ])
      expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    const trace = screen.getByRole("list", { name: /Way from/ });
    await user.click(within(trace).getByRole("button", { name: "b" }));
    await waitFor(() => expect(url()).toContain("router=b"));
  });
  test.each([
    ["local", {}, /Connected to a/],
    ["loop", { router: "a" }, "Comes back to a router it already passed."],
    ["no-route", {}, /Traffic is dropped here/],
    ["unresolved", { next_hop: "10.9.9.9" }, /Peer it to see further/],
  ] as const)("a way that ends with %s", async (kind, more, text) => {
    await show({
      ...view(),
      candidates: [],
      basis: "advertised",
      exit: exit(kind, 1, more),
      trail: [hop("a")] as never,
    });
    expect(screen.getByText(text)).toBeInTheDocument();
    expect(screen.getByText(/BMP on this router would show/)).toBeInTheDocument();
  });
  test("every attribute, also those nobody knows", async () => {
    const v = view();
    const r: Route = {
      ...some(v.selected[0]),
      source: "bmp",
      rib: "adj-in-post",
      peer_as: 174,
      peer_address: "10.0.0.9",
      family: "l2vpn-evpn",
      evpn_type: 2,
      rd: "1:1",
      next_hop: "::ffff:10.0.0.9",
      med: 5,
      local_pref: 200,
      communities: ["174:100", "no-export"],
      large_communities: ["1:2:3"],
      route_targets: ["64500:1001", "9:9"],
      ext_communities: ["rt:1:1", "color:5"],
      labels: [10010],
      encapsulation: "vxlan",
      mac: "00:50:56:00:00:01",
      esi: "01:02",
      ethernet_tag: 0,
      gateway: "10.0.0.1",
      mac_mobility: 3,
      mac_sticky: 1,
      router_mac: "00:00:00:00:00:02",
      pmsi_tunnel: "ingress",
      prefix_sid: '{"label_index":5,"list":[1,"x"]}',
      originator_id: "10.0.0.3",
      cluster_list: ["10.0.0.4"],
      aggregator: "174 10.0.0.5",
      atomic_aggregate: 1,
      aigp: 9,
      path_id: 2,
      other_attributes: [
        { type: 99, flags: ["optional"], raw: "00ff" },
        { type: 41, name: "BIER", value: "plain words", flags: [], raw: "" },
      ],
    };
    on("GET /routers/owners", (q: { query: URLSearchParams }) => ({
      items: (q.query.get("address") ?? "")
        .split(",")
        .map((address) => ({ address, router: "edge", neighbor_as: 174 })),
    }));
    await show({ ...v, selected: [r] });
    for (const t of [
      "Neighbor that sent the route",
      "AS174, neighbor of edge",
      "MAC mobility",
      "Sticky MAC",
      "Prefix SID",
      "label index",
      "AIGP",
      "Path ID",
      "Not known",
      "Not decoded",
      "plain words",
      "00 ff",
      "Empty",
      "VNI",
      "color:5",
    ])
      expect((await screen.findAllByText(t, { exact: false })).length).toBeGreaterThan(0);
  });
  test("an empty AS path comes from inside", async () => {
    const v = view();
    await show({
      ...v,
      selected: [{ ...some(v.selected[0]), as_path: "", as_path_asns: [], as_path_length: 0 }],
    });
    expect(screen.getAllByText("Empty, from inside the AS").length).toBeGreaterThan(0);
  });
});

describe("what others know about it", () => {
  test("NetBox names addresses and prefixes", async () => {
    on("GET /netbox", { enabled: true, url: "https://n", ranges: [], has_token: true, ca: "" });
    on("GET /netbox/addresses", {
      items: [
        {
          address: "20.0.0.1",
          device: "srv1",
          interface: "eth0",
          site: "Berlin",
          description: "Web",
          url: "https://n/1",
        },
        { address: "20.0.0.1", vrf: "RED", dns_name: "x" },
      ],
    });
    on("GET /netbox/prefixes", {
      items: [
        { prefix: "20.0.0.0/24", description: "Servers", status: "active", url: "https://n/2" },
        { prefix: "20.0.0.0/8", vrf: "RED" },
      ],
    });
    await open(URL20);
    expect(await screen.findByRole("link", { name: "20.0.0.0/24" })).toHaveAttribute("href", "https://n/2");
    expect(screen.getByText(/srv1 eth0, at Berlin, Web/)).toBeInTheDocument();
    on("GET /netbox/addresses", refuse(502, "NetBox is away."));
    on("GET /netbox/prefixes", { items: [] });
    await open(URL20);
    expect(screen.queryByText("In NetBox")).toBeNull();
  });
  test("outside sources that fail do not hide the others", async () => {
    const good = recording<{ items: object[] }>("GET /lookup/prefix").items[0];
    on("GET /lookup/prefix", {
      items: [good, { source: "routeviews", title: "Route Views", state: "failed", problem: "It timed out" }],
    });
    await open(URL20);
    expect(await screen.findByText(/It timed out/)).toBeInTheDocument();
  });
  test("compares your routes with those of the internet", async () => {
    const { user } = await open(URL20);
    expect(await screen.findByText(/vantage points on the internet see it|The internet also gets it/)).toBeVisible();
    const jump = vi.spyOn(Element.prototype, "scrollIntoView");
    await press(user, "Compare");
    expect(jump.mock.contexts.at(-1)).toBe(document.getElementById("outside"));
    const out = within(screen.getByRole("region", { name: "Seen from outside" }));
    const both = within(out.getByRole("region", { name: "Your routers and the internet" }));
    expect(both.getByRole("columnheader", { name: "Your routers" })).toBeInTheDocument();
    expect(both.getByRole("cell", { name: "AS path length" })).toBeInTheDocument();
    expect(out.getByRole("region", { name: "Last networks" })).toBeInTheDocument();
    await user.click(out.getByText(/from all over the world/));
    expect(out.getByRole("region", { name: "Paths from outside" })).toBeInTheDocument();
    // Sources tell only how it is now.
    await open(`${URL20}&at=2026-01-01T00:00:00Z`);
    expect(await screen.findByText(/how it is now, not how it was then/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Compare" })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: "Your routers" })).toBeNull();
  });
});

describe("search results", () => {
  test("by destination and by path", async () => {
    const { user, url } = await open("/search?q=within:20.0.0.0/8");
    await press(user, "Every path");
    await waitFor(() => expect(url()).toContain("by=path"));
    expect(await screen.findByRole("region", { name: "Routes" })).toBeInTheDocument();
    await press(user, "Destinations");
    await waitFor(() => expect(url()).not.toContain("by="));
    on("GET /routes/destinations", { items: [] });
    await open("/search?q=x");
    expect(screen.getByText("No route matches")).toBeInTheDocument();
    await open("/search?at=2026-01-01T00:00:00Z");
    expect(screen.getByText("No route matched at that time")).toBeInTheDocument();
    expect(screen.getByText("All routes")).toBeInTheDocument();
  });
});

describe("insights", () => {
  test("filter your prefixes", async () => {
    const o = recording<{ items: object[] }>("GET /insights/own-prefixes");
    const p = {
      prefix: "5.44.0.0/22",
      family: "ipv4-unicast",
      origins: [64500],
      routers: 3,
      since: "2026-01-01T00:00:00Z",
      roas: [{ prefix: "5.44.0.0/22", max_length: 22, asn: 1 }],
    };
    on("GET /insights/own-prefixes", {
      ...o,
      total: 60,
      unknown: 2,
      invalid: 2,
      items: [
        { ...p, state: "invalid" },
        { ...p, prefix: "5.44.4.0/22", state: "valid", loose: "5.44.0.0/16" },
        { ...p, prefix: "5.44.8.0/22", state: "not-found" },
        { ...p, prefix: "5.44.12.0/22", state: "valid" },
        ...Array.from({ length: 21 }, (_, i) => ({ ...p, prefix: `5.45.${i}.0/24`, state: "unknown" })),
      ],
      networks: [{ first: 64500, last: 64510 }],
    });
    const { user } = await open("/insights/prefixes");
    for (const t of [
      /Fix the ROA/,
      /anybody can announce the rest/,
      /Create a ROA/,
      "Nothing",
      /No RPKI data is loaded/,
      /AS64500 to AS64510/,
    ])
      expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    await press(user, "Next page");
    await waitFor(() => expect(last("GET").query.get("skip")).toBe("25"));
    await press(user, "Previous page");
    await press(user, /^Invalid/);
    await waitFor(() => expect(last("GET").query.get("show")).toBe("invalid"));
    on("GET /insights/own-prefixes", { ...o, total: 0, items: [] });
    await fill(user, "Prefix, address or AS", "9");
    expect(await screen.findByText("Nothing matches")).toBeInTheDocument();
  });
  test("what if a network goes away", async () => {
    const { user, url } = await open("/insights/what-if");
    await press(user, "A network");
    await fill(user, "AS number", "AS174");
    on("GET /insights/what-if", {
      outcomes: [
        { family: "vpnv4", affected: 5, stay: 1, move: 1, lost: 3, examples: ["1:1 10.0.0.0/8", "20.0.0.0/8"] },
      ],
      alternatives: [{ family: "vpnv4", to: "3356", destinations: 2 }],
      hidden: false,
    });
    await press(user, "Show what happens");
    await waitFor(() => expect(url()).toContain("asn=174"));
    expect(await screen.findByText("2 of 3 without another path")).toBeInTheDocument();
    on("GET /insights/what-if", { outcomes: [], alternatives: [], hidden: false });
    await press(user, "A router");
    await fill(user, "Router", "zz");
    await press(user, "Show what happens");
    expect(await screen.findByText("Nothing depends on zz")).toBeInTheDocument();
  });
  test("whom to peer with", async () => {
    on("GET /insights/peering-candidates", {
      asn: 64500,
      state: "ok",
      exchanges: 2,
      items: [
        { asn: 13335, destinations: 100, originated: 90, policy: "Open", exchanges: ["A", "B", "C", "D"] },
        { asn: 2, destinations: 1, originated: 1, exchanges: ["A"] },
      ],
    });
    const { user, url } = await open("/insights/peering");
    expect(screen.getByText("A, B, C and 1 more")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Destinations through it" }));
    on("GET /insights/peering-candidates", { asn: 1, state: "off", exchanges: 0, items: [] });
    await fill(user, "Your AS number", "AS1");
    await waitFor(() => expect(url()).toContain("asn=1"));
    expect(await screen.findByRole("link", { name: "Choose sources" })).toBeInTheDocument();
    on("GET /insights/peering-candidates", { asn: 1, state: "ok", exchanges: 1, items: [] });
    await open("/insights/peering");
    expect(screen.getByText(/already have a session with everybody/)).toBeInTheDocument();
  });
});

describe("charts", () => {
  test("are read with keys and pointer", async () => {
    const { user } = await open("/analytics");
    const read = some(screen.getAllByRole("button", { name: /^Read / })[0]);
    fireEvent.keyDown(read, { key: "ArrowLeft" });
    fireEvent.keyDown(read, { key: "ArrowRight" });
    fireEvent.keyDown(read, { key: "x" });
    expect(document.querySelector(".tip")).toBeInTheDocument();
    fireEvent.blur(read);
    expect(document.querySelector(".tip")).toBeNull();
    const plot = some(document.querySelector(".plot svg"));
    fireEvent.pointerMove(plot, { clientX: 10 });
    fireEvent.pointerLeave(plot);
    for (const s of screen.getAllByRole("combobox").slice(1)) {
      const options = within(s).queryAllByRole("option");
      if (options[1] !== undefined) await user.selectOptions(s, options[1]);
    }
    await closed();
  });
  test("tables sort and filter by themselves", async () => {
    const { user } = await open("/admin/server");
    const head = screen.getByRole("button", { name: "Name" });
    await user.click(head);
    await user.click(head);
    expect(screen.getByRole("columnheader", { name: "Name" })).toHaveAttribute("aria-sort", "descending");
    await press(user, "Next page");
    await press(user, "Previous page");
    await user.type(screen.getByLabelText("Filter Server settings"), "zzzz");
    expect(screen.getByText("Nothing matches")).toBeInTheDocument();
  });
  test("the egress page shows shares, and leaves order and search to the server", async () => {
    const shares = {
      exits: ["fra-pe1", "ber-pe1"],
      others: 7,
      located: true,
      total: 60,
      counted_at: new Date(Date.now() - 3 * 60_000).toISOString(),
      items: Array.from({ length: 25 }, (_, i) => ({
        name: i === 24 ? "" : `Site ${i}`,
        routers: 50,
        destinations: 100,
        uses: [75, 0],
        others: 25,
      })),
    };
    on("GET /analytics/egress/shares", shares);
    const { user } = await open("/egress");
    expect(screen.getByRole("row", { name: /^Site 0 / })).toHaveTextContent(/75%.*25%/);
    expect(screen.getByText("Counted 3 min ago.")).toBeInTheDocument();
    expect(screen.getByText("No location")).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "7 others" })).toBeInTheDocument();
    const query = () => sent.findLast((s) => s.path === "/analytics/egress/shares")?.query;
    await press(user, "fra-pe1");
    await waitFor(() => expect(query()?.get("sort")).toBe("fra-pe1"));
    expect(query()?.get("desc")).toBe("true");
    await press(user, "Next page");
    await waitFor(() => expect(query()?.get("offset")).toBe("25"));
    await fill(user, "Find a location", "ber");
    await waitFor(() => expect(query()?.get("q")).toBe("ber"));
    on("GET /analytics/egress/shares", { ...shares, located: false });
    await press(user, "By router");
    await waitFor(() => expect(query()?.get("by")).toBe("router"));
  });
  test("without locations the egress page lists routers", async () => {
    on("GET /analytics/egress/shares", (s: { query: URLSearchParams }) => ({
      exits: ["x"],
      others: 0,
      located: false,
      total: 1,
      items: [
        { name: s.query.get("by") === "router" ? "ber-pe9" : "", routers: 1, destinations: 4, uses: [4], others: 0 },
      ],
    }));
    await open("/egress");
    expect(await screen.findByText("ber-pe9")).toBeInTheDocument();
  });
});

describe("the route on one router", () => {
  const on20 = (r: string) => {
    on("GET /routes/routers", small());
    on("GET /routes/router", { ...view(), router: r, trail: [hop(r, {})] as never });
  };

  const BY = `${URL20}&by=router`;
  const list = () => screen.getByRole("region", { name: "Routers" });
  const lines = () => within(list()).getAllByRole("row").slice(1);

  test("stands beside all routers that have it, before anything else", async () => {
    on20("a");
    const { user, url } = await open(BY);
    expect(screen.getByRole("heading", { name: "3 of 4 routers have it" })).toBeInTheDocument();
    // What each has is in the list. A router without the route comes last.
    const heads = within(list())
      .getAllByRole("columnheader")
      .map((h) => h.textContent);
    for (const h of ["Router", "AS path", "Next hop", "Local pref", "Leaves through"]) expect(heads).toContain(h);
    expect(lines().at(-1)).toHaveTextContent(/^d.*No route/);
    // Choosing another one changes the details and nothing else.
    on20("b");
    await user.click(within(list()).getByRole("button", { name: "b" }));
    await waitFor(() => expect(url()).toContain("router=b"));
    const one = await screen.findByRole("complementary", { name: "Router b" });
    expect(await within(one).findByRole("region", { name: "Attributes" })).toBeInTheDocument();
    expect(one.querySelector("details.more")).toHaveAttribute("open");
    expect(screen.getAllByRole("complementary")).toHaveLength(1);
    expect(lines()).toHaveLength(4);
  });
  test("shows the way of its traffic", async () => {
    on20("c"); // The one with a problem.
    const { user } = await open(BY);
    const one = screen.getByRole("complementary", { name: "Router c" });
    expect(within(one).getByRole("heading", { name: "Path from c" })).toBeInTheDocument();
    expect(within(one).getByRole("list", { name: "Way from c" })).toBeInTheDocument();
    expect(screen.getAllByRole("list", { name: /^Way from/ })).toHaveLength(1);
    expect(lines().find((l) => l.classList.contains("selected"))).toHaveTextContent(/^c/);
    on20("b");
    await user.click(within(list()).getByRole("button", { name: "b" }));
    expect(await screen.findByRole("heading", { name: "Path from b" })).toBeInTheDocument();
  });
  test("is there at once for a router that the search names", async () => {
    on20("b");
    await open(`${BY}&router=B`); // As people write it.
    expect(screen.getByRole("complementary", { name: "Router b" })).toBeInTheDocument();
    expect(lines()[0]).toHaveTextContent(/^b/);
    expect(lines()[0]).toHaveClass("selected");
    await open(`${URL20}&router=gone`);
    expect(screen.getByText("No router called gone reports this kind of route.")).toBeInTheDocument();
  });
  test("lies over the page in a narrow window", async () => {
    media("(max-width: 74.99rem)");
    on20("b");
    const { user, url } = await open(BY);
    expect(screen.queryByRole("complementary")).toBeNull();
    await user.click(within(list()).getByRole("button", { name: "b" }));
    const sheet = await screen.findByRole("dialog", { name: "20.0.0.1 on b" });
    expect(await within(sheet).findByRole("region", { name: "Attributes" })).toBeInTheDocument();
    await press(user, "Close");
    await closed();
    expect(url()).not.toContain("router=");
  });
  test("shows every path when it shares traffic", async () => {
    const v = view();
    const r = some(v.selected[0]);
    on("GET /routes/routers", small());
    on("GET /routes/router", {
      ...v,
      router: "a",
      basis: "loc-rib",
      selected: [r, { ...r, id: "2", next_hop: "10.7.7.7" }],
    });
    const { user } = await open(`${URL20}&router=a`);
    const one = within(screen.getByRole("complementary", { name: "Router a" }));
    expect(await one.findByText(/It shares traffic over 2 paths/)).toBeInTheDocument();
    const all = one.getByRole("region", { name: "Also in use" });
    await user.click(within(all).getByText(/Path 2, next hop 10\.7\.7\.7/));
    expect(within(all).getByRole("region", { name: "Attributes" })).toBeInTheDocument();
  });
  test("does not claim to know what a router with ADD-PATH uses", async () => {
    const v = view();
    const r = some(v.selected[0]);
    const c = (id: string, selected: boolean) => ({
      route: { ...r, id, next_hop: `10.7.7.${id}` },
      selected,
      verdict: { best: selected, reason: "Longer AS path" },
    });
    on("GET /routes/routers", small());
    on("GET /routes/router", {
      ...v,
      router: "a",
      basis: "estimated",
      offers: 2,
      candidates: [c("1", true), c("2", false)] as never,
    });
    await open(`${URL20}&router=a`);
    const one = within(screen.getByRole("complementary", { name: "Router a" }));
    expect(
      await one.findByText(/It offers 2 paths and does not say which it uses, or whether it shares traffic/),
    ).toBeInTheDocument();
    expect(one.getByText("Likely in use")).toBeInTheDocument();
    expect(one.getByText("Offered")).toBeInTheDocument();
    expect(one.queryByText("Not used")).toBeNull();
    expect(one.getByText("10.7.7.2")).toBeInTheDocument();
  });
});
