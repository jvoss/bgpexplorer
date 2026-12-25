import { useState } from "react";
import type { Group, Perspective, View } from "../lib/api";
import { BASIS, exitHelp, exitKey, exitName } from "../lib/bgp";
import { plural } from "../lib/format";

const ROW = 40;
const EXIT = 76;
const GAP = 20;
const SLOTS = 8;

interface Placed {
  group: Group;
  top: number;
  height: number;
  rows: { view: View; y: number; end: number }[];
}

/** Stacks the groups so that strands of different exits never cross. */
export function place(p: Perspective): { groups: Placed[]; height: number } {
  const views = new Map(p.routers.map((v) => [v.router, v]));
  let top = 0;
  const groups = p.exits.map((group) => {
    const members = group.routers.flatMap((r) => views.get(r) ?? []);
    const height = Math.max(members.length * ROW, EXIT);
    const start = top + (height - members.length * ROW) / 2 + ROW / 2;
    // Strands meet the exit side by side, like the fibers of a ribbon.
    const pitch = Math.min(6, 44 / Math.max(1, members.length));
    const rows = members.map((view, i) => ({
      view,
      y: start + i * ROW,
      end: top + height / 2 + (i - (members.length - 1) / 2) * pitch,
    }));
    const placed = { group, top, height, rows };
    top += height + GAP;
    return placed;
  });
  return { groups, height: Math.max(0, top - GAP) };
}

/** Keeps each exit's color while routes move, so that a change is seen as one. */
function useSlots(groups: Group[]): (g: Group) => string {
  const [slots, setSlots] = useState<ReadonlyMap<string, number>>(new Map());
  const wanted = groups.filter((g) => g.exit.kind !== "no-route").map((g) => exitKey(g.exit));
  const missing = wanted.filter((k) => !slots.has(k));
  if (missing.length > 0) {
    const next = new Map([...slots].filter(([k]) => slots.size < SLOTS || wanted.includes(k)));
    const used = new Set(next.values());
    for (const k of missing) {
      let slot = 1;
      while (used.has(slot)) slot++;
      used.add(slot);
      next.set(k, slot);
    }
    setSlots(next);
  }
  return (g) => {
    const slot = slots.get(exitKey(g.exit));
    return slot === undefined || slot > SLOTS ? "var(--strand-other)" : `var(--strand-${slot})`;
  };
}

function via(v: View): string {
  const middle = v.trail.slice(1).map((h) => h.router);
  return middle.length === 0 ? "" : `through ${middle.join(", ")}`;
}

interface StrandsProps {
  of: Perspective;
  selected: string | undefined;
  /** The router the page describes, marked even before one is chosen. */
  shown: string | undefined;
  onSelect: (router: string) => void;
}

/** Draws every router's way to a destination as a strand that ends at its exit. */
export function Strands({ of, selected, shown, onSelect }: StrandsProps) {
  const { groups, height } = place(of);
  const color = useSlots(of.exits);
  return (
    <div className="strands">
      <div className="strands-body" style={{ height }}>
        <div className="strands-lines">
          <svg viewBox={`0 0 100 ${height}`} preserveAspectRatio="none" aria-hidden="true">
            {groups.map((g) =>
              g.rows.map(({ view, y, end }) => (
                <path
                  key={view.router}
                  d={`M0 ${y} C45 ${y} 45 ${end} 100 ${end}`}
                  stroke={color(g.group)}
                  className={[
                    view.basis === "estimated" ? "estimated" : "",
                    view.basis === "none" ? "absent" : "",
                    selected !== undefined && selected !== view.router ? "dim" : "",
                  ].join(" ")}
                />
              )),
            )}
          </svg>
        </div>
        {groups.map((g) => (
          <section
            key={exitKey(g.group.exit)}
            className={`strand-group ${g.group.exit.kind}`}
            style={{ top: g.top, height: g.height, "--strand": color(g.group) } as React.CSSProperties}
            aria-label={`${exitName(g.group.exit)}, ${plural(g.group.routers.length, "router")}`}
          >
            <ul>
              {g.rows.map(({ view }) => (
                <li key={view.router}>
                  <button type="button" aria-pressed={shown === view.router} onClick={() => onSelect(view.router)}>
                    <span className="router">{view.router}</span>
                    <span className="via">
                      {via(view)}
                      {!view.up && " session down"}
                    </span>
                    {view.basis !== "none" && <span className={`port ${view.basis}`} title={BASIS[view.basis].help} />}
                    <span className="sr">{BASIS[view.basis].name}</span>
                  </button>
                </li>
              ))}
            </ul>
            <div className="exit">
              <p className="exit-name">{exitName(g.group.exit)}</p>
              <p>{exitHelp(g.group.exit)}</p>
            </div>
          </section>
        ))}
      </div>
      <ul className="legend">
        {(["loc-rib", "advertised", "estimated"] as const)
          .filter((b) => of.routers.some((r) => r.basis === b))
          .map((b) => (
            <li key={b}>
              <span className={`port ${b}`} />
              {BASIS[b].name}:{" "}
              {BASIS[b].help.toLowerCase().replace("bmp", "BMP").replace("bgp", "BGP").replace("igp", "IGP")}
            </li>
          ))}
      </ul>
    </div>
  );
}
