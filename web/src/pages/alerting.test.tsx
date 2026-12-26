import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { AlertDestination, AlertLogEntry, Maintenance, Monitor, Rule } from "../lib/api";
import { as, choose, closed, fill, open, press, pressIn, tick } from "../test/page";
import { last, on, recording, refuse, type Sent, sent } from "../test/server";
import { describeRule } from "./Alerts";
import { describe as describeMonitor } from "./Monitors";

const target: AlertDestination = {
  id: 7,
  name: "Chat",
  kind: "webhook",
  summary: "hooks.example.net",
  created_at: "2026-01-01T00:00:00Z",
};
const rule = (more: Partial<Rule> = {}) =>
  ({ ...recording<{ items: Rule[] }>("GET /alerts/rules").items[0], ...more }) as Rule;

describe("alert rules", () => {
  test("say what they select", () => {
    expect(describeRule({ source: "anomaly", selector: {} })).toBe("every event");
    expect(
      describeRule({
        source: "anomaly",
        selector: {
          events: ["open", "resolved"],
          kinds: ["a"],
          min_severity: "warning",
          monitors: [1, 2],
          routers: ["r1"],
          query: "AS1",
        },
      }),
    ).toBe("open or resolved, kinds a, at least warning, from 2 monitors, on r1, matching AS1");
  });
  test("about anomalies", async () => {
    on("GET /alerts/destinations", { items: [target] });
    on("POST /alerts/rules", refuse(422, "A rule has this name."));
    const { user } = await open("/alerts");
    await press(user, "Add rule");
    await fill(user, "Name", "Hijacks");
    await tick(user, "open");
    await tick(user, "Route leak");
    await tick(user, "Origin change");
    await tick(user, "Origin change");
    await tick(user, "Peer loses routes");
    await tick(user, /Example public/);
    await tick(user, /Example public/);
    await choose(user, "Lowest severity", "Warning");
    await press(user, "Save rule");
    expect(await screen.findByRole("alert")).toHaveTextContent("A rule has this name.");
    on("POST /alerts/rules", rule());
    await press(user, "Save rule");
    await closed();
    expect(last("POST").body).toMatchObject({
      name: "Hijacks",
      source: "anomaly",
      destination_id: 7,
      enabled: true,
      selector: { events: ["open"], kinds: ["route-leak"], min_severity: "warning", monitors: [expect.any(Number)] },
    });
  });
  test("about routes, changed, paused and deleted", async () => {
    const mine = rule({
      id: 3,
      name: "Watch",
      source: "route",
      selector: { query: "AS1", routers: ["r1"] },
      enabled: true,
      destination_id: 7,
      last_error: "refused",
      failures: 4,
    });
    on("GET /alerts/rules", { items: [mine, rule({ id: 4, name: "Off", enabled: false })] });
    on("GET /alerts/destinations", { items: [target] });
    on("PUT /alerts/rules/{id}", mine);
    on("DELETE /alerts/rules/{id}", undefined);
    const { user } = await open("/alerts");
    expect(screen.getByText("Failing, 4 in a row")).toBeInTheDocument();
    await pressIn(user, /^Watch/, "Edit");
    await choose(user, "Watch", "Router sessions");
    await choose(user, "Watch", "Route changes");
    await fill(user, "Routers", "r1, r2");
    await fill(user, "Routes that match", "within:10.0.0.0/8");
    await choose(user, "Send to", "This page only");
    await press(user, "Save rule");
    await closed();
    expect(last("PUT")).toMatchObject({
      path: "/alerts/rules/3",
      body: { selector: { routers: ["r1", "r2"], query: "within:10.0.0.0/8" } },
    });
    expect(last("PUT").body).not.toHaveProperty("destination_id");
    await pressIn(user, /^Watch/, "Pause");
    await waitFor(() => expect(last("PUT").body).toMatchObject({ enabled: false, destination_id: 7 }));
    await pressIn(user, "Off", "Resume");
    await pressIn(user, /^Watch/, "Delete");
    await tick(user, /Also clear its alerts/);
    await press(user, "Delete rule");
    await closed();
    expect(last("DELETE").path).toBe("/alerts/rules/3");
    expect(last("DELETE").query.get("clear")).toBe("false");
  });
  test("say where monitors come from when there is none", async () => {
    on("GET /monitors", { items: [] });
    const { user } = await open("/alerts");
    await press(user, "Add rule");
    expect(await screen.findByText(/There is no monitor yet/)).toBeInTheDocument();
  });
  test("say so when pausing fails", async () => {
    on("PUT /alerts/rules/{id}", refuse(409, "Somebody else changed it."));
    const { user } = await open("/alerts");
    await press(user, "Pause");
    expect(await screen.findByText("Somebody else changed it.")).toBeInTheDocument();
    await press(user, "Delete");
    await press(user, "Cancel");
    await closed();
  });
});

