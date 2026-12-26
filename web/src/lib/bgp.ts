import type { Exit, Place, Route, View, Fleet } from "./api";
import { type Label, plainLabel } from "./asnames";

export const FAMILIES: Record<string, string> = {
  "ipv4-unicast": "IPv4 unicast",
  "ipv6-unicast": "IPv6 unicast",
  "ipv4-labeled": "IPv4 labeled",
  "ipv6-labeled": "IPv6 labeled",
  vpnv4: "VPNv4",
  vpnv6: "VPNv6",
  "l2vpn-evpn": "EVPN",
  "l2vpn-vpls": "VPLS",
};
export const familyName = (f: string): string => FAMILIES[f] ?? f;

export const RIBS: Record<Route["rib"], { name: string; help: string }> = {
  "adj-in-pre": { name: "Adj-RIB-In", help: "What the neighbor sent, before import policy" },
  "adj-in-post": { name: "Adj-RIB-In, after policy", help: "What the import policy accepted" },
  "loc-rib": { name: "Loc-RIB", help: "What the router selected for itself" },
  "adj-out-pre": { name: "Adj-RIB-Out", help: "What the router would send, before export policy" },
  "adj-out-post": { name: "Adj-RIB-Out, after policy", help: "What the router sends to the neighbor" },
};

/** Names the view a route came from. A plain BGP session shows a router's own choice. */
export const viewName = (r: Pick<Route, "source" | "rib">): string =>
  r.source === "bgp" ? "BGP session" : `BMP ${RIBS[r.rib].name}`;

export const BASIS: Record<View["basis"], { name: string; help: string }> = {
  "loc-rib": { name: "Reported", help: "The router reported its own routing table over BMP" },
  advertised: { name: "Advertised", help: "The router advertised its best path to the collector over BGP" },
  estimated: {
    name: "Estimated",
    help: "Computed from what the router received. Local policy and IGP cost are not visible",
  },
  none: { name: "No route", help: "The router has not shown a route to this destination" },
};

const EVPN_TYPES: Record<number, string> = {
  1: "Ethernet auto-discovery",
  2: "MAC/IP advertisement",
  3: "Inclusive multicast",
  4: "Ethernet segment",
  5: "IP prefix",
};
/** Writes EVPN routes for IP prefixes and hosts the way people say them. */
export function routeName(nlri: string): string {
  const prefix = /^\[5\]:\[\d+\]:\[(\d+)\]:\[(.+)\]$/.exec(nlri);
  if (prefix !== null) return `${prefix[2] ?? ""}/${prefix[1] ?? ""}`;
  const host = /^\[2\]:\[\d+\]:\[48\]:\[([^\]]+)\](?::\[\d+\]:\[(.+)\])?$/.exec(nlri);
  if (host === null) return nlri;
  return host[2] === undefined ? (host[1] ?? nlri) : `${host[2]} (${host[1] ?? ""})`;
}

export const evpnType = (t: number): string => EVPN_TYPES[t] ?? `EVPN type ${t}`;

const COMMUNITIES: Record<string, string> = {
  "no-export": "Must not leave this AS or confederation",
  "no-advertise": "Must not be advertised to any peer",
  "no-export-subconfed": "Must not leave this member AS",
  "no-peer": "Should not be advertised to bilateral peers",
  blackhole: "Asks neighbors to discard the traffic",
  "graceful-shutdown": "The path is about to go away, prefer others",
  "llgr-stale": "Kept beyond a restart, the path may be outdated",
  "no-llgr": "Must not be kept beyond a restart",
};
export const communityHelp = (c: string): string | undefined => COMMUNITIES[c.toLowerCase()];

export const ORIGINS: Record<string, string> = {
  igp: "Originated by a network statement or IGP",
  egp: "Learned from EGP, a protocol no longer in use",
  incomplete: "Redistributed from another protocol",
};

export const RPKI: Record<string, { name: string; tone: Tone }> = {
  valid: { name: "RPKI valid", tone: "good" },
  invalid: { name: "RPKI invalid", tone: "critical" },
  "not-found": { name: "No ROA", tone: "neutral" },
  unknown: { name: "RPKI not loaded", tone: "neutral" },
};

export type Tone = "good" | "warning" | "serious" | "critical" | "neutral" | "info";

