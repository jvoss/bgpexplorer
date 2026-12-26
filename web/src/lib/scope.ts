import { query } from "./api";
import { isDestination, routeName } from "./bgp";

export const term = (key: string, value: string): string =>
  /^[^\s"]+$/.test(value) ? `${key}:${value}` : `${key}:"${value.replaceAll('"', "")}"`;

/** Splits a search into its terms. Quotation marks hold spaces together. */
export const terms = (q: string): string[] => q.match(/(?:[^\s"]|"[^"]*"?)+/g) ?? [];

/** The word that ends where the cursor stands. */
export const wordAt = (text: string, cursor: number): string =>
  /(?:[^\s"]|"[^"]*"?)*$/.exec(text.slice(0, cursor))?.[0] ?? "";

function split(t: string): [key: string, value: string] {
  const i = t.indexOf(":");
  return i < 0 ? ["", t] : [t.slice(0, i).toLowerCase(), t.slice(i + 1).replaceAll('"', "")];
}

/** The router that a search is about, if it names one. */
export const routerOf = (q: string): string | undefined =>
  terms(q)
    .map(split)
    .find(([key, value]) => key === "router" && value !== "")?.[1];

interface Where {
  address?: string;
  vrf?: string;
  location?: string;
  router?: string;
  at?: string;
}
type Target = { to: "/reach"; search: Where } | { to: "/search"; search: { q?: string; at?: string } };

/** Decides which page answers a search: one destination gets its own, whoever looks at it. */
export function answer(text: string, at?: string): Target {
  const where: Where = query({ at });
  for (const t of terms(text)) {
    const [key, value] = split(t);
    if (isDestination(t) && where.address === undefined) where.address = t;
    else if ((key === "vrf" || key === "location" || key === "router") && value !== "" && where[key] === undefined)
      where[key] = value;
    else if (t !== "table:global") return { to: "/search", search: query({ q: text.trim(), at }) };
  }
  return where.address === undefined
    ? { to: "/search", search: query({ q: text.trim(), at }) }
    : { to: "/reach", search: where };
}

/** Writes a reachability page as the search that leads there. */
export const asSearch = ({ address, vrf, location, router }: Where): string =>
  [
    vrf === undefined ? "" : term("vrf", vrf),
    location === undefined ? "" : term("location", location),
    router === undefined ? "" : term("router", router),
    address ?? "",
  ]
    .filter(Boolean)
    .join(" ");

interface InVRFs {
  vrfs?: string[];
  vrf_count?: number;
}

/** Puts the VRF that a search names before the others that import a route. */
export function leading(q: string): <T extends InVRFs>(of: T) => T {
  const asked = terms(q)
    .map(split)
    .find(([key, value]) => key === "vrf" && value !== "")?.[1];
  return (of) => {
    const { vrfs = [], vrf_count = 0 } = of;
    if (asked === undefined || vrfs.length === 0) return of;
    const same = (v: string) => v.toLowerCase() === asked.toLowerCase();
    // An answer names only a few of many.
    const name = vrfs.find(same) ?? (vrf_count > vrfs.length ? asked : undefined);
    return name === undefined ? of : { ...of, vrfs: [name, ...vrfs.filter((v) => !same(v))] };
  };
}

/** The search that finds one route and no other, where the search has the words for it. */
export function exact({
  family,
  nlri,
  rd,
}: {
  family: string;
  nlri: string;
  rd?: string | undefined;
}): string | undefined {
  const prefix = routeName(nlri);
  if (!prefix.includes("/") || !isDestination(prefix)) return undefined;
  return [
    `family:${family}`,
    ...(rd === undefined ? [] : [`rd:${rd}`]),
    ...(nlri.startsWith("[5]") ? ["type:5"] : []),
    `prefix:${prefix}`,
  ].join(" ");
}

/** Keeps a value from the URL only if it is one of those that the server knows. */
export const one = <T extends string>(value: string, of: readonly T[]): T | undefined => of.find((x) => x === value);