describe("destinations", () => {
  test("show the secret once", async () => {
    on("POST /alerts/destinations", { ...target, secret: "s3cret" });
    const { user } = await open("/alerts");
    await press(user, "Add destination");
    await fill(user, "Name", "Hook");
    await fill(user, "URL", "https://hooks.example.net/x");
    await fill(user, "Bearer token, if it needs one", "abc");
    await press(user, "Add destination");
    expect(await screen.findByText("s3cret")).toBeInTheDocument();
    expect(last("POST").body).toEqual({
      name: "Hook",
      kind: "webhook",
      format: "json",
      url: "https://hooks.example.net/x",
      token: "abc",
    });
    await press(user, "Done");
    await closed();
  });
  test("for PagerDuty and Kafka", async () => {
    on("POST /alerts/destinations", target);
    const { user } = await open("/alerts");
    await press(user, "Add destination");
    await fill(user, "Name", "Pager");
    await choose(user, "Receiver", "PagerDuty");
    expect(screen.queryByLabelText("URL")).toBeNull();
    await fill(user, "Integration key", "k");
    await press(user, "Add destination");
    expect(await screen.findByText("Destination added.")).toBeInTheDocument();
    expect(last("POST").body).toEqual({ name: "Pager", kind: "webhook", format: "pagerduty", token: "k" });
    await press(user, "Close");
    on("POST /alerts/destinations", refuse(422, "No brokers are set."));
    await press(user, "Add destination");
    await fill(user, "Name", "Bus");
    await choose(user, "Type", "Kafka topic");
    await fill(user, "Topic", "bgp");
    await press(user, "Add destination");
    expect(await screen.findByText("No brokers are set.")).toBeInTheDocument();
    expect(last("POST").body).toEqual({ name: "Bus", kind: "kafka", topic: "bgp" });
  });
  test("are tested and deleted", async () => {
    on("GET /alerts/destinations", { items: [target, { ...target, id: 8, name: "Bus", kind: "kafka" }] });
    on("POST /alerts/destinations/{id}/test", { delivered: true });
    on("DELETE /alerts/destinations/{id}", undefined);
    const { user } = await open("/alerts");
    await pressIn(user, "Chat", "Send test");
    expect(await screen.findByText("Test event delivered.")).toBeInTheDocument();
    on("POST /alerts/destinations/{id}/test", { delivered: false });
    await pressIn(user, "Chat", "Send test");
    expect(await screen.findByText(/unknown error/)).toBeInTheDocument();
    on("POST /alerts/destinations/{id}/test", refuse(500, "Oops."));
    await pressIn(user, "Bus", "Send test");
    expect(await screen.findByText("Oops.")).toBeInTheDocument();
    await pressIn(user, "Bus", "Delete");
    await press(user, "Delete destination");
    await closed();
    expect(last("DELETE").path).toBe("/alerts/destinations/8");
  });
});