export const KINDS: Record<string, { name: string; help: string }> = {
  "origin-change": { name: "Origin change", help: "A prefix is announced by an AS that did not announce it before" },
  "sub-prefix-origin": { name: "More specific origin", help: "Another AS announces part of a known prefix" },
  "rpki-invalid": { name: "RPKI invalid", help: "A route authorization forbids this origin or length" },
  "route-leak": {
    name: "Route leak",
    help: "A smaller network appears between two of the largest ones in the AS path. Those reach each other directly, so it probably passed on routes by mistake",
  },
  "filter-hygiene": { name: "Filtering", help: "Private, reserved or overly long prefixes or AS numbers" },
  "route-flapping": { name: "Route flapping", help: "A route keeps changing" },
  "attribute-churn": {
    name: "Noisy updates",
    help: "A route keeps changing communities, MED or any other attribute, while its AS path and next hop stay the same",
  },
  "update-storm": { name: "Update storm", help: "A session sends far more updates than usual" },
  "mass-withdrawal": { name: "Mass withdrawal", help: "A session lost much of its table" },
  "table-growth": { name: "Table growth", help: "A session's table grew sharply" },
  "default-route-lost": { name: "Default route lost", help: "A router withdrew its default route" },
  "mac-flapping": { name: "MAC flapping", help: "A MAC address keeps moving between VTEPs" },
  "duplicate-ip": { name: "Duplicate IP", help: "Several MAC addresses claim one IP address" },
  "customer-leak": { name: "Customer leak", help: "One distinguisher exports route targets of different customers" },
  "unknown-route-target": { name: "Unknown route target", help: "No VRF in the catalog uses this route target" },
  monitor: { name: "Your monitors", help: "A condition from the Monitors page" },
  "egress-shift": { name: "Egress shift", help: "Routers moved most of their routes to another egress router at once" },
  "egress-down": { name: "Egress down", help: "Routers still use a next hop on a router whose sessions are gone" },
  "location-outlier": {
    name: "Unusual exit location",
    help: "A router sends most traffic out at another location than the others next to it. For networks that want one exit for each location",
  },
  "own-prefix-invalid": { name: "Your prefix is RPKI invalid", help: "Others may drop a prefix that you announce" },
  "own-prefix-uncovered": { name: "Your prefix lost its ROA", help: "A ROA protected this prefix and is gone" },
  "aspa-invalid": {
    name: "AS path does not fit (ASPA)",
    help: "Networks can publish who their providers are, and this AS path goes through one that is not on such a list. Either a network passed on a route by mistake, or its neighbor's list is out of date",
  },
  "unassigned-space": { name: "Unassigned addresses", help: "A route to addresses that no registry has given out" },
  "session-down": { name: "Session down", help: "A monitored session ended" },
  "session-flapping": { name: "Session flapping", help: "A session keeps resetting" },
  "collector-offline": { name: "Collector offline", help: "A collector stopped reporting" },
};
/** How the kinds are sorted for people who choose what to watch. */
export const KIND_GROUPS: [title: string, kinds: string[]][] = [
  [
    "Internet routing",
    [
      "origin-change",
      "sub-prefix-origin",
      "rpki-invalid",
      "route-leak",
      "aspa-invalid",
      "unassigned-space",
      "filter-hygiene",
    ],
  ],
  ["Your own prefixes", ["own-prefix-invalid", "own-prefix-uncovered"]],
  [
    "Inside the network",
    ["egress-shift", "egress-down", "location-outlier", "default-route-lost", "mass-withdrawal", "table-growth"],
  ],
  [
    "Stability",
    ["route-flapping", "attribute-churn", "update-storm", "session-down", "session-flapping", "collector-offline"],
  ],
  ["VPN and EVPN", ["customer-leak", "unknown-route-target", "duplicate-ip", "mac-flapping"]],
];
/** Why a kind stays quiet. */
export const NEEDS: Record<string, string> = {
  rpki: "Quiet, because no RPKI data is loaded",
  aspa: "Quiet, because the RPKI data holds no ASPA records",
  unassigned: "Quiet, because no list of unassigned addresses is loaded",
};
export const kindName = (k: string): string => KINDS[k]?.name ?? k;

const V4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(\/\d{1,2})?$/;

/** Tells whether text is an IP address or prefix. The server validates it. */
export function isDestination(text: string): boolean {
  const t = text.trim();
  if (V4.test(t)) return true;
  const [a, bits, extra] = t.split("/");
  if (a === undefined || extra !== undefined || (bits !== undefined && !/^\d{1,3}$/.test(bits))) return false;
  return /^[0-9a-f:.]+$/i.test(a) && (a.includes("::") ? a.split(":").length <= 9 : a.split(":").length === 8);
}

export const exitKey = (e: Exit): string =>
  e.leaves !== undefined ? `egress|${e.router ?? ""}` : [e.kind, e.router, e.next_hop, e.neighbor_as].join("|");

/** The AS numbers that a set of exits mentions. */
export const neighbors = (exits: Exit[]): number[] =>
  exits.flatMap((e) => (e.leaves ?? [e]).map((x) => x.neighbor_as ?? 0));

/** Names an exit in a few words. */
export function exitName(e: Exit, as: Label = plainLabel): string {
  if (e.leaves !== undefined) return e.router ?? "Unknown router";
  switch (e.kind) {
    case "neighbor":
      return as(e.neighbor_as ?? 0);
    case "local":
      return e.router ?? "Local";
    case "unresolved":
      return e.next_hop ?? "Next hop not reported";
    case "loop":
      return "Forwarding loop";
    case "no-route":
      return "No route";
  }
}

