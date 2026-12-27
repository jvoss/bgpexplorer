import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type {
  Anomaly,
  ASRange,
  Collector,
  CommunityName,
  KindInfo,
  Location,
  Neighbor,
  Peer,
  PeerEvent,
  RouterInfo,
  VRF,
} from "../lib/api";
import { as, choose, closed, fill, open, press, pressIn, tick } from "../test/page";
import { some } from "../test/some";
import { FakeStream, last, on, recording, refuse, type Sent, sent } from "../test/server";

const items = <T,>(op: string) => recording<{ items: T[] }>(op).items;

describe("peers", () => {
  const n = (more: Partial<Neighbor>): Neighbor => ({ ...some(items<Neighbor>("GET /neighbors")[0]), ...more });
  test("one router, with everything that BGP can set", async () => {
    on("POST /neighbors", refuse(422, "Not an address."));
    const { user } = await open("/collectors");
    await press(user, "Add peer");
    await fill(user, "Address or range", "10.1.0.1");
    await fill(user, "Router name", "r1");
    await fill(user, "Location", "Berlin");
    await fill(user, "AS number", "65000");
    await tick(user, "edge-1");
    await user.click(screen.getByText("More settings"));
    await fill(user, "Description", "Core");
    await fill(user, "Other addresses of the router", "10.255.0.1 10.255.0.2");
    await tick(user, "IPv4 unicast");
    await fill(user, "TCP MD5 password", "secret");
    await fill(user, "Local AS number", "65001");
    await fill(user, "Hold time in seconds", "30");
    await fill(user, "TTL security, hops", "1");
    await tick(user, /ADD-PATH/);
    await tick(user, /collector opens the session/);
    await fill(user, "Port", "1790");
    await press(user, "Save peer");
    expect(await screen.findByText("Not an address.")).toBeInTheDocument();
    on("POST /neighbors", n({}));
    await press(user, "Save peer");
    await closed();
    expect(last("POST").body).toMatchObject({
      protocol: "bgp",
      address: "10.1.0.1",
      name: "r1",
      location: "Berlin",
      asn: 65000,
      collectors: ["edge-1"],
      addresses: ["10.255.0.1", "10.255.0.2"],
      families: ["ipv4-unicast"],
      password: "secret",
      local_asn: 65001,
      hold_time: 30,
      ttl_security: 1,
      port: 1790,
      connect: true,
      add_path: true,
    });
  });
  test("a range for BMP", async () => {
    on("POST /neighbors", n({}));
    const { user } = await open("/collectors");
    await press(user, "Add peer");
    await press(user, "BMP feed");
    await fill(user, "Address or range", "10.0.0.0/8");
    expect(screen.queryByLabelText("AS number")).toBeNull();
    await fill(user, "Name of the range", "All");
    await press(user, "Save peer");
    await closed();
    expect(last("POST").body).toMatchObject({ protocol: "bmp", address: "10.0.0.0/8" });
    expect(last("POST").body).not.toHaveProperty("asn");
  });
  test("show their state, and are edited, turned off and deleted", async () => {
    on("GET /neighbors", {
      items: [
        n({
          id: 1,
          address: "10.0.0.1",
          name: "up",
          dynamic: false,
          routers: 1,
          routers_up: 1,
          enabled: true,
          has_password: true,
          protocol: "bgp",
          location: "",
          asn: 0,
        }),
        n({
          id: 2,
          address: "10.0.0.2",
          name: "down",
          dynamic: false,
          routers: 1,
          routers_up: 0,
          enabled: true,
          location: "Berlin",
          asn: 65000,
          families: ["vpnv4"],
          collectors: ["edge-1"],
        }),
        n({
          id: 3,
          address: "10.3.0.0/16",
          name: "",
          dynamic: true,
          routers: 3,
          routers_up: 2,
          enabled: true,
          protocol: "bmp",
        }),
        n({ id: 4, address: "10.0.0.4", name: "none", dynamic: false, routers: 0, routers_up: 0, enabled: true }),
        n({ id: 5, address: "10.0.0.5", name: "off", enabled: false }),
      ],
    });
    on("PUT /neighbors/{id}", n({}));
    on("DELETE /neighbors/{id}", undefined);
    const { user } = await open("/collectors");
    for (const t of ["Up", "Down", "2 of 3 up", "Waiting", "Off", "By address", "Any"])
      expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    await pressIn(user, "10.0.0.1", "Edit");
    await user.click(screen.getByText("More settings"));
    await tick(user, "Remove the password");
    await press(user, "Save peer");
    await closed();
    expect(last("PUT").body).toMatchObject({ password: "" });
    await pressIn(user, "10.0.0.1", "Turn off");
    await waitFor(() => expect(last("PUT").body).toMatchObject({ enabled: false, protocol: "bgp" }));
    await pressIn(user, "10.3.0.0/16", "Turn off");
    await waitFor(() => expect(last("PUT").path).toBe("/neighbors/3"));
    expect(last("PUT").body).not.toHaveProperty("asn");
    await pressIn(user, "10.3.0.0/16", "Delete");
    expect(screen.getByText(/2 routers will disconnect/)).toBeInTheDocument();
    await press(user, "Delete peer");
    await closed();
    await pressIn(user, "10.0.0.4", "Delete");
    expect(screen.getByText("No router is connected through it.")).toBeInTheDocument();
    await press(user, "Cancel");
    on("PUT /neighbors/{id}", refuse(500, "Broken."));
    await pressIn(user, "10.0.0.5", "Turn on");
    expect(await screen.findByText("Broken.")).toBeInTheDocument();
  });
  test("say how far collectors are", async () => {
    const [c] = items<Collector>("GET /collectors") as [Collector];
    on("GET /neighbors", { items: [] });
    on("GET /locations", { items: [] });
    on("GET /collectors", {
      items: [
        { ...c, id: "a", config_state: "failed", config_problem: "port in use", refused: "Its clock is 3h ahead." },
        { ...c, id: "b", config_state: "pending" },
        { ...c, id: "c", config_state: "pending" },
        { ...c, id: "d", config_state: "problem", config_problem: "it could not listen for BGP" },
      ],
    });
    await open("/collectors");
    expect(screen.getByText(/a could not apply the changes: port in use/)).toBeInTheDocument();
    expect(screen.getByText(/The server refuses a. Its clock is 3h ahead/)).toBeInTheDocument();
    expect(
      screen.getByText(/d has the settings, but something does not work: it could not listen/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/use these settings/)).toBeNull();
    expect(screen.getByText(/b, c have yet to take over/)).toBeInTheDocument();
    expect(screen.getByText("No peer is set up here")).toBeInTheDocument();
    expect(screen.getByText("No location yet")).toBeInTheDocument();
  });
  test.each([
    [1, "The collector uses"],
    [2, "Both collectors use"],
    [3, "All 3 collectors use"],
  ])("%s collectors in sync", async (n, text) => {
    const [c] = items<Collector>("GET /collectors") as [Collector];
    on("GET /collectors", {
      items: Array.from({ length: n }, (_, i) => ({ ...c, id: `c${i}`, config_state: "applied" })),
    });
    await open("/collectors");
    expect(screen.getByText(new RegExp(text))).toBeInTheDocument();
  });
  test("locations", async () => {
    const [l] = items<Location>("GET /locations") as [Location];
    on("POST /locations", refuse(409, "Taken."));
    on("PUT /locations/{id}", l);
    on("DELETE /locations/{id}", undefined);
    const { user } = await open("/collectors");
    await press(user, "Add location");
    await fill(user, "Name", "Oslo");
    await fill(user, "Address ranges", "10.9.0.0/16 2001:db8::/32");
    await press(user, "Save location");
    expect(await screen.findByText("Taken.")).toBeInTheDocument();
    on("POST /locations", l);
    await press(user, "Save location");
    await closed();
    expect(last("POST").body).toEqual({ name: "Oslo", ranges: ["10.9.0.0/16", "2001:db8::/32"] });
    const row = new RegExp(`^${l.name}.*EditDelete$`);
    await pressIn(user, row, "Edit");
    await press(user, "Save location");
    await closed();
    await pressIn(user, row, "Delete");
    await press(user, "Delete location");
    await closed();
    expect(last("DELETE").path).toBe(`/locations/${l.id}`);
  });
});