describe("the live list", () => {
  test("groups what fired together", async () => {
    const [a] = recording<{ items: AlertLogEntry[] }>("GET /alerts/log").items as [AlertLogEntry];
    on("GET /alerts/log", {
      items: [
        { ...a, id: 1, title: "Many", count: 12, time: new Date(Date.now() + 60_000).toISOString() },
        { ...a, id: 2, status: "resolved", title: "Gone", count: 1 },
        { ...a, id: 3, status: "event", count: 1 },
      ],
    });
    const { user } = await open("/alerts");
    expect(screen.getAllByText("Over").length).toBeGreaterThan(0);
    await press(user, /and 11 more like it/);
    expect(await screen.findByRole("dialog", { name: "12 alerts within a minute" })).toBeInTheDocument();
    await press(user, "Close");
    await closed();
  });
  test("can be cleared, one alert, one rule or all", async () => {
    const [a] = recording<{ items: AlertLogEntry[] }>("GET /alerts/log").items as [AlertLogEntry];
    let all = [
      { ...a, id: 9, rule_id: 1, rule: "Watch", title: "New", count: 1 },
      { ...a, id: 8, rule_id: 77, rule: "firehose", title: "Old", count: 1 },
      { ...a, id: 7, rule_id: 77, rule: "firehose", title: "Older", count: 1 },
    ];
    on("GET /alerts/rules", { items: [rule({ id: 1, name: "Watch" })] });
    on("GET /alerts/log", (s: Sent) => {
      const of = Number(s.query.get("rule") ?? 0);
      return { items: all.filter((x) => of === 0 || x.rule_id === of) };
    });
    on("DELETE /alerts/log/{id}", () => {
      all = all.filter((x) => x.id !== 9);
    });
    on("DELETE /alerts/log", refuse(500, "Oops."));
    const { user } = await open("/alerts");
    await pressIn(user, /New/, "Clear");
    await waitFor(() => expect(screen.queryByText("New")).toBeNull());
    expect(last("DELETE").path).toBe("/alerts/log/9");

    await choose(user, "Show alerts of", "firehose, deleted");
    await waitFor(() => expect(sent.some((s) => s.query.get("rule") === "77")).toBe(true));
    await screen.findByText("Older");
    await press(user, "Clear all");
    expect(await screen.findByRole("dialog", { name: "Clear the alerts of firehose?" })).toBeInTheDocument();
    await press(user, "Clear alerts");
    expect(await screen.findByText("Oops.")).toBeInTheDocument();
    on("DELETE /alerts/log", () => {
      all = [];
      return { cleared: 2 };
    });
    await press(user, "Clear alerts");
    await closed();
    expect(Object.fromEntries(last("DELETE").query)).toEqual({ until: "8", rule: "77" });
    expect(await screen.findByText("No alert so far")).toBeInTheDocument();
    await choose(user, "Show alerts of", "Every rule");
    expect(screen.queryByRole("button", { name: "Clear all" })).toBeNull();
  });
  test("only operators clear it", async () => {
    as("viewer");
    await open("/alerts");
    expect(screen.queryByRole("button", { name: /^Clear/ })).toBeNull();
  });
  test("is empty at first", async () => {
    on("GET /alerts/log", { items: [] });
    await open("/alerts");
    expect(screen.getByText("No alert so far")).toBeInTheDocument();
  });
  test("viewers read only, and learn who can add more", async () => {
    as("viewer");
    on("GET /alerts/rules", { items: [] });
    await open("/alerts");
    expect(screen.getByText("No rule yet")).toBeInTheDocument();
    expect(screen.getByText("An administrator can add one.")).toBeInTheDocument();
  });
});

