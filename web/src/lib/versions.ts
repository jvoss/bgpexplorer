import type { ListedRoute, Route } from "./api";
import { type Difference, differences } from "./bgp";

/** A field that differs. Lists say what went and what came, because the rest is the same. */
export type Field = Difference & { gone?: string[]; came?: string[] };

export interface Version {
  id: string;
  /** When the last of its routers changed. */
  time: string;
  kind: "first" | "changed" | "again" | "withdrawn" | "back";
  /** For how long it had been the way it was before, in milliseconds. */
  lasted: number | undefined;
  fields: Field[];
  /** Whether the version before is loaded. Without it, nothing can be said to differ. */
  known: boolean;
  routers: string[];
  /** The route after the change, as the first of the routers had it. */
  route: ListedRoute;
}

/** Changes this close together, and the same, are one event in the network. */
const TOGETHER = 10_000;

const LISTS = {
  Communities: "communities",
  "Large communities": "large_communities",
  "Extended communities": "ext_communities",
  "Route targets": "route_targets",
} as const;

export function fields(from: Route, to: Route): Field[] {
  return differences(from, to).map((d) => {
    if (!(d.name in LISTS)) return d;
    const key = LISTS[d.name as keyof typeof LISTS];
    return {
      ...d,
      gone: from[key].filter((x) => !to[key].includes(x)),
      came: to[key].filter((x) => !from[key].includes(x)),
    };
  });
}

/** One session, table and path. Different ones hold different versions at the same time. */
const view = (r: ListedRoute): string =>
  [r.router_name, r.source, r.rib, r.peer_rd, r.peer_address, r.path_id, r.family, r.rd, r.nlri].join("|");

type Step = Omit<Version, "routers">;

/** Reads events, newest first, as what changed from one version to the next. */
export function versions(events: ListedRoute[]): Version[] {
  const before = new Map<string, { last: ListedRoute; held: ListedRoute | undefined }>();
  const steps: Step[] = [];
  for (const route of events.toReversed()) {
    const at = view(route);
    const was = before.get(at);
    const gone = route.kind === "withdraw";
    before.set(at, { last: route, held: gone ? was?.held : route });
    const step = { id: route.id, time: route.time, route, fields: [] as Field[], known: was !== undefined };
    const lasted = was === undefined ? undefined : Date.parse(route.time) - Date.parse(was.last.time);
    if (gone) {
      if (was?.last.kind !== "withdraw") steps.push({ ...step, kind: "withdrawn", lasted });
    } else if (was === undefined) steps.push({ ...step, kind: "first", lasted });
    else {
      const differ = was.held === undefined ? [] : fields(was.held, route);
      const kind = was.last.kind === "withdraw" ? "back" : differ.length > 0 ? "changed" : "again";
      steps.push({ ...step, kind, lasted, fields: differ, known: was.held !== undefined });
    }
  }
  return join(steps.toReversed());
}

/** Which of its tables a router speaks of. What a neighbor took back is not lost to the router. */
export const received = (r: ListedRoute): boolean => r.source === "bmp" && r.rib !== "loc-rib";

function join(steps: Step[]): Version[] {
  const out: Version[] = [];
  const open = new Map<string, Version>();
  for (const s of steps) {
    const { source, rib, peer_as } = s.route;
    const key = JSON.stringify([s.kind, s.known, s.fields, source, rib, received(s.route) && peer_as]);
    const same = open.get(key);
    if (same !== undefined && Date.parse(same.time) - Date.parse(s.time) <= TOGETHER) {
      if (!same.routers.includes(s.route.router_name)) same.routers.push(s.route.router_name);
      continue;
    }
    const version = { ...s, routers: [s.route.router_name] };
    open.set(key, version);
    out.push(version);
  }
  return out;
}

/** What a list of changes can be narrowed to. */
export const AGAIN = "Sent again";
const KINDS: Partial<Record<Version["kind"], string>> = {
  withdrawn: "Withdrawn",
  back: "Announced again",
  again: AGAIN,
};

export const tagsOf = (v: Version): string[] => [
  ...(KINDS[v.kind] === undefined ? [] : [KINDS[v.kind] ?? ""]),
  ...v.fields.map((f) => f.name),
];

/** How often each field differed, the most first. */
export function counts(list: Version[]): [tag: string, n: number][] {
  const n = new Map<string, number>();
  for (const v of list) for (const t of tagsOf(v)) if (t !== AGAIN) n.set(t, (n.get(t) ?? 0) + 1);
  return [...n].toSorted((a, b) => b[1] - a[1]);
}
