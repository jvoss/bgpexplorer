import type { CSSProperties } from "react";
import type { Exit, Fleet, Place, Summary } from "../lib/api";
import { BASIS, exitHelp, exitKey, exitName, neighbors } from "../lib/bgp";
import { useASLabels } from "../lib/asnames";
import { plural } from "../lib/format";

const ROW = 48;
const EXIT = 76;
const GAP = 20;

interface Placed {
  exit: Place;
  index: number;
  top: number;
  height: number;
  rows: { router: Summary; y: number; end: number }[];
}

/** Stacks the groups so that strands of different exits never cross. */
export function place(f: Fleet): { groups: Placed[]; height: number } {
  let top = 0;
  const groups = f.exits.map((exit, index) => {
    const members = f.routers.filter((r) => r.exit === index);
    const height = Math.max(members.length * ROW, EXIT);
    const start = top + (height - members.length * ROW) / 2 + ROW / 2;
    // Strands meet the exit side by side, like the fibers of a ribbon.
    const pitch = Math.min(6, 44 / Math.max(1, members.length));
    const rows = members.map((router, i) => ({
      router,
      y: start + i * ROW,
      end: top + height / 2 + (i - (members.length - 1) / 2) * pitch,
    }));
    const placed = { exit, index, top, height, rows };
    top += height + GAP;
    return placed;
  });
  return { groups, height: Math.max(0, top - GAP) };
}

export interface MapProps {
  of: Fleet;
  color: (e: Exit) => string;
  selected: string | undefined;
  onSelect: (router: string) => void;
}

/** Draws every router's way to a destination as a strand that ends at its exit. */
export function Strands({ of, color, selected, onSelect }: MapProps) {
  const as = useASLabels(neighbors(of.exits));
  const { groups, height } = place(of);
  return (
    <div className="strands">
      <div className="strands-body" style={{ height }}>
        <div className="strands-lines">
          <svg viewBox={`0 0 100 ${height}`} preserveAspectRatio="none" aria-hidden="true">
            {groups.map((g) =>
              g.rows.map(({ router, y, end }) => (
                <path
                  key={router.router}
                  d={`M0 ${y} C45 ${y} 45 ${end} 100 ${end}`}
                  stroke={color(g.exit)}
                  className={`${router.basis}${selected !== undefined && selected !== router.router ? " dim" : ""}`}
                />
              )),
            )}
          </svg>
        </div>
        {groups.map((g) => (
          <section
            key={exitKey(g.exit)}
            className={`strand-group ${g.exit.kind}`}
            style={{ top: g.top, height: g.height, "--strand": color(g.exit) } as CSSProperties}
            aria-label={`${exitName(g.exit, as)}, ${plural(g.exit.routers, "router")}`}
          >
            <ul>
              {g.rows.map(({ router: r }) => (
                <li key={r.router}>
                  <button type="button" aria-pressed={selected === r.router} onClick={() => onSelect(r.router)}>
                    <span className="router">{r.router}</span>
                    <span className="via">
                      {r.via.length > 0 && `through ${r.via.join(", ")}`}
                      {!r.up && " session down"}
                    </span>
                    {r.basis !== "none" && <span className={`port ${r.basis}`} title={BASIS[r.basis].help} />}
                    <span className="sr">{BASIS[r.basis].name}</span>
                  </button>
                </li>
              ))}
            </ul>
            <div className="exit">
              <p className="exit-name">{exitName(g.exit, as)}</p>
              <p>{exitHelp(g.exit, as)}</p>
            </div>
          </section>
        ))}
      </div>
    </div>
  );
}