describe("maintenance", () => {
  const hour = (n: number) => new Date(Date.now() + n * 3_600_000).toISOString();
  const work = (id: number, name: string, from: number, to: number, more: Partial<Maintenance> = {}): Maintenance => ({
    id,
    name,
    starts_at: hour(from),
    ends_at: hour(to),
    routers: [],
    locations: [],
    created_by: "ada",
    ...more,
  });
  test("is planned for routers and locations", async () => {
    on("POST /maintenance", refuse(422, "The end is before the start."));
    const peer = recording<{ items: { router_name: string }[] }>("GET /peers").items[0]?.router_name ?? "";
    on("GET /search/suggestions", { items: [{ kind: "router", term: `router:${peer}`, name: peer, hint: "" }] });
    const { user } = await open("/alerts");
    await press(user, "Plan maintenance");
    await fill(user, "Name", "Line card");
    await fill(user, "Start, UTC", "2027-01-01T10:00").catch(() => undefined);
    await fill(user, "Routers", peer);
    await fill(user, "Routers", "new-router{Enter}{Enter}");
    await fill(user, "Locations", "Berlin");
    await press(user, "Save maintenance");
    expect(await screen.findByText("The end is before the start.")).toBeInTheDocument();
    await press(user, "Remove new-router");
    on("POST /maintenance", work(1, "Line card", 0, 1));
    await press(user, "Save maintenance");
    await closed();
    expect(last("POST").body).toMatchObject({ name: "Line card", routers: [peer], locations: ["Berlin"] });
  });
  test("shows its state, and can be changed and deleted", async () => {
    on("GET /maintenance", {
      items: [
        work(1, "Past", -3, -2),
        work(2, "Now", -1, 1, { routers: ["a", "b", "c", "d", "e"], reference: "CHG1" }),
        work(3, "Soon", 1, 2, { locations: ["Berlin"] }),
      ],
    });
    on("PUT /maintenance/{id}", work(3, "Soon", 1, 2));
    on("DELETE /maintenance/{id}", undefined);
    const { user } = await open("/alerts");
    for (const t of ["Over", "Alerts wait", "Planned", "CHG1", "a, b, c, d and 1 more", "The whole network"])
      expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    await pressIn(user, "Soon", "Edit");
    await fill(user, "Name", "Later");
    await press(user, "Save maintenance");
    await closed();
    expect(last("PUT")).toMatchObject({ path: "/maintenance/3", body: { name: "Later", locations: ["Berlin"] } });
    await pressIn(user, "Now", "Delete");
    await press(user, "Delete maintenance");
    await closed();
    expect(last("DELETE").path).toBe("/maintenance/2");
  });
});

