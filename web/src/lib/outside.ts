import type { Fleet, SourceAnswer } from "./api";
import type { Tone } from "./bgp";
import { count, plural } from "./format";

/** How long paths are, and how many see such a path. */
interface Length {
  length: number;
  seeing: number;
}

/** What your routers know about a destination, in the terms of the sources outside. */
export interface Ours {
  prefixes: string[];
  origins: number[];
  /** Some router has it from inside the network, without an AS path. */
  inside: boolean;
  routers: number;
  lengths: Length[];
  paths: { asns: number[]; routers: number }[];
}

/** What all sources that watch routes see together. */
export interface World {
  prefixes: string[];
  origins: number[];
  sources: { title: string; seeing: number; total: number }[];
  parts: { asn: number; prefix?: string }[];
  direct: number;
  upstreams: Map<number, number>;
  lengths: Length[];
  paths: { source: string; collector: string; location?: string; peer: string; as_path: string }[];
}

const numbers = (path: string): number[] => (path.match(/\d+/g) ?? []).map(Number);
const unique = <T>(list: T[]): T[] => [...new Set(list)];

/** The network before the origin. Prepending does not count, and nothing means the origin itself. */
function before(asns: number[]): number | undefined {
  const origin = asns.at(-1);
  return asns.findLast((n) => n !== origin);
}

function tally(list: Length[]): Length[] {
  const all = new Map<number, number>();
  for (const l of list) all.set(l.length, (all.get(l.length) ?? 0) + l.seeing);
  return [...all].map(([length, seeing]) => ({ length, seeing })).toSorted((a, b) => a.length - b.length);
}

export function ours(f: Fleet): Ours {
  const paths = f.paths.map((p) => ({ asns: numbers(p.route.as_path), routers: p.routers }));
  return {
    prefixes: unique(f.routers.map((r) => r.prefix ?? "").filter((p) => p !== "")),
    origins: unique(f.paths.flatMap((p) => p.route.origin_as ?? [])),
    inside: paths.some((p) => p.asns.length === 0),
    routers: f.routers.filter((r) => r.path >= 0).length,
    lengths: tally(paths.map((p) => ({ length: p.asns.length, seeing: p.routers }))),
    paths: paths.filter((p) => p.asns.length > 0),
  };
}

/** Undefined when no source that watches routes has answered. */
export function combine(answers: SourceAnswer[]): World | undefined {
  const seen = answers.flatMap((a) =>
    a.state === "answered" && a.prefix?.routing === true ? [{ title: a.title, ...a.prefix }] : [],
  );
  if (seen.length === 0) return undefined;
  const upstreams = new Map<number, number>();
  for (const u of seen.flatMap((s) => s.upstreams)) upstreams.set(u.asn, (upstreams.get(u.asn) ?? 0) + u.seeing);
  return {
    prefixes: unique(seen.filter((s) => s.origins.length > 0).map((s) => s.prefix)),
    origins: unique(seen.flatMap((s) => s.origins.map((o) => o.asn))),
    sources: seen.map(({ title, seeing, total }) => ({ title, seeing, total })),
    parts: seen.flatMap((s) => s.more_specific),
    direct: seen.reduce((n, s) => n + s.direct, 0),
    upstreams,
    lengths: tally(seen.flatMap((s) => s.lengths)),
    paths: seen.flatMap((s) => s.paths.map((p) => ({ source: s.title, ...p }))),
  };
}

/** Origins that the internet sees and your routers do not. */
export const strangers = (w: World | undefined, o: Ours | undefined): number[] =>
  o === undefined || o.origins.length === 0 ? [] : (w?.origins ?? []).filter((n) => !o.origins.includes(n));

export const percent = (share: number): string => (share > 0 && share < 0.01 ? "<1%" : `${Math.round(share * 100)}%`);

export const seenBy = (w: World): string =>
  w.sources
    .map((s) =>
      s.total > 0 ? `${count(s.seeing)} of ${count(s.total)} at ${s.title}` : `${count(s.seeing)} at ${s.title}`,
    )
    .join(", ");

/** From the shortest to the longest, and what is most common. */
export function span(lengths: Length[]): string {
  const [first] = lengths;
  const last = lengths.at(-1);
  if (first === undefined || last === undefined) return "";
  if (first === last) return String(first.length);
  const most = lengths.reduce((a, b) => (b.seeing > a.seeing ? b : a));
  return `${first.length} to ${last.length}, mostly ${most.length}`;
}

export function verdict(w: World, o: Ours | undefined, as: (n: number) => string): { tone: Tone; text: string } {
  const strange = strangers(w, o);
  if (strange.length > 0)
    return {
      tone: "warning",
      text: `The internet also gets it from ${strange.map(as).join(" and ")}, which your routers do not know as its origin.`,
    };
  // One that is behind does not overrule one that sees it.
  const known = w.sources.find((s) => s.total > 0 && s.seeing > 0);
  const seeing = known?.seeing ?? w.sources.reduce((n, s) => n + s.seeing, 0);
  if (seeing === 0) return { tone: "info", text: "No vantage point on the internet sees it." };
  const who =
    known === undefined
      ? `${plural(seeing, "vantage point")} on the internet ${seeing === 1 ? "sees" : "see"} it`
      : `${count(seeing)} of ${count(known.total)} vantage points on the internet see it`;
  const same = o !== undefined && o.origins.length > 0 ? ", from the same origin as your routers" : "";
  return { tone: known !== undefined && seeing < known.total * 0.9 ? "info" : "good", text: `${who}${same}.` };
}

export interface Entrance {
  /** Undefined for those who hear it from the origin itself. */
  asn: number | undefined;
  here: number;
  there: number;
}

/** How many networks are listed that none of your routers uses. */
const OTHERS = 10;

/** The networks through which traffic enters the origin. Those that your routers use come first. */
export function entrances(w: World, o: Ours | undefined): { rows: Entrance[]; more: number; total: number } {
  const here = new Map<number | undefined, number>();
  for (const p of o?.paths ?? []) {
    const n = before(p.asns);
    here.set(n, (here.get(n) ?? 0) + p.routers);
  }
  const there = new Map<number | undefined, number>(w.upstreams);
  if (w.direct > 0) there.set(undefined, w.direct);
  const all = unique([...here.keys(), ...there.keys()])
    .map((asn) => ({ asn, here: here.get(asn) ?? 0, there: there.get(asn) ?? 0 }))
    .toSorted((a, b) => b.here - a.here || b.there - a.there);
  const rows = all.slice(0, here.size + OTHERS);
  return { rows, more: all.length - rows.length, total: all.reduce((n, r) => n + r.there, 0) };
}

/** The first network of your path, when a path from outside goes on like it from there. */
export function joins(path: string, o: Ours | undefined): number | undefined {
  const theirs = numbers(path);
  return (o?.paths ?? [])
    .map((p) => p.asns)
    .filter((a) => a.length <= theirs.length && a.every((n, i) => n === theirs[theirs.length - a.length + i]))
    .toSorted((a, b) => b.length - a.length)[0]?.[0];
}
