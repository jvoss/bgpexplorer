import type { ListedRoute, Route, VersionInfo } from "./api";
import { type Difference, differences } from "./bgp";

/** A field that differs. Lists say what went and what came, because the rest is the same. */
export type Field = Difference & { gone?: string[]; came?: string[] };

/** A change as the server found it, with the fields that differ. */
export interface Version extends VersionInfo {
  fields: Field[];
}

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

export const read = (v: VersionInfo): Version => ({
  ...v,
  fields: v.before === undefined || v.kind === "withdrawn" ? [] : fields(v.before, v.route),
});

/** Which of its tables a router speaks of. What a neighbor took back is not lost to the router. */
export const received = (r: ListedRoute): boolean => r.source === "bmp" && r.rib !== "loc-rib";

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