describe("monitors", () => {
  const all = () => recording<{ items: Monitor[] }>("GET /monitors").items;
  test("measure a threshold before they are saved", async () => {
    on("POST /monitors/measure", {
      items: [
        { subject: "r1", value: 900 },
        { subject: "r2", value: 10 },
      ],
    });
    on("POST /monitors", all()[0]);
    const { user } = await open("/monitors");
    await press(user, /routes/i);
    await press(user, "Measure now");
    expect(await screen.findByText("From 10 (r2) to 900 (r1) across 2")).toBeInTheDocument();
    on("POST /monitors/measure", { items: [{ subject: "", value: 5 }] });
    await press(user, "Measure now");
    expect(await screen.findByText("All together: 5")).toBeInTheDocument();
    on("POST /monitors/measure", { items: [] });
    await press(user, "Measure now");
    expect(await screen.findByText("Nothing matches now.")).toBeInTheDocument();
    on("POST /monitors/measure", refuse(422, "Unknown term."));
    await press(user, "Measure now");
    expect(await screen.findByText("Unknown term.")).toBeInTheDocument();
    await fill(user, "Name", "Loss");
    for (const [label, v] of [
      ["Lower than", "5"],
      ["Higher than", "9"],
      ["Drops by %", "20"],
      ["Rises by %", "30"],
      ["Within minutes", "15"],
      ["Lasts minutes", "2"],
    ] as const)
      await fill(user, label, v);
    await press(user, "Save monitor");
    await closed();
    expect(last("POST").body).toMatchObject({
      name: "Loss",
      kind: "threshold",
      config: { below: 5, above: 9, drops_percent: 20, rises_percent: 30, window_minutes: 15, for_minutes: 2 },
    });
  });
  test("watch attributes, policy and prefixes", async () => {
    on("POST /monitors", all()[0]);
    on("GET /sources", { sources: [], policy: { enabled: [], ranges: [], allow_private: false } });
    const { user } = await open("/monitors");
    const start = (title: string) => user.click(screen.getByRole("button", { name: new RegExp(title) }));
    await start("AS path or origin of routes");
    await fill(user, "Routes", "AS1");
    await tick(user, "Next hop");
    await tick(user, "AS path");
    await fill(user, "On at least this many routers", "3");
    await press(user, "Save monitor");
    await closed();
    expect(last("POST").body).toMatchObject({ kind: "change", config: { query: "AS1", min_routers: 3 } });
    await start("Wrong attributes");
    await fill(user, "Routes", "AS1");
    await fill(user, "Must match", "community:1:2");
    await press(user, "Save monitor");
    await closed();
    expect(last("POST").body).toMatchObject({ kind: "expect", config: { query: "AS1", must: "community:1:2" } });
    await start("Hijack or leak");
    expect(screen.getByText(/RIS Live and RIPEstat are off/)).toBeInTheDocument();
    await fill(user, "My prefixes", "198.51.100.0/22, 2001:db8::/32");
    await fill(user, "AS numbers that may announce them", "AS65000 65001");
    await fill(user, "Upstreams that may carry them", "174");
    await fill(user, "Visible to at least %", "80");
    await press(user, "Save monitor");
    await closed();
    expect(last("POST").body).toMatchObject({
      kind: "public",
      config: {
        prefixes: ["198.51.100.0/22", "2001:db8::/32"],
        origins: [65000, 65001],
        upstreams: [174],
        min_vantage_points: 3,
        min_visibility: 80,
      },
    });
  });
  test("follow what a network announces", async () => {
    on("POST /monitors", all()[0]);
    on("GET /sources", { sources: [], policy: { enabled: ["ris-live"], ranges: [], allow_private: false } });
    const { user } = await open("/monitors");
    await user.click(screen.getByRole("button", { name: /My prefixes appear or disappear/ }));
    expect(screen.getByText(/^RIPEstat is off/)).toBeInTheDocument();
    expect(screen.getByLabelText("My prefixes")).toBeRequired();
    await fill(user, "My AS numbers", "AS65000");
    expect(screen.getByLabelText("My prefixes")).not.toBeRequired();
    await press(user, "Save monitor");
    await closed();
    expect(last("POST").body).toMatchObject({
      kind: "public",
      config: { networks: [65000], prefixes: [], min_visibility: 50, min_vantage_points: 3 },
    });
  });
  test("say which networks they follow", () => {
    const of = (config: Monitor["config"]) => describeMonitor({ kind: "public", config });
    expect(of({ networks: [65000, 65001], min_visibility: 50 })).toBe(
      "every prefix of AS65000, AS65001, seen by 50% or more",
    );
    expect(of({ networks: [65000], prefixes: ["2001:db8::/32"] })).toBe("2001:db8::/32 of AS65000");
  });
  test("are edited, paused and deleted", async () => {
    const [a, b, c, d] = all() as [Monitor, Monitor, Monitor, Monitor];
    on("GET /monitors", {
      items: [
        { ...a, enabled: false },
        { ...b, last_error: "No data" },
        { ...c, open: 0 },
        { ...d, open: 0, last_run: undefined },
      ],
    });
    on("PUT /monitors/{id}", a);
    on("DELETE /monitors/{id}", undefined);
    const { user } = await open("/monitors");
    for (const t of ["Paused", "Cannot check", "All fine", "Starting", "Not yet"])
      expect(screen.getByText(t)).toBeInTheDocument();
    await pressIn(user, a.name, "Resume");
    await waitFor(() => expect(last("PUT").body).toMatchObject({ enabled: true }));
    await pressIn(user, a.name, "Edit");
    await choose(user, "Severity", "Notice");
    await press(user, "Save monitor");
    await closed();
    expect(last("PUT").body).toMatchObject({ severity: "info", enabled: false });
    await pressIn(user, a.name, "Delete");
    await press(user, "Delete monitor");
    await closed();
    on("PUT /monitors/{id}", refuse(500, "Broken."));
    await pressIn(user, a.name, "Resume");
    expect(await screen.findByText("Broken.")).toBeInTheDocument();
  });
  test("viewers are told who can add one", async () => {
    as("viewer");
    on("GET /monitors", { items: [] });
    await open("/monitors");
    expect(screen.getByText("An operator can add one.")).toBeInTheDocument();
  });
});

