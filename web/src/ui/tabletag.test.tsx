import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Found, ListedRoute } from "../lib/api";
import { as, open } from "../test/page";
import { on, recording } from "../test/server";
import { some } from "../test/some";
import { type Tables, tablesOf } from "./TableTag";

const nlri = "10.0.0.0/24";
const rd = "65000:1";
const cases: [string, Tables, object[]][] = [
  ["global", { family: "ipv4-unicast", nlri }, [{ kind: "global", name: "Global" }]],
  [
    "a VRF that a router reports",
    { family: "ipv4-labeled", nlri, peer_rd: "65000:9" },
    [{ kind: "reported", name: "VRF", rd: "65000:9" }],
  ],
  [
    "a VRF that a router names",
    { family: "ipv4-unicast", nlri, peer_rd: "0:5", tables: ["AS1050"], vrfs: [], vrf_count: 0 },
    [{ kind: "reported", name: "VRF", rd: "0:5", tables: ["AS1050"] }],
  ],
  [
    "the same, when the catalog knows it",
    { family: "ipv4-unicast", nlri, peer_rd: "65000:9", vrfs: ["a"], vrf_count: 1 },
    [{ kind: "vrf", name: "a", rd: "65000:9" }],
  ],
  [
    "both in one row",
    { family: "ipv4-unicast", nlri, global: true, peer_rds: ["65000:9", "65000:8"], vrfs: [], vrf_count: 0 },
    [
      { kind: "global", name: "Global" },
      { kind: "reported", name: "VRF", rd: "65000:9, 65000:8" },
    ],
  ],
  [
    "only VRFs in a row of destinations",
    { family: "ipv4-unicast", nlri, global: false, peer_rds: ["65000:9"], vrfs: [], vrf_count: 0 },
    [{ kind: "reported", name: "VRF", rd: "65000:9" }],
  ],
  [
    "many VRFs",
    { family: "vpnv4", nlri, rd, vrfs: ["a", "b", "c"], vrf_count: 9 },
    [{ kind: "vrf", name: "a", rd, more: 8, others: ["b", "c"] }],
  ],
  ["no VRF", { family: "vpnv6", nlri, rd, vrfs: [], vrf_count: 0 }, [{ kind: "none", name: "No VRF known", rd }]],
  [
    "a prefix in EVPN",
    { family: "l2vpn-evpn", nlri: "[5]:[0]:[24]:[10.0.0.0]", rd, vrfs: [], vrf_count: 0 },
    [{ kind: "none", name: "No VRF known", rd }],
  ],
  [
    "a host in EVPN",
    { family: "l2vpn-evpn", nlri: "[2]:[0]:[48]:[00:00:00:00:00:01]", rd, vrfs: [], vrf_count: 0 },
    [{ kind: "l2", name: "EVPN", rd }],
  ],
  ["VPLS", { family: "l2vpn-vpls", nlri, rd, vrfs: [], vrf_count: 0 }, [{ kind: "l2", name: "VPLS", rd }]],
  ["an answer without VRFs", { family: "vpnv4", nlri, rd }, [{ kind: "vpn", name: "VPN", rd }]],
  ["a withdrawal", { family: "vpnv4", nlri, rd, vrfs: [] }, [{ kind: "vpn", name: "VPN", rd }]],
];

describe("the routing table of a route", () => {
  test.each(cases)("%s", (_, of, want) => expect(tablesOf(of)).toEqual(want));

  const [one] = recording<{ items: Found[] }>("VPN destinations").items;
  const list = (...items: Partial<Found>[]) =>
    on("GET /routes/destinations", { items: items.map((d) => ({ ...some(one), ...d })) });
  test("is in the list of destinations", async () => {
    list(
      { family: "vpnv4", nlri: "10.1.0.0/24", rd, vrfs: ["ACME", "OTHER"], vrf_count: 5 },
      { family: "vpnv4", nlri: "10.2.0.0/24", rd, vrfs: [], vrf_count: 0 },
    );
    await open("/search?q=table:vpn");
    const [first, second] = screen.getAllByRole("row").slice(1);
    const row = within(some(first));
    expect(row.getByRole("link", { name: "ACME" })).toHaveAttribute("href", "/search?q=vrf%3AACME");
    expect(row.getByText("+4 more")).toHaveAttribute("title", "OTHER and 3 more");
    expect(row.getByText(`RD ${rd}`)).toBeInTheDocument();
    expect(within(some(second)).getByTitle("No VRF of the catalog imports its route targets.")).toHaveTextContent(
      "No VRF known",
    );
  });
  test("names the VRF first that was searched for", async () => {
    list(
      { family: "vpnv4", nlri: "10.1.0.0/24", rd, vrfs: ["ACME", "OTHER"], vrf_count: 2 },
      { family: "vpnv4", nlri: "10.2.0.0/24", rd, vrfs: ["ACME", "BLUE", "CORP"], vrf_count: 30 },
    );
    await open("/search?q=within:10.0.0.0/8 vrf:other");
    const [first, second] = screen.getAllByRole("row").slice(1);
    expect(within(some(first)).getByRole("link", { name: "OTHER" })).toBeInTheDocument();
    expect(within(some(first)).getByText("+1 more")).toHaveAttribute("title", "ACME");
    // The answer names a few of many, and the one that was asked for is among the rest.
    expect(within(some(second)).getByRole("link", { name: "other" })).toBeInTheDocument();
    expect(within(some(second)).getByText("+29 more")).toHaveAttribute("title", "ACME, BLUE, CORP and 26 more");
  });
  test("leads to a VRF that only routers know", async () => {
    list({
      family: "ipv4-unicast",
      nlri: "1.1.1.0/24",
      global: false,
      peer_rds: ["0:5"],
      tables: ["AS1050"],
      vrfs: [],
      vrf_count: 0,
    });
    await open("/search?q=1.1.1.1 table:vpn");
    expect(screen.getByRole("link", { name: "AS1050" })).toHaveAttribute("href", "/search?q=vrf%3AAS1050");
  });
  test("has no link for people who may not search", async () => {
    as("limited", { vrfs: ["RED"] });
    await open("/reach?address=10.0.0.1&vrf=RED");
    await waitFor(() => expect(screen.queryByRole("link", { name: "RED" })).toBeNull());
  });
  test("is in the list of changes", async () => {
    const [change] = recording<{ items: ListedRoute[] }>("GET /events").items;
    on("GET /events", { items: [{ ...some(change), family: "vpnv4", rd, vrfs: ["ACME"], vrf_count: 1 }] });
    await open("/changes");
    expect(within(screen.getByRole("region", { name: "Changes" })).getByText("ACME")).toBeInTheDocument();
  });
});