export function exitHelp(e: Exit, as: Label = plainLabel): string {
  if (e.leaves !== undefined) {
    const to = [...new Set(e.leaves.filter((x) => x.kind === "neighbor").map((x) => as(x.neighbor_as ?? 0)))];
    if (to.length === 0) return "ends here, the router originates the route";
    return `hands over to ${to.slice(0, 3).join(", ")}${to.length > 3 ? ` and ${to.length - 3} more` : ""}`;
  }
  const at = e.router ?? "a router";
  switch (e.kind) {
    case "neighbor":
      return `leaves at ${at}${e.next_hop === undefined ? "" : `, next hop ${e.next_hop}`}`;
    case "local":
      return "ends here, the router originates the route";
    case "unresolved":
      return e.next_hop === undefined
        ? `last seen at ${at}, which reports no next hop`
        : `last seen at ${at}. No peered router owns this next hop`;
    case "loop":
      return `comes back to ${at}`;
    case "no-route":
      return e.router === undefined ? "nothing to follow" : `${at} has no route to pass it on`;
  }
}

/** Tells in one sentence what happens to a router's traffic. */
export function follow(v: Pick<View, "trail" | "exit">, as: Label = plainLabel): string {
  const hops = v.trail.slice(1).map((h) => h.router);
  const goes = hops.length === 0 ? "Traffic" : `Traffic goes to ${hops.join(", then ")} and`;
  switch (v.exit.kind) {
    case "neighbor":
      return `${goes} leaves to ${exitName(v.exit, as)}.`;
    case "local":
      return `${goes} stays there, because the router originates the route.`;
    case "unresolved":
      return `${goes} is sent to ${exitName(v.exit, as)}. No peered router owns that next hop, so the way beyond is not visible.`;
    case "loop":
      return `${goes} comes back to ${v.exit.router ?? "a router it already passed"}. This is a forwarding loop.`;
    case "no-route":
      return `${goes} is dropped, because ${v.exit.router ?? "the router"} has no route.`;
  }
}

/** Groups exits by the router they are on, to show how traffic crosses the network itself. */
export function byEgress(f: Fleet): Fleet {
  const exits: Place[] = [];
  const at = f.exits.map((e) => {
    if ((e.kind !== "neighbor" && e.kind !== "local") || e.router === undefined) return exits.push(e) - 1;
    const i = exits.findIndex((x) => x.leaves !== undefined && x.router === e.router);
    const same = exits[i];
    if (same === undefined) return exits.push({ kind: "local", router: e.router, routers: e.routers, leaves: [e] }) - 1;
    exits[i] = { ...same, routers: same.routers + e.routers, leaves: [...(same.leaves ?? []), e] };
    return i;
  });
  const order = exits.map((_, i) => i).toSorted((a, b) => (exits[b]?.routers ?? 0) - (exits[a]?.routers ?? 0));
  const move = (i: number): number => order.indexOf(at[i] ?? 0);
  return {
    ...f,
    exits: order.flatMap((i) => exits[i] ?? []),
    routers: f.routers.map((r) => ({ ...r, exit: move(r.exit) })),
    paths: f.paths.map((p) => ({ ...p, exits: [...new Set(p.exits.map(move))] })),
  };
}

type Attribute = Exclude<keyof Route, "community_meanings">;
export const COMPARED: [Attribute, string][] = [
  ["next_hop", "Next hop"],
  ["as_path", "AS path"],
  ["local_pref", "Local preference"],
  ["med", "MED"],
  ["origin", "Origin"],
  ["communities", "Communities"],
  ["large_communities", "Large communities"],
  ["ext_communities", "Extended communities"],
  ["route_targets", "Route targets"],
  ["labels", "Labels"],
  ["mac_mobility", "MAC mobility"],
  ["originator_id", "Originator"],
  ["cluster_list", "Cluster list"],
  ["aggregator", "Aggregator"],
  ["atomic_aggregate", "Atomic aggregate"],
  ["aigp", "AIGP"],
  ["encapsulation", "Encapsulation"],
  ["router_mac", "Router MAC"],
  ["gateway", "Gateway"],
  ["pmsi_tunnel", "Multicast tunnel"],
  ["prefix_sid", "Prefix SID"],
  ["other_attributes", "Other attributes"],
];

export interface Difference {
  name: string;
  from: string;
  to: string;
}

/** One attribute as text. An empty one is not there. */
export function valueOf(r: Route, key: Attribute): string {
  const v = r[key];
  return Array.isArray(v)
    ? v.map((x) => (typeof x === "object" ? `${x.name ?? `type ${x.type}`} ${x.raw}` : String(x))).join(" ")
    : String(v ?? "");
}

/** Lists the attributes that differ between two versions of a route. */
export function differences(a: Route, b: Route): Difference[] {
  return COMPARED.flatMap(([key, name]) => {
    const from = valueOf(a, key) || "none";
    const to = valueOf(b, key) || "none";
    return from === to ? [] : [{ name, from, to }];
  });
}