describe("one monitor", () => {
  const id = (kind: Monitor["kind"]) =>
    recording<{ items: Monitor[] }>("GET /monitors").items.find((m) => m.kind === kind)?.id ?? 0;
  test("shows how the world saw a prefix", async () => {
    const at = (m: number) => new Date(Date.UTC(2026, 0, 1, 10, m)).toISOString();
    on("GET /monitors/{id}/updates", {
      marks: [
        { time: at(0), announced: 3, withdrawn: 0, origins: [13335, 666] },
        { time: at(5), announced: 0, withdrawn: 2, origins: [] },
      ],
      items: [
        {
          time: at(0),
          prefix: "1.1.1.0/24",
          collector: "rrc00.ripe.net",
          peer: "10.0.0.1",
          peer_as: 3333,
          path: [3333, 666],
          withdrawn: false,
        },
        {
          time: at(5),
          prefix: "1.1.1.0/24",
          collector: "rrc01.ripe.net",
          peer: "10.0.0.2",
          peer_as: 3334,
          path: [],
          withdrawn: true,
        },
      ],
    });
    on("GET /monitors/{id}/values", {
      items: [
        { time: at(0), subject: "", value: 98 },
        { time: at(5), subject: "", value: 60 },
      ],
    });
    const { user } = await open(`/monitors/${id("public")}`);
    expect(await screen.findByText("Changes in the world")).toBeInTheDocument();
    expect(screen.getByText(/666/, { selector: ".critical" })).toBeInTheDocument();
    expect(
      within(screen.getByRole("region", { name: "Public route changes" })).getByText("Withdrawn"),
    ).toBeInTheDocument();
    await press(user, "7 days");
    await waitFor(() => expect(last("GET").query.get("hours")).toBe("168"));
  });
  test("lists its findings", async () => {
    const m = id("threshold");
    const base = {
      kind: "monitor",
      severity: "critical",
      first_seen: "2026-01-01T00:00:00Z",
      last_seen: "2026-01-01T00:00:00Z",
      occurrences: 1,
      details: { monitor_id: m },
    };
    on("GET /anomalies", {
      items: [
        { ...base, id: 1, status: "open", title: "Peer loses routes: r1" },
        { ...base, id: 2, status: "resolved", title: "x" },
        { ...base, id: 3, severity: "warning", status: "acknowledged", title: "y" },
      ],
    });
    await open(`/monitors/${m}`);
    const list = await screen.findByRole("region", { name: "Findings" });
    for (const t of ["Open", "Over", "Acknowledged", "r1"]) expect(within(list).getByText(t)).toBeInTheDocument();
  });
  test("that does not exist, or has not measured", async () => {
    on("GET /monitors/{id}/values", { items: [] });
    await open(`/monitors/${id("threshold")}`);
    expect(screen.getByText("Nothing measured yet")).toBeInTheDocument();
    await open("/monitors/99999");
    expect(screen.getByText("This monitor does not exist")).toBeInTheDocument();
  });
});
