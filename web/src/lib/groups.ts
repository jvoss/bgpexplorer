import type { Fleet, Route, Summary } from "./api";

/** How the routers of a destination are put together. */
export type Grouping = "location" | "path" | "router" | "map";

/** One path and exit that some routers have in common. */
export interface Way {
  path: number;
  exit: number;
  routers: Summary[];
}

export interface Group {
  key: string;
  name: string;
  routers: Summary[];
  /** The most used first. */
  ways: Way[];
}

/** Stands for the exit of routers that use a path besides another one. */
export const SHARED = -1;

export const NOWHERE = "No location";

function ways(routers: Summary[]): Way[] {
  const found = new Map<string, Way>();
  for (const r of routers) {
    const way = found.get(`${r.path} ${r.exit}`);
    if (way === undefined) found.set(`${r.path} ${r.exit}`, { path: r.path, exit: r.exit, routers: [r] });
    else way.routers.push(r);
  }
  return [...found.values()].toSorted((a, b) => b.routers.length - a.routers.length);
}

/** The start of a name that several routers can share: fra of fra-edge1. */
const start = (name: string): string => /^([a-z][a-z0-9]*)[-_.]/i.exec(name)?.[1]?.toLowerCase() ?? "";

/** Whether anybody has said where routers stand. */
export const located = (f: Fleet): boolean => f.routers.some((r) => r.location !== "");

/** Groups by the start of the names, or nothing where that would tell little. */
export function guess(f: Fleet): Group[] | undefined {
  const found = Map.groupBy(f.routers, (r) => start(r.router));
  const without = found.get("")?.length ?? 0;
  const telling = found.size > 1 && found.size < f.routers.length && without * 5 <= f.routers.length;
  return telling ? sorted([...found].map(([name, rs]) => group(name || "Other names", rs))) : undefined;
}

const group = (name: string, routers: Summary[]): Group => ({ key: name, name, routers, ways: ways(routers) });

const names = new Intl.Collator("en", { numeric: true });
/** Those with a problem or without agreement are what people look for. Nowhere is no place, so it comes last. */
function sorted(gs: Group[]): Group[] {
  const rank = (g: Group) =>
    g.name === NOWHERE ? 3 : g.routers.some((r) => r.trouble !== undefined || !r.up) ? 0 : g.ways.length > 1 ? 1 : 2;
  return gs.toSorted((a, b) => rank(a) - rank(b) || names.compare(a.name, b.name));
}

export const byLocation = (f: Fleet): Group[] =>
  sorted([...Map.groupBy(f.routers, (r) => r.location)].map(([name, rs]) => group(name || NOWHERE, rs)));

/** Names a path in an address of the page. Its place in the list changes while routes move. */
export function pathId(r: Route): string {
  const parts = [r.nlri, r.rd, r.as_path, r.local_pref, r.med, r.origin, r.communities, r.large_communities];
  let h = 5381;
  for (const c of JSON.stringify([...parts, r.ext_communities, r.labels])) h = (h * 33 + (c.codePointAt(0) ?? 0)) >>> 0;
  return h.toString(36);
}

/** The routers by the path they use, the most used first, and those without a route last. */
export function byPath(f: Fleet): Group[] {
  const groups = f.paths.map((p, n) => {
    const rs = f.routers.filter((r) => r.path === n || (r.also ?? []).some((u) => u.path === n));
    // Which way a router leaves is known for the first of its paths only.
    const [first, besides] = [rs.filter((r) => r.path === n), rs.filter((r) => r.path !== n)];
    const all = [...ways(first), ...(besides.length === 0 ? [] : [{ path: n, exit: SHARED, routers: besides }])];
    return { key: pathId(p.route), name: p.route.as_path, routers: rs, ways: all };
  });
  const without = f.routers.filter((r) => r.path < 0);
  return without.length === 0 ? groups : [...groups, group("none", without)];
}

/** Whether every path starts inside the network, so that an AS path tells nothing. */
export const inside = (f: Fleet): boolean => f.paths.length > 0 && f.paths.every((p) => p.route.as_path === "");
