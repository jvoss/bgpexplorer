import { type CSSProperties, useState } from "react";
import type { Fleet, Place, Summary } from "../lib/api";
import { BASIS, exitHelp, exitKey, exitName, neighbors } from "../lib/bgp";
import { type Label, useASLabels } from "../lib/asnames";
import { count, plural } from "../lib/format";
import type { MapProps } from "./Strands";

const PER_LINE = 8;
const CELL = 25;
const ROW = 34;
const GAP = 14;
const EXIT = 62;
const THICKEST = 7;
/** How tall the sites may be together before the rest waits for a click. */
const TALL = 1000;
/** A site with hundreds of routers draws this many, those with a problem first. The table lists all. */
const CELLS = 48;
const EXITS = 10;

const NOWHERE = "No location";

interface Site {
  name: string;
  routers: Summary[];
  top: number;
  height: number;
}
interface Port {
  place: Place;
  index: number;
  top: number;
  height: number;
}
interface Ribbon {
  key: string;
  exit: number;
  d: string;
}

/** Groups the routers by site, with the sites that share an exit together. */
export function sites(f: Fleet): { name: string; routers: Summary[] }[] {
  // A location is optional. Routers without one stand together, after the others.
  const groups = Map.groupBy(f.routers, (r) => r.location);
  const lead = (rs: Summary[]) => {
    const n = new Map<number, number>();
    for (const r of rs) n.set(r.exit, (n.get(r.exit) ?? 0) + 1);
    return [...n].reduce((a, b) => (b[1] > a[1] ? b : a))[0];
  };
  return [...groups]
    .map(([name, routers]) => ({
      name: name || (groups.size === 1 ? "Routers" : NOWHERE),
      lead: lead(routers),
      routers: routers.toSorted((a, b) => a.exit - b.exit),
    }))
    .toSorted(
      (a, b) =>
        Number(a.name === NOWHERE) - Number(b.name === NOWHERE) || a.lead - b.lead || a.name.localeCompare(b.name),
    );
}

/** Folds the least used exits into one, so that the map keeps its shape. */
export function fold(f: Fleet): { places: Place[]; at: (exit: number) => number; folded: number } {
  if (f.exits.length <= EXITS + 1) return { places: f.exits, at: (e) => e, folded: 0 };
  const rest = f.exits.slice(EXITS);
  const other: Place = { kind: "unresolved", routers: rest.reduce((n, e) => n + e.routers, 0) };
  return { places: [...f.exits.slice(0, EXITS), other], at: (e) => Math.min(e, EXITS), folded: rest.length };
}

const lines = (n: number) => Math.ceil(Math.min(n, CELLS) / PER_LINE) * CELL + (n > CELLS ? 27 : 9);

/** How many sites are shown at first. */
export function fitting(list: { routers: Summary[] }[]): number {
  let height = 0;
  const over = list.findIndex((s) => (height += Math.max(ROW, lines(s.routers.length))) > TALL);
  return over < 0 ? list.length : over;
}

/** Places sites, exits and the ribbons between them. Ribbons are as wide as routers are many. */
export function layout(list: { name: string; routers: Summary[] }[], places: Place[], at: (exit: number) => number) {
  const total = list.reduce((n, s) => n + s.routers.length, 0);
  const base = list.reduce((h, s) => h + Math.max(ROW, lines(s.routers.length)), 0);
  const width = Math.min(THICKEST, Math.max(0.6, (0.6 * base) / Math.max(1, total)));
  let top = 0;
  const rows: Site[] = list.map((s) => {
    const height = Math.max(ROW, lines(s.routers.length), s.routers.length * width + 6);
    const row = { ...s, top, height };
    top += height;
    return row;
  });
  const used = places.map((place, index) => {
    const n = list.reduce((sum, s) => sum + s.routers.filter((r) => at(r.exit) === index).length, 0);
    return { place, index, n, height: Math.max(EXIT, n * width) };
  });
  const need = used.reduce((h, e) => h + e.height, 0) + GAP * Math.max(0, used.length - 1);
  const height = Math.max(top, need);
  // Each side is centered, so that short lists do not leave ribbons slanted.
  const shift = (height - top) / 2;
  for (const r of rows) r.top += shift;
  let y = (height - need) / 2;
  const ports: Port[] = used.map((e) => {
    const port = { place: e.place, index: e.index, top: y, height: e.height };
    y += e.height + GAP;
    return port;
  });
  const next = used.map((e, i) => (ports[i]?.top ?? 0) + (e.height - e.n * width) / 2);
  const ribbons: Ribbon[] = [];
  for (const s of rows) {
    let a = s.top + (s.height - s.routers.length * width) / 2;
    for (const e of used) {
      const thick = s.routers.filter((r) => at(r.exit) === e.index).length * width;
      if (thick === 0) continue;
      const b = next[e.index] ?? 0;
      next[e.index] = b + thick;
      ribbons.push({
        key: `${s.name}|${e.index}`,
        exit: e.index,
        d: `M0 ${a}C45 ${a} 55 ${b} 100 ${b}V${b + thick}C55 ${b + thick} 45 ${a + thick} 0 ${a + thick}Z`,
      });
      a += thick;
    }
  }
  return { rows, ports, ribbons, height };
}

