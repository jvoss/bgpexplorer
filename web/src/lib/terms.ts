import { terms } from "./scope";

export type RoutingTable = "global" | "vpn";

/** What people can search for, with an example of each. */
export const HELP: [example: string, what: string][] = [
  ["10.1.2.3", "Longest match for an address"],
  ["within:10.0.0.0/8", "Everything inside a prefix"],
  ["covering:10.1.2.0/24", "Everything that contains a prefix"],
  ["AS65000", "AS anywhere in the path"],
  ["origin:65000", "Originated by an AS"],
  ['path:"^65000_65001_"', "Regular expression over the path"],
  ["rt:65000:100", "Route target"],
  ["vrf:NAME", "Routes a VRF imports"],
  ["location:Berlin", "Every router at a location"],
  ["router:pe1 rib:loc-rib", "One router, one table"],
  ["table:global", "Outside every VPN, also table:vpn and table:evpn"],
  ["table:evpn 10.60.1.0/24", "IP prefix in EVPN"],
  ["type:5 vni:50001", "EVPN route type and VNI. Type 5 carries IP prefixes"],
  ["00:50:56:aa:bb:cc", "MAC address"],
  ["med:>100 localpref:200", "Compare numbers. Also pathlen, aigp and mobility"],
  ["attr:otc", "Routes with an attribute: med, atomic, cluster, pmsi, sid, tunnel and more"],
  ["attr:other", "Routes with an attribute that has no field of its own"],
  ["attr:99=dead", "Attribute by type number, with bytes its value contains"],
  ["aggregator:65000", "Also originator, encap, rmac, gw and code:igp"],
];

/** The keys of the examples, for people who may not ask the server for suggestions. */
export const KEYS = HELP.flatMap(([example, hint]) => {
  const key = /^[a-z]+:/.exec(example)?.[0];
  return key === undefined || example.includes(" ") ? [] : [{ kind: "key" as const, term: key, name: key, hint }];
}).filter((k, i, all) => all.findIndex((x) => x.term === k.term) === i);

export const drop = (q: string, index: number): string =>
  terms(q)
    .filter((_, i) => i !== index)
    .join(" ");

export function add(q: string, term: string): string {
  const all = terms(q);
  const added = terms(term).filter((t) => !all.includes(t));
  return [...all, ...added].join(" ");
}

export const namesTable = (term: string): boolean => /^table:/i.test(term);

/** The routing table that a search is about, if it is one of the two that hold everything. */
export function tableOf(q: string): RoutingTable | undefined {
  const value = terms(q).find(namesTable)?.slice("table:".length).toLowerCase();
  return value === "global" || value === "vpn" ? value : undefined;
}

export const setTable = (q: string, t: RoutingTable | undefined): string =>
  [...terms(q).filter((x) => !namesTable(x)), ...(t === undefined ? [] : [`table:${t}`])].join(" ");

export interface Run {
  /** One network, or a set or confederation in its brackets. */
  text: string;
  times: number;
}

/** Reads an AS path as networks. Those that repeat to look farther away are counted. */
export function runs(path: string): Run[] {
  const out: Run[] = [];
  for (const text of path.match(/\{[^}]*\}|\([^)]*\)|\[[^\]]*\]|\S+/g) ?? []) {
    const last = out.at(-1);
    if (last?.text === text) last.times++;
    else out.push({ text, times: 1 });
  }
  return out;
}
