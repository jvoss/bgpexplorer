import type { Found, ListedRoute } from "../lib/api";
import { routeName, viewName } from "../lib/bgp";
import { ago, count, stamp } from "../lib/format";
import { Status } from "./base";
import { Icon } from "./Icon";
import { tablesOf } from "./TableTag";

export type Listed = ListedRoute | Found;

/** How many rows can stand side by side and still be read. */
export const MOST = 4;

interface Value {
  /** What is known of it. */
  list: string[];
  /** How many there are. Missing when the server gives only the first ones, and more could follow. */
  total: number | undefined;
}

const all = (...list: (string | number | undefined)[]): Value => {
  const known = list.flatMap((x) => (x === undefined || x === "" ? [] : [String(x)]));
  return { list: known, total: known.length };
};
/** The server hands out up to three distinguishers of peers without a count. */
const CUT = 3;

function table(r: Listed): Value {
  const tags = tablesOf(r);
  const names = tags.flatMap((t) => [t.kind === "vrf" ? `VRF ${t.name}` : t.name, ...(t.others ?? [])]);
  return { list: names, total: names.length + tags.reduce((n, t) => n + (t.more ?? 0) - (t.others?.length ?? 0), 0) };
}

const destination = (d: Found): Record<string, Value> => ({
  "Routing table": table(d),
  Distinguisher:
    d.rd !== undefined
      ? all(d.rd)
      : { list: d.peer_rds, total: d.peer_rds.length < CUT ? d.peer_rds.length : undefined },
  "Origin AS": all(...d.origin_asns.map((n) => `AS${n}`)),
  "AS paths": { list: d.as_paths.map((p) => p || "Inside your AS"), total: d.as_path_count },
  "Next hops": { list: d.next_hops, total: d.next_hop_count },
  Routers: all(count(d.routers)),
  Changed: all(stamp(d.changed_at)),
});

const single = (r: ListedRoute): Record<string, Value> => ({
  "Routing table": table(r),
  Distinguisher: all(r.rd ?? r.peer_rd),
  Router: all(r.router_name),
  "Seen in": all(viewName(r)),
  "AS path": all(r.as_path || "Inside your AS"),
  "Next hop": all(r.next_hop),
  "Local preference": all(r.local_pref),
  MED: all(r.med),
  Origin: all(r.origin),
  Communities: all(...r.communities, ...r.large_communities),
  "Route targets": all(...r.route_targets),
  Changed: all(stamp(r.changed_at)),
});

export interface Compared {
  name: string;
  values: string[];
  verdict: "same" | "different" | "partial";
}

function judge(values: Value[]): Compared["verdict"] {
  const [first] = values;
  if (first === undefined) return "same";
  if (new Set(values.map((v) => v.total)).size > 1) return "different";
  // Equal numbers, but the ones that are not shown could be others.
  if (values.some((v) => v.total !== v.list.length)) return "partial";
  const text = (v: Value) => v.list.toSorted().join("\n");
  return values.every((v) => text(v) === text(first)) ? "same" : "different";
}

const words = ({ list, total }: Value): string => {
  if (list.length === 0) return "None";
  const more =
    total === undefined ? " and maybe more" : total > list.length ? ` and ${count(total - list.length)} more` : "";
  return list.join(", ") + more;
};

/** The fields of some rows side by side, from what the list holds. */
export function compareRows(rows: Listed[]): Compared[] {
  const fields = rows.map((r) => ("as_path" in r ? single(r) : destination(r)));
  return Object.keys(fields[0] ?? {}).map((name) => {
    const values = fields.map((f) => f[name] ?? all());
    return { name, values: values.map(words), verdict: judge(values) };
  });
}

const VERDICTS = {
  same: { tone: "neutral", text: "Same" },
  different: { tone: "warning", text: "Different" },
  partial: { tone: "info", text: "Not all shown" },
} as const;

interface TrayProps {
  rows: Listed[];
  /** In the same order as the rows. */
  ids: string[];
  onDrop: (id: string) => void;
  onClear: () => void;
}

/** The rows that were ticked, side by side below the list. */
export function Tray({ rows, ids, onDrop, onClear }: TrayProps) {
  if (rows.length === 0) return null;
  return (
    <section className="tray" aria-label="Compare">
      <div className="tray-head">
        <h2>Compare</h2>
        {rows.length === 1 && <p>Choose one more row to compare.</p>}
        <button type="button" onClick={onClear}>
          Clear
        </button>
      </div>
      <div className="tray-table">
        <table>
          <thead>
            <tr>
              <th scope="col">Field</th>
              {rows.length > 1 && <th scope="col">Verdict</th>}
              {rows.map((r, i) => (
                <th key={ids[i]} scope="col">
                  <span className="tray-name">
                    <span className="addr">{routeName(r.nlri)}</span>
                    <button
                      type="button"
                      aria-label={`Remove ${routeName(r.nlri)}`}
                      onClick={() => onDrop(ids[i] ?? "")}
                    >
                      <Icon name="close" />
                    </button>
                  </span>
                </th>
              ))}
            </tr>
          </thead>
          {rows.length > 1 && (
            <tbody>
              {compareRows(rows).map((f) => (
                <tr key={f.name} className={f.verdict}>
                  <th scope="row">{f.name}</th>
                  <td>
                    <Status tone={VERDICTS[f.verdict].tone}>{VERDICTS[f.verdict].text}</Status>
                  </td>
                  {rows.map((r, i) => (
                    <td key={ids[i]} title={f.name === "Changed" ? ago(r.changed_at) : undefined}>
                      {f.values[i]}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          )}
        </table>
      </div>
    </section>
  );
}