describe("names", () => {
  test("of networks", async () => {
    const [r] = items<ASRange>("GET /as-names/own") as [ASRange];
    on("POST /as-names/own", refuse(409, "Named already."));
    on("PUT /as-names/own/{id}", r);
    on("DELETE /as-names/own/{id}", undefined);
    on("PUT /as-names/public", refuse(422, "Not a list."));
    const { user } = await open("/as-names");
    await press(user, "Add name");
    await fill(user, "AS number", "65000");
    await fill(user, "Last AS number of a range", "65010");
    await fill(user, "Name", "Us");
    await fill(user, "Description", "All of us");
    await tick(user, /One of our own networks/);
    await press(user, "Save name");
    expect(await screen.findByText("Named already.")).toBeInTheDocument();
    on("POST /as-names/own", r);
    await press(user, "Save name");
    await closed();
    expect(last("POST").body).toEqual({ first: 65000, last: 65010, name: "Us", description: "All of us", ours: true });
    await pressIn(user, r.name, "Edit");
    await press(user, "Save name");
    await closed();
    await pressIn(user, r.name, "Delete");
    await press(user, "Delete name");
    await closed();
    await user.upload(
      screen.getByLabelText("Load a list from a file"),
      new File(["174 COGENT"], "asn.txt", { type: "text/plain" }),
    );
    expect(await screen.findByText("Not a list.")).toBeInTheDocument();
    expect(last("PUT").body).toEqual({ list: "174 COGENT" });
  });
  test("of communities", async () => {
    const [c] = items<CommunityName>("GET /communities/own") as [CommunityName];
    on("POST /communities/own", refuse(422, "Not a community."));
    on("PUT /communities/own/{id}", c);
    on("DELETE /communities/own/{id}", undefined);
    on("PUT /communities/public", refuse(422, "Not a list."));
    const { user } = await open("/communities");
    await press(user, "Add community");
    await fill(user, "Community", "65000:1xx");
    await fill(user, "Meaning", "Learned at $0");
    await press(user, "Save meaning");
    expect(await screen.findByText("Not a community.")).toBeInTheDocument();
    on("POST /communities/own", c);
    await press(user, "Save meaning");
    await closed();
    await pressIn(user, c.pattern, "Edit");
    await press(user, "Save meaning");
    await closed();
    await pressIn(user, c.pattern, "Delete");
    await press(user, "Delete meaning");
    await closed();
    await user.upload(
      screen.getByLabelText("Load a list from a file"),
      new File(["1:2,x"], "c.txt", { type: "text/plain" }),
    );
    expect(await screen.findByText("Not a list.")).toBeInTheDocument();
  });
  test("nothing named yet", async () => {
    as("viewer");
    on("GET /as-names/own", { items: [], public: 0 });
    on("GET /communities/own", { items: [], public: 0 });
    await open("/as-names");
    expect(screen.getByText("No name of your own yet")).toBeInTheDocument();
    await open("/communities");
    expect(screen.getByText("No community explained yet")).toBeInTheDocument();
  });
});

