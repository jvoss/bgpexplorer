import type { Peer } from "../lib/api";
import { familyName } from "../lib/bgp";
import { count, plural, stamp } from "../lib/format";
import { Status } from "./base";

type Count = NonNullable<Peer["counted"]>["counts"][number];

const DROPPED = {
  rejected: ["rejected", "rejected"],
  "as-loop": ["AS loop", "AS loops"],
  "originator-loop": ["originator loop", "originator loops"],
  "cluster-loop": ["cluster loop", "cluster loops"],
  "confederation-loop": ["confederation loop", "confederation loops"],
} as const;

/** Routes come and go while the router counts, so a small difference is normal. */
const differs = (c: Count) => {
  if (c.kind !== "table" || c.held === undefined) return false;
  const off = Math.abs(c.value - c.held);
  return off > 10 && off > c.value / 100;
};

/** What the router counted itself in a session, and whether we have as many routes. */
export function RouterCounts({ of }: { of: Peer }) {
  if (of.counted === undefined) return null;
  const { at, counts } = of.counted;
  const total = (kind: string) => counts.find((c) => c.kind === kind && c.family === undefined)?.value;
  const table = total("table");
  const used = total("used");
  // A router that keeps no copy of what it receives counts zero, however many routes it uses.
  const keeps = table !== 0 || !used;
  const said = [
    ...(table === undefined || !keeps ? [] : [plural(table, "route")]),
    ...(used === undefined ? [] : [`${count(used)} in use`]),
    ...Object.entries(DROPPED).flatMap(([kind, [one, many]]) => {
      const n = total(kind) ?? 0;
      return n === 0 ? [] : [plural(n, one, many)];
    }),
  ];
  return (
    <>
      {said.length > 0 && (
        <div className="hint" title={`Counted ${stamp(at)}`}>
          Router counts {said.join(", ")}
        </div>
      )}
      {counts.filter(differs).map((c) => (
        <div key={c.family ?? ""}>
          <Status tone="warning">
            The router has {count(c.value)}
            {c.family !== undefined && ` ${familyName(c.family)}`}, we had {count(c.held ?? 0)}
          </Status>
        </div>
      ))}
    </>
  );
}
