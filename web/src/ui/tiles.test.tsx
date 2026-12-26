import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import { count } from "../lib/format";
import { open, press } from "../test/page";
import { last, on, recording, refuse, sent } from "../test/server";
import { some } from "../test/some";
import { filled, held } from "./Tiles";

interface Churn {
  items: { time: string; announces: number; withdraws: number }[];
}
const size = (time: string, family: string, routes: number) => ({ time, family, routes });
const tile = (name: string) => within(screen.getByRole("region", { name }));

test("numbers are added up", () => {
  expect(held([size("1", "a", 5), size("1", "b", 6), size("2", "a", 7), size("2", "b", 5)])).toEqual({
    now: 12,
    difference: 1,
    line: [11, 12],
    times: ["1", "2"],
  });
  const from = Date.parse("2026-01-01T00:00:00Z");
  expect(
    filled([{ time: "2026-01-01T00:02:10Z", changes: 4, routers: 1 }], from, 60_000 * 4, 4).map((p) => p.changes),
  ).toEqual([0, 0, 4, 0]);
});

describe("charts above the changes", () => {
  test("cover the whole network", async () => {
    const { items } = recording<Churn>("GET /analytics/churn");
    on("GET /analytics/sizes", {
      items: [size("2026-01-01T00:00:00Z", "a", 1000), size("2026-01-01T00:01:00Z", "a", 1214)],
    });
    on("GET /analytics/flapping", {
      items: [
        {
          changes: 53,
          family: "ipv4-unicast",
          nlri: "20.1.0.0/24",
          last: "2026-01-01T00:00:00Z",
          peers: 1,
          withdraws: 0,
        },
        {
          changes: 9,
          family: "l2vpn-evpn",
          nlri: "[2]:x",
          rd: "1:1",
          last: "2026-01-01T00:00:00Z",
          peers: 1,
          withdraws: 0,
        },
        {
          changes: 8,
          family: "vpnv4",
          nlri: "10.0.0.0/24",
          rd: "1:1",
          last: "2026-01-01T00:00:00Z",
          peers: 1,
          withdraws: 0,
        },
        {
          changes: 7,
          family: "vpnv4",
          nlri: "10.9.0.0/24",
          rd: "1:1",
          last: "2026-01-01T00:00:00Z",
          peers: 1,
          withdraws: 0,
        },
      ],
    });
    const { user, url } = await open("/changes");
    expect(screen.getByText("Whole network")).toBeInTheDocument();
    const sum = items.reduce((n, p) => n + p.announces, 0);
    expect(tile("Announced").getByText(count(sum))).toBeInTheDocument();
    expect(tile("Routes held").getByText("1,214")).toBeInTheDocument();
    expect(tile("Routes held").getByText("+214 in 1 hour")).toBeInTheDocument();
    const most = tile("Changing most");
    expect(most.queryByText("10.9.0.0/24")).toBeNull();
    expect(most.getByRole("link", { name: "[2]:x" })).toHaveAttribute("href", expect.stringMatching(/^\/history\?/));
    await press(user, "7 days");
    await waitFor(() => expect(last("GET").path).toMatch(/analytics/));
    expect(sent.findLast((s) => s.path === "/analytics/flapping")?.query.get("hours")).toBe("168");
    expect(
      await most.findByText("+214 in 7 days").catch(() => tile("Routes held").getByText("+214 in 7 days")),
    ).toBeInTheDocument();
    await user.click(tile("Changing most").getByRole("link", { name: "20.1.0.0/24" }));
    await waitFor(() => expect(url()).toBe("/changes?q=family%3Aipv4-unicast+prefix%3A20.1.0.0%2F24"));
  });
  test("give way to one that can follow a filter", async () => {
    const now = Date.now();
    on("GET /routes/history", {
      marks: [{ time: new Date(now - 90_000).toISOString(), changes: 7, routers: 2 }],
      moments: [],
    });
    await open("/changes?q=AS174");
    expect(tile("Changes that match").getByText("7")).toBeInTheDocument();
    expect(sent.some((s) => s.path.startsWith("/analytics/"))).toBe(false);
    expect(some(sent.find((s) => s.path === "/routes/history")).query.get("q")).toBe("AS174");
    expect(screen.queryByText("Whole network")).toBeNull();
  });
  test("fail one by one, and do not call nothing zero", async () => {
    on("GET /analytics/churn", { items: [] });
    on("GET /analytics/sizes", refuse(500, "Broken."));
    await open("/changes");
    expect(tile("Announced").getByText("Nothing recorded in this time.")).toBeInTheDocument();
    expect(await tile("Routes held").findByRole("button", { name: "Try again" })).toBeInTheDocument();
    expect(tile("Changing most").getAllByRole("link").length).toBeGreaterThan(0);
  });
  test("are not there while two times are compared", async () => {
    await open("/changes?from=2026-01-01T00:00:00Z");
    expect(screen.queryByRole("region", { name: "Announced" })).toBeNull();
  });
});