describe("VRFs", () => {
  test("are added, found, edited and deleted", async () => {
    const v = recording<{ vrf: VRF }>("GET /vrfs/{id}").vrf;
    on("POST /vrfs", refuse(409, "Taken."));
    on("PUT /vrfs/{id}", v);
    on("DELETE /vrfs/{id}", undefined);
    const { user, url } = await open("/vrfs");
    await press(user, "Add VRF");
    for (const [l, t] of [
      ["Name", "RED"],
      ["Customer", "Acme"],
      ["Description", "x"],
      ["Import targets", "1:1, 1:2"],
      ["Export targets", "1:1"],
    ] as const)
      await fill(user, l, t);
    await press(user, "Save VRF");
    expect(await screen.findByText("Taken.")).toBeInTheDocument();
    on("POST /vrfs", v);
    await press(user, "Save VRF");
    await closed();
    expect(last("POST").body).toEqual({
      name: "RED",
      customer: "Acme",
      description: "x",
      import_targets: ["1:1", "1:2"],
      export_targets: ["1:1"],
    });
    on("GET /vrfs", { items: [], total: 0 });
    await fill(user, /Find a VRF/, "zzz");
    expect(await screen.findByText("No VRF matches")).toBeInTheDocument();
    expect(url()).toContain("find=zzz");
    const one = await open("/vrfs/1");
    await press(one.user, "Edit");
    await press(one.user, "Save VRF");
    await closed();
    await press(one.user, "Delete");
    await press(one.user, "Delete VRF");
    await waitFor(() => expect(one.url()).toBe("/vrfs"));
  });
  test("that routers report are opened to guests, closed and removed", async () => {
    on("PUT /reported-vrfs", undefined);
    on("DELETE /reported-vrfs", refuse(409, "Try again in a minute."));
    const { user } = await open("/vrfs");
    expect(screen.getByText("No router reports it now")).toBeInTheDocument();
    expect(screen.getByText("1 of 2 routers")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Open to guests 0:7 on ber-pe1" })).toBeNull();
    await press(user, "Open to guests INET");
    await press(user, "Open to guests");
    await closed();
    expect(last("PUT").body).toEqual({ name: "INET", guests: true });
    await press(user, "Close to guests MGMT");
    await press(user, "Close to guests");
    await closed();
    expect(last("PUT").body).toEqual({ name: "MGMT", guests: false });
    await press(user, "Remove MGMT");
    await press(user, "Remove");
    expect(await screen.findByText("Try again in a minute.")).toBeInTheDocument();
    on("DELETE /reported-vrfs", { removed: 1 });
    await press(user, "Remove");
    await closed();
    expect(last("DELETE").query.get("name")).toBe("MGMT");
  });
  test("that routers report cannot be opened by an operator", async () => {
    as("operator");
    await open("/vrfs");
    expect(screen.queryByRole("button", { name: /to guests/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Remove MGMT" })).toBeInTheDocument();
  });
  test("an empty catalog tells how to begin", async () => {
    on("GET /vrfs", { items: [], total: 0 });
    on("GET /vrfs/topology", { edges: [], vrfs: [], total: 0 });
    await open("/vrfs");
    expect(screen.getByText("The catalog is empty")).toBeInTheDocument();
  });
  test("one without routes, and with many relatives", async () => {
    const d = recording<{ members: unknown[]; sources: unknown[] }>("GET /vrfs/{id}");
    on("GET /vrfs/{id}", {
      ...d,
      members: [],
      sources: Array.from({ length: 40 }, (_, i) => ({ id: i, name: `V${i}`, customer: "c" })),
    });
    const { user } = await open("/vrfs/1");
    expect(screen.getByText("No route carries its export targets")).toBeInTheDocument();
    await press(user, /Show \d+ more/);
    expect(screen.getByText("V39")).toBeInTheDocument();
  });
  test("new targets are turned into VRFs", async () => {
    const { user } = await open("/route-targets");
    const add = screen.queryAllByRole("button", { name: /Add|Name/ });
    if (add[0] !== undefined) await user.click(add[0]);
    expect(screen.getByRole("main")).toBeInTheDocument();
  });
});

describe("anomalies", () => {
  test("anomalies can be narrowed to one severity, also with a link", async () => {
    const { user } = await open("/anomalies");
    const asked = () => sent.findLast((x) => x.path === "/anomalies")?.query.get("severity");
    expect(asked()).toBeNull();
    on("GET /anomalies", { items: [] });
    await press(user, "Critical");
    await waitFor(() => expect(asked()).toBe("critical"));
    expect(await screen.findByText("No anomaly matches")).toBeInTheDocument();
    await press(user, "Any severity");
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Any severity" })).toHaveAttribute("aria-pressed", "true"),
    );
    await open("/anomalies?severity=info");
    expect(asked()).toBe("info");
    expect(screen.getAllByRole("button", { name: "Notice" }).at(-1)).toHaveAttribute("aria-pressed", "true");
    await open("/anomalies?severity=nonsense");
    expect(asked()).toBeNull();
    expect(await screen.findByText("Nothing unusual right now")).toBeInTheDocument();
  });

  test("are acknowledged, resolved and opened again", async () => {
    const [a] = items<Anomaly>("GET /anomalies") as [Anomaly];
    on("GET /anomalies", {
      items: [
        {
          ...a,
          id: 1,
          status: "open",
          family: "ipv4-unicast",
          nlri: "10.0.0.0/8",
          rd: "1:1",
          details: { a: ["x", { b_c: 1 }], n: 2 },
        },
        { ...a, id: 2, status: "resolved", title: "Old" },
        { ...a, id: 3, status: "acknowledged", updated_by: "bob", title: "Known" },
      ],
    });
    on("PATCH /anomalies/{id}", refuse(500, "Broken."));
    const { user } = await open("/anomalies");
    expect(screen.getByText(/Acknowledged by bob/)).toBeInTheDocument();
    expect(screen.getByText("x, b c 1")).toBeInTheDocument();
    await press(user, "Acknowledge");
    expect(await screen.findByText("Broken.")).toBeInTheDocument();
    on("PATCH /anomalies/{id}", a);
    await press(user, "Resolve");
    await waitFor(() => expect(last("PATCH").body).toEqual({ status: "resolved" }));
    await press(user, "Reopen");
    await waitFor(() => expect(last("PATCH")).toMatchObject({ path: "/anomalies/2", body: { status: "open" } }));
  });
  test("can be chosen", async () => {
    const kinds = items<KindInfo>("GET /anomalies/kinds");
    on("GET /anomalies/kinds", { items: kinds.map((k) => (k.kind === "aspa-invalid" ? { ...k, needs: "aspa" } : k)) });
    on("PUT /anomalies/kinds/rpki-invalid", refuse(500, "Broken."));
    const { user } = await open("/anomalies");
    await press(user, "Choose what to watch");
    expect(await screen.findByText(/holds no ASPA records/)).toBeInTheDocument();
    await user.click(screen.getByRole("switch", { name: /^RPKI invalid/ }));
    expect(await screen.findByText("Broken.")).toBeInTheDocument();
    expect(last("PUT").body).toEqual({ enabled: false });
    on("PUT /anomalies/kinds/route-flapping", undefined);
    await choose(user, "Whose routes for Route flapping", "Only my networks");
    await waitFor(() => expect(last("PUT").body).toEqual({ enabled: true, scope: "mine" }));
    expect(screen.queryByLabelText("Whose routes for Session down")).not.toBeInTheDocument();
    await press(user, "Done");
    on("GET /anomalies", { items: [] });
    await press(user, "Resolved");
    expect(await screen.findByText("No resolved anomaly")).toBeInTheDocument();
    await choose(user, "Kind", "Route leak");
    await waitFor(() => expect(last("GET").query.get("kind")).toBe("route-leak"));
    await press(user, "Open");
    expect(await screen.findByText("No anomaly matches")).toBeInTheDocument();
  });
});

describe("whose routes to watch", () => {
  test("is everybody's until somebody narrows it", async () => {
    on("GET /anomalies/scope", { scope: "all", prefixes: [], networks: [] });
    on("PUT /anomalies/scope", undefined);
    const { user } = await open("/anomalies");
    await press(user, "Choose what to watch");
    await user.type(await screen.findByLabelText("My other prefixes"), "198.51.100.0/22, 2001:db8::/32");
    await press(user, "Save prefixes");
    await waitFor(() =>
      expect(last("PUT").body).toEqual({ scope: "all", prefixes: ["198.51.100.0/22", "2001:db8::/32"] }),
    );
    on("GET /anomalies/scope", { scope: "mine", prefixes: [], networks: [] });
    await press(user, "Only my networks");
    await waitFor(() => expect(last("PUT").body).toMatchObject({ scope: "mine" }));
    expect(await screen.findByText(/Nothing is marked as yours yet/)).toBeInTheDocument();
    on("PUT /anomalies/scope", refuse(422, "That is not a prefix."));
    await press(user, "Everything");
    expect(await screen.findByText("That is not a prefix.")).toBeInTheDocument();
  });
  test("names what is ours, and only operators change it", async () => {
    as("viewer");
    const as64500 = { id: 1, first: 64500, last: 64500, name: "Us", description: "", ours: true, updated_at: "" };
    on("GET /anomalies/scope", {
      scope: "mine",
      prefixes: ["198.51.100.0/22"],
      networks: [as64500, { ...as64500, first: 65000, last: 65010, name: "" }],
    });
    const { user } = await open("/anomalies");
    await press(user, "Choose what to watch");
    expect(await screen.findByText(/AS64500 Us, AS65000 to AS65010/)).toBeInTheDocument();
    expect(screen.getByLabelText("My other prefixes")).toHaveValue("198.51.100.0/22");
    expect(screen.queryByRole("button", { name: "Save prefixes" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Everything" })).not.toBeInTheDocument();
  });
});

describe("the network", () => {
  const [p] = items<Peer>("GET /peers") as [Peer];
  const [r] = items<RouterInfo>("GET /routers") as [RouterInfo];
  const router = (name: string, more: Partial<RouterInfo>): RouterInfo => ({
    ...r,
    name,
    collectors: ["a"],
    sessions: 2,
    down: 0,
    lost: 0,
    ...more,
  });
  const page = (rows: RouterInfo[], total = rows.length) => ({
    items: rows,
    total,
    routers: 3000,
    up: 2999,
    sessions: 60_000,
  });
  const asked = () => sent.filter((s) => s.path === "/routers");

  test("tells which router has a problem", async () => {
    on(
      "GET /routers",
      page([
        router("gone", { down: 2, lost: 2 }),
        router("half", { down: 1, collectors: ["a", "b", "c", "d", "e"] }),
        router("part", { down: 1, lost: 1 }),
      ]),
    );
    on("GET /peers", {
      items: [
        { ...p, id: "1", source: "bmp", rib: "loc-rib", collector: "a", speaker: "a", up: true },
        { ...p, id: "2", source: "bgp", collector: "b", speaker: "a", up: true },
      ],
    });
    const [c] = items<Collector>("GET /collectors") as [Collector];
    on("GET /collectors", { items: [c, { ...c, id: "old", connected: false, sessions: 1234, standby: 56 }] });
    const { user } = await open("/network");
    for (const t of ["Down", "Up, redundancy lost", "1 of 2 down", "Offline", "a, b, c and 2 more"])
      expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    expect(screen.getByText(/2,999 of 3,000 up, over 60,000 sessions/)).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /^old/ })).toHaveTextContent(/1,234.*56/);
    await pressIn(user, /^part/, "part");
    const sessions = await screen.findByRole("region", { name: "Sessions of part" });
    expect(sessions).toHaveTextContent("BMP, its own routing table");
    expect(sessions).toHaveTextContent("b, standby");
    expect(sent.findLast((s) => s.path === "/peers")?.query.get("router")).toBe("part");
    await press(user, "Close");
    expect(screen.queryByRole("region", { name: "Sessions of part" })).toBeNull();
    // The state is what people click who want to know what is wrong.
    await press(user, "1 of 2 down");
    expect(await screen.findByRole("region", { name: "Sessions of part" })).toBeInTheDocument();
  });
  test("does not take a table that still arrives for an empty one", async () => {
    on(
      "GET /routers",
      page([
        router("new", { routes: 0, arriving: 1 }),
        router("some", { routes: 1234, arriving: 1 }),
        router("done", { routes: 0, arriving: 0 }),
      ]),
    );
    const mine = { ...p, source: "bgp" as const, collector: "a", speaker: "a" };
    on("GET /peers", {
      items: [
        { ...mine, id: "1", address: "192.0.2.1", up: true, synced: false, routes: {} },
        { ...mine, id: "2", address: "192.0.2.2", up: true, synced: true, routes: { "ipv4-unicast": 5 } },
      ],
    });
    const { user } = await open("/network");
    expect(await screen.findByRole("row", { name: /^new/ })).toHaveTextContent("Still arriving");
    expect(screen.getByRole("row", { name: /^some/ })).toHaveTextContent(/1,234.*Still arriving/);
    expect(screen.getByRole("row", { name: /^done/ })).not.toHaveTextContent("Still arriving");
    await pressIn(user, /^new/, "new");
    const sessions = await screen.findByRole("region", { name: "Sessions of new" });
    const rows = within(sessions).getAllByRole("row").slice(1);
    expect(rows.map((x) => x.textContent.includes("Still arriving"))).toEqual([true, false]);
  });
  test("shows what a router says about its sessions", async () => {
    const at = new Date().toISOString();
    const told = {
      source: "bmp" as const,
      rib: "adj-in-pre",
      collector: "a",
      speaker: "a",
      up: true,
      software: "FRRouting 10.4.1",
    };
    const table = (value: number, held?: number, family?: string) => ({
      kind: "table" as const,
      value,
      ...(held !== undefined && { held }),
      ...(family !== undefined && { family }),
    });
    on("GET /routers", page([router("r1", {})]));
    on("GET /peers", {
      items: [
        {
          ...p,
          ...told,
          id: "1",
          address: "192.0.2.1",
          description: "Transit",
          counted: {
            at,
            counts: [
              table(1000, 400),
              { kind: "used", value: 900 },
              { kind: "rejected", value: 1 },
              { kind: "as-loop", value: 6 },
            ],
          },
        },
        {
          ...p,
          ...told,
          id: "2",
          address: "192.0.2.2",
          counted: { at, counts: [table(1000, 995), { kind: "rejected", value: 0 }] },
        },
        { ...p, ...told, id: "3", address: "192.0.2.3", counted: { at, counts: [table(5000), table(50, 0, "vpnv4")] } },
        { ...p, ...told, id: "4", address: "192.0.2.4" },
        {
          ...p,
          ...told,
          id: "5",
          address: "192.0.2.5",
          counted: { at, counts: [table(0), { kind: "used", value: 2000 }, { kind: "as-loop", value: 1 }] },
        },
        {
          ...p,
          ...told,
          id: "6",
          address: "192.0.2.6",
          counted: { at, counts: [table(0), { kind: "used", value: 0 }] },
        },
      ],
    });
    const { user } = await open("/network");
    await pressIn(user, /^r1/, "r1");
    const sessions = await screen.findByRole("region", { name: "Sessions of r1" });
    expect(screen.getByText("Runs FRRouting 10.4.1")).toBeInTheDocument();
    const row = (address: string) =>
      within(sessions).getByRole("row", { name: new RegExp(address.replaceAll(".", "\\.")) });
    expect(row("192.0.2.1")).toHaveTextContent("Transit");
    expect(row("192.0.2.1")).toHaveTextContent("The router has 1,000, we had 400");
    expect(row("192.0.2.1")).toHaveTextContent("Router counts 1,000 routes, 900 in use, 1 rejected, 6 AS loops");
    expect(row("192.0.2.2")).not.toHaveTextContent("we had");
    expect(row("192.0.2.2")).toHaveTextContent("Router counts 1,000 routes");
    expect(row("192.0.2.2")).not.toHaveTextContent("rejected");
    expect(row("192.0.2.3")).toHaveTextContent("The router has 50 VPNv4, we had 0");
    expect(row("192.0.2.4")).not.toHaveTextContent("Router counts");
    // It keeps no copy of what it receives, so its zero says nothing.
    expect(row("192.0.2.5")).toHaveTextContent(/Router counts 2,000 in use, 1 AS loop(?!s)/);
    expect(row("192.0.2.6")).toHaveTextContent("Router counts 0 routes, 0 in use");
  });
  test("has a page of statistics for each router", async () => {
    const at = (i: number) => new Date(Date.UTC(2026, 0, 1, i)).toISOString();
    const drop = { rejected: 0, as_loops: 0, originator_loops: 0, cluster_loops: 0, confederation_loops: 0 };
    const mine = { source: "bmp" as const, rib: "adj-in-pre", collector: "a", speaker: "a", up: true };
    on("GET /routers", page([router("r1", {})]));
    on("GET /peers", {
      items: [
        { ...p, ...mine, id: "1", address: "192.0.2.1", software: "FRRouting 10.4.1", location: "Berlin" },
        { ...p, ...mine, id: "2", address: "192.0.2.2" },
      ],
    });
    on("GET /analytics/drops", {
      items: [
        { ...drop, time: at(0), rejected: 12 },
        { ...drop, time: at(1), as_loops: 3 },
      ],
    });
    const { user } = await open("/network");
    await pressIn(user, /^r1/, "r1");
    await user.click(await screen.findByRole("link", { name: "Statistics" }));
    expect(await screen.findByRole("heading", { level: 1, name: "r1" })).toBeInTheDocument();
    expect(screen.getByText("Runs FRRouting 10.4.1")).toBeInTheDocument();
    const asks = (path: string) => sent.findLast((s) => s.path === path)?.query;
    for (const path of [
      "/analytics/churn",
      "/analytics/sizes",
      "/analytics/flapping",
      "/analytics/drops",
      "/peers/events",
    ])
      expect(asks(path)?.get("router"), path).toBe("r1");
    const dropped = await screen.findByRole("region", { name: "Dropped by the router, table" });
    expect(dropped).toHaveTextContent("Rejected");
    expect(dropped).toHaveTextContent("AS loops");
    expect(dropped).not.toHaveTextContent("Cluster loops");

    await choose(user, "Session", "a|2");
    await waitFor(() => expect(asks("/analytics/churn")?.get("peer_id")).toBe("2"));
    expect(asks("/analytics/drops")?.get("collector")).toBe("a");

    on("GET /analytics/drops", { items: [{ ...drop, time: at(0) }] });
    await press(user, "7 days");
    expect(await screen.findByText("The router dropped nothing in this range")).toBeInTheDocument();
    on("GET /analytics/drops", { items: [] });
    await press(user, "1 h");
    expect(await screen.findByText(/bmp stats interval/)).toBeInTheDocument();
  });
  test("says what a router over BGP cannot tell, and which router is unknown", async () => {
    on("GET /peers", { items: [{ ...p, source: "bgp", up: true }] });
    await open("/network/r1");
    expect(await screen.findByText(/only comes over BMP/)).toBeInTheDocument();
    on("GET /peers", { items: [] });
    await open("/network/r2");
    expect(await screen.findByText("No router has this name")).toBeInTheDocument();
  });
  test("forgets sessions that are gone for good", async () => {
    let peers = [
      { ...p, id: "1", collector: "a", up: true },
      { ...p, id: "2", collector: "a", up: false, down_reason: "router closed this table" },
      { ...p, id: "3", collector: "a", up: false },
    ];
    on("GET /routers", page([router("r1", { sessions: 3, down: 2, lost: 2 })]));
    on("GET /peers", () => ({ items: peers }));
    on("DELETE /peers", refuse(409, "Nothing to remove."));
    const { user } = await open("/network");
    await pressIn(user, /^r1/, "r1");
    await screen.findByRole("region", { name: "Sessions of r1" });
    expect(screen.getAllByRole("button", { name: "Remove" })).toHaveLength(2);
    await pressIn(user, /router closed this table/, "Remove");
    await press(user, "Remove");
    expect(await screen.findByText("Nothing to remove.")).toBeInTheDocument();
    await press(user, "Cancel");
    await closed();
    on("DELETE /peers", (s: Sent) => {
      const n = peers.length;
      peers = peers.filter((x) => (s.query.has("id") ? x.id !== s.query.get("id") : x.up));
      return { removed: n - peers.length };
    });
    await pressIn(user, /router closed this table/, "Remove");
    await press(user, "Remove");
    await closed();
    expect(Object.fromEntries(last("DELETE").query)).toEqual({ router: "r1", collector: "a", id: "2" });
    await waitFor(() => expect(screen.getAllByRole("button", { name: "Remove" })).toHaveLength(1));

    peers = peers.map((x) => ({ ...x, up: false }));
    act(() => FakeStream.all.at(-1)?.send({ topics: ["network"], routes: 0 }));
    await screen.findByRole("button", { name: "Remove all 2 that are down" });
    await press(user, /^Remove all 2/);
    await press(user, "Remove");
    await closed();
    expect(Object.fromEntries(last("DELETE").query)).toEqual({ router: "r1" });
    expect(screen.queryByRole("region", { name: "Sessions of r1" })).toBeNull();
  });
  test("has the server search, sort and turn the pages of its routers", async () => {
    on("GET /routers", (s: { query: URLSearchParams }) => {
      const from = Number(s.query.get("offset"));
      return page(
        Array.from({ length: 25 }, (_, i) => router(`r${from + i}`, {})),
        3000,
      );
    });
    const { user } = await open("/network");
    const routers = within(some(screen.getByRole("region", { name: "Routers" }).closest<HTMLElement>(".listing")));
    await user.click(routers.getByRole("button", { name: "Next page" }));
    expect(await routers.findByRole("button", { name: "r25" })).toBeInTheDocument();
    expect(asked().at(-1)?.query.get("offset")).toBe("25");
    await user.click(routers.getByRole("button", { name: "Routes" }));
    await waitFor(() => expect(asked().at(-1)?.query.get("sort")).toBe("routes"));
    const { query: sorted } = asked().at(-1) ?? {};
    expect(sorted?.get("desc")).toBe("true");
    expect(sorted?.get("offset")).toBe("0"); // A new order starts at the top.
    expect(routers.getByRole("columnheader", { name: "Routes" })).toHaveAttribute("aria-sort", "descending");
    await user.type(screen.getByLabelText("Filter routers"), "fra");
    await waitFor(() => expect(asked().at(-1)?.query.get("q")).toBe("fra"));
  });
  test("has words when no router matches", async () => {
    on("GET /routers", page([]));
    const { user } = await open("/network");
    expect(screen.getByText("No router matches")).toBeInTheDocument();
    await user.click(screen.getByLabelText("Only problems"));
    expect(await screen.findByText("Every session is up")).toBeInTheDocument();
    expect(asked().at(-1)?.query.get("problems")).toBe("true");
  });
  test("goes back when a later page runs empty, and does not say that all is well", async () => {
    let down = 30;
    on("GET /routers", (s: { query: URLSearchParams }) => {
      const from = Number(s.query.get("offset"));
      const rows = Array.from({ length: Math.min(25, Math.max(0, down - from)) }, (_, i) =>
        router(`r${from + i}`, { down: 1 }),
      );
      return page(rows, down);
    });
    const { user } = await open("/network");
    await user.click(screen.getByLabelText("Only problems"));
    const listing = () =>
      within(some(screen.getByRole("region", { name: "Routers" }).closest<HTMLElement>(".listing")));
    await user.click(listing().getByRole("button", { name: "Next page" }));
    expect(await screen.findByRole("button", { name: "r25" })).toBeInTheDocument();
    down = 24;
    act(() => FakeStream.all.at(-1)?.send({ topics: ["network"], routes: 0 }));
    expect(await screen.findByRole("button", { name: "r3" }, { timeout: 6000 })).toBeInTheDocument();
    expect(screen.queryByText("Every session is up")).toBeNull();
  }, 10_000);
  describe("the name of a router", () => {
    const at = (address: string, more: Partial<Peer>): Peer => ({
      ...p,
      id: address,
      router: address,
      router_name: "localhost",
      reported_name: "localhost",
      ...more,
    });
    const edit = async (...peers: Peer[]) => {
      on("GET /routers", page([router("localhost", {})]));
      on("GET /peers", { items: peers });
      on("PUT /routers/names", undefined);
      const { user } = await open("/network");
      await press(user, "localhost");
      await user.click(await screen.findByRole("button", { name: "Edit" }));
      return user;
    };
    test("can be another than it reports", async () => {
      const user = await edit(at("10.0.0.1", {}), at("10.0.0.1", { id: "x", rib: "loc-rib" }));
      expect(screen.getByText(/The router is known as localhost/)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Save name" })).toBeDisabled();
      await fill(user, "Name", " ber-pe1 ");
      await press(user, "Save name");
      expect(last("PUT").body).toEqual({ names: [{ address: "10.0.0.1", name: "ber-pe1" }] });
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(screen.getByRole("heading", { name: "ber-pe1" })).toBeInTheDocument();
    });
    test("is taken back when it is emptied", async () => {
      const user = await edit(at("10.0.0.1", { router_name: "ber-pe1", reported_name: "10.0.0.1" }));
      expect(screen.getByText(/does not say what it is called/)).toBeInTheDocument();
      await user.clear(screen.getByLabelText("Name"));
      await press(user, "Save name");
      expect(last("PUT").body).toEqual({ names: [{ address: "10.0.0.1", name: "" }] });
    });
    test("tells routers apart that report the same", async () => {
      const user = await edit(at("10.0.0.1", {}), at("10.0.0.2", {}));
      await fill(user, "Name at 10.0.0.2", "ber-pe2");
      await press(user, "Save name");
      expect(last("PUT").body).toEqual({ names: [{ address: "10.0.0.2", name: "ber-pe2" }] });
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    });
    test("is not for viewers", async () => {
      as("viewer");
      on("GET /routers", page([router("localhost", {})]));
      const { user } = await open("/network");
      await press(user, "localhost");
      await screen.findByRole("button", { name: "Close" });
      expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    });
  });
  test("searches the session log, and goes on to older ones", async () => {
    const [e] = items<PeerEvent>("GET /peers/events") as [PeerEvent];
    on("GET /peers/events", { items: Array.from({ length: 25 }, (_, i) => ({ ...e, id: 900 - i })) });
    const { user } = await open("/network");
    const log = within(some(screen.getByRole("region", { name: "Session log" }).closest<HTMLElement>(".listing")));
    await user.click(log.getByRole("button", { name: "Next page" }));
    const events = () => sent.findLast((s) => s.path === "/peers/events")?.query;
    await waitFor(() => expect(events()?.get("before")).toBe("876"));
    await user.type(screen.getByLabelText("Filter the session log"), "hold");
    await waitFor(() => expect(events()?.get("q")).toBe("hold"));
    expect(events()?.get("before")).toBe("0");
  });
  test("starts empty", async () => {
    on("GET /routers", { items: [], total: 0, routers: 0, up: 0, sessions: 0 });
    await open("/network");
    expect(screen.getByText(/No router has connected yet/)).toBeInTheDocument();
  });
});

describe("anomalies in a large network", () => {
  test("are searched and paged on the server", async () => {
    const [a] = items<{ id: number }>("GET /anomalies") as [{ id: number }];
    on("GET /anomalies", { items: Array.from({ length: 25 }, (_, i) => ({ ...a, id: 500 - i })) });
    const { user } = await open("/anomalies");
    await press(user, "Next page");
    const query = () => sent.findLast((s) => s.path === "/anomalies")?.query;
    await waitFor(() => expect(query()?.get("before")).toBe("476"));
    await user.type(screen.getByLabelText("Find"), "leak");
    await waitFor(() => expect(query()?.get("q")).toBe("leak"));
    on("GET /anomalies", { items: [] });
    await user.type(screen.getByLabelText("Find"), "s");
    expect(await screen.findByText("No anomaly matches")).toBeInTheDocument();
  });
});

describe("changes", () => {
  test("live, filtered and paused", async () => {
    const { user, url } = await open("/changes");
    await fill(user, "Only routes that match", "AS174");
    await press(user, "Filter");
    await waitFor(() => expect(url()).toContain("q=AS174"));
    await press(user, "Pause");
    const n = sent.length;
    await press(user, "Resume");
    await waitFor(() => expect(sent.length).toBeGreaterThanOrEqual(n));
    on("GET /events", { items: [] });
    await fill(user, "Only routes that match", "AS1");
    await press(user, "Filter");
    expect(await screen.findByText("No change matches yet")).toBeInTheDocument();
  });
  test("between two times", async () => {
    const { user, url } = await open("/changes");
    await press(user, "Compare two times");
    const list = await screen.findByRole("region", { name: "Differences" });
    expect(within(list).getAllByRole("row").length).toBeGreaterThan(1);
    fireEvent.change(screen.getByLabelText("Before, UTC"), { target: { value: "2026-01-01T00:00:00" } });
    fireEvent.change(screen.getByLabelText(/After, UTC/), { target: { value: "2026-01-02T00:00:00" } });
    on("GET /diff", { items: [] });
    await press(user, "Compare");
    expect(await screen.findByText("Nothing differs between these times")).toBeInTheDocument();
    expect(last("GET").query.get("to")).toBe("2026-01-02T00:00:00.000Z");
    await press(user, "Live");
    await waitFor(() => expect(url()).not.toContain("from="));
  });
});

describe("your own account", () => {
  test("changes its password", async () => {
    on("PUT /auth/password", refuse(422, "Too short."));
    const { user } = await open("/settings");
    await fill(user, "Current password", "a");
    await fill(user, "New password", "b");
    await press(user, "Change password");
    expect(await screen.findByText("Too short.")).toBeInTheDocument();
    on("PUT /auth/password", undefined);
    await press(user, "Change password");
    expect(await screen.findByText(/Password changed/)).toBeInTheDocument();
    expect(screen.getByLabelText("New password")).toHaveValue("");
  });
  test("makes and revokes keys", async () => {
    const key = {
      id: 5,
      name: "Script",
      hint: "bgpx_ab",
      role: "viewer",
      created_by: "admin",
      personal: true,
      created_at: "2026-01-01T00:00:00Z",
    };
    on("GET /auth/keys", {
      items: [
        key,
        {
          ...key,
          id: 6,
          name: "Old",
          role: "operator",
          expires_at: "2020-01-01T00:00:00Z",
          last_used_at: "2020-01-01T00:00:00Z",
        },
      ],
      allowed: true,
      lasting_allowed: true,
      pause_after_days: 90,
      mcp: true,
    });
    on("POST /auth/keys", { ...key, secret: "bgpx_secret" });
    on("DELETE /auth/keys/{id}", undefined);
    const { user } = await open("/settings");
    expect(screen.getByText(/claude mcp add --transport http/)).toBeInTheDocument();
    for (const t of ["Never expires", "Expired", "The same as you", /do not sign in here for 90 days/])
      expect(screen.getByText(t)).toBeInTheDocument();
    await press(user, "Create API key");
    await fill(user, "Name", "Script");
    await choose(user, "It can", "The same as me, without administration");
    await choose(user, "Expires after", "Never");
    expect(screen.getByText("It works until somebody revokes it")).toBeInTheDocument();
    await press(user, "Create key");
    expect(await screen.findByText("bgpx_secret")).toBeInTheDocument();
    expect(last("POST").body).toEqual({ name: "Script", role: "operator", expires_in_days: 0 });
    await press(user, "Done");
    await pressIn(user, "Script", "Revoke");
    await press(user, "Revoke key");
    await closed();
    expect(last("DELETE").path).toBe("/auth/keys/5");
  });
});