/** Those to look at first, in the order of the exits. */
function drawn(routers: Summary[], selected: string | undefined): Summary[] {
  if (routers.length <= CELLS) return routers;
  const rank = (r: Summary) => (r.router === selected ? 0 : r.trouble !== undefined || !r.up ? 1 : 2);
  const first = new Set(routers.toSorted((a, b) => rank(a) - rank(b)).slice(0, CELLS));
  return routers.filter((r) => first.has(r));
}

interface FleetMapProps extends MapProps {
  exit: number | undefined;
  onExit: (exit: number | undefined) => void;
}

function describe(r: Summary, f: Fleet, as: Label): string {
  const e = f.exits[r.exit];
  return [
    r.router,
    e === undefined ? "" : exitName(e, as),
    BASIS[r.basis].name.toLowerCase(),
    r.up ? "" : "session down",
    r.trouble ?? "",
  ]
    .filter(Boolean)
    .join(", ");
}

/** Shows how hundreds of routers reach a destination: a cell for each, a ribbon for each site and exit. */
export function FleetMap({ of, color, selected, onSelect, exit, onExit }: FleetMapProps) {
  const as = useASLabels(neighbors(of.exits));
  const [all, setAll] = useState(false);
  const list = sites(of);
  const shown = all ? list : list.slice(0, fitting(list));
  const { places, at, folded } = fold(of);
  const { rows, ports, ribbons, height } = layout(shown, places, at);
  const other = folded > 0 ? places.length - 1 : -1;
  const paint = (i: number) => {
    const p = places[i];
    return p === undefined || i === other ? "var(--strand-other)" : color(p);
  };
  return (
    <div className="fleet">
      <div className="fleet-body" style={{ height }}>
        <ul className="fleet-sites" aria-label="Routers by location">
          {rows.map((s) => (
            <li key={s.name} style={{ top: s.top, height: s.height }}>
              <span className="site">
                {s.name} <span className="hint">{s.routers.length}</span>
              </span>
              <span className="cells">
                {drawn(s.routers, selected).map((r) => (
                  <button
                    key={r.router}
                    type="button"
                    className={["cell-router", r.basis, r.up ? "" : "down", r.trouble === undefined ? "" : "odd"].join(
                      " ",
                    )}
                    style={{ "--strand": paint(at(r.exit)) } as CSSProperties}
                    aria-pressed={selected === r.router}
                    aria-label={describe(r, of, as)}
                    title={describe(r, of, as)}
                    data-dim={exit !== undefined && at(r.exit) !== exit}
                    onClick={() => onSelect(r.router)}
                  />
                ))}
                {s.routers.length > CELLS && <span className="hint">and {count(s.routers.length - CELLS)} more</span>}
              </span>
            </li>
          ))}
        </ul>
        <svg viewBox={`0 0 100 ${height}`} preserveAspectRatio="none" aria-hidden="true">
          {ribbons.map((r) => (
            <path key={r.key} d={r.d} fill={paint(r.exit)} data-dim={exit !== undefined && r.exit !== exit} />
          ))}
        </svg>
        <ul className="fleet-exits" aria-label="Exits">
          {ports.map((p) => (
            <li key={p.index === other ? "other" : exitKey(p.place)} style={{ top: p.top, height: p.height }}>
              <button
                type="button"
                style={{ "--strand": paint(p.index) } as CSSProperties}
                aria-pressed={exit === p.index}
                onClick={() => onExit(exit === p.index ? undefined : p.index)}
              >
                <span className="exit-name">
                  {p.index === other ? `${count(folded)} other exits` : exitName(p.place, as)}
                </span>
                <span className="hint">
                  {plural(p.place.routers, "router")}
                  {p.index !== other && `, ${exitHelp(p.place, as)}`}
                </span>
              </button>
            </li>
          ))}
        </ul>
      </div>
      {list.length > shown.length && (
        <button type="button" onClick={() => setAll(true)}>
          Show {count(list.length - shown.length)} more locations
        </button>
      )}
    </div>
  );
}
