import { type ReactNode, useId, useState } from "react";
import type { Route, View } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { BASIS, COMPARED, exitName, valueOf } from "../lib/bgp";
import { ago } from "../lib/format";
import { PathCell } from "./PathCell";
import { Community } from "./route";

interface Row {
  name: string;
  /** What each router has. An empty text is nothing. */
  values: string[];
  cells: ReactNode[];
  /** Always differs a little, and says nothing about the choice. */
  aside?: boolean;
}

const LISTS = ["communities", "large_communities", "ext_communities", "route_targets"] as const;
const isList = (key: string): key is (typeof LISTS)[number] => (LISTS as readonly string[]).includes(key);

/** The route of a few routers side by side, with every attribute. What differs is marked. */
export function Sides({ of, heads }: { of: View[]; heads: ReactNode[] }) {
  const [only, setOnly] = useState(false);
  const box = useId();
  const as = useASLabels(of.map((v) => v.exit.neighbor_as ?? 0));
  const routes = of.map((v) => v.selected[0]);
  const plain = (name: string, all: (string | undefined)[], aside = false): Row => {
    const values = all.map((v) => v ?? "");
    return { name, values, cells: values, aside };
  };
  const rows: Row[] = [
    plain(
      "Leaves through",
      of.map((v) => `${exitName(v.exit, as)}${v.exit.kind === "neighbor" ? ` at ${v.exit.router ?? ""}` : ""}`),
    ),
    plain(
      "Matching route",
      of.map((v) => v.prefix),
    ),
    ...COMPARED.flatMap(([key, name]): Row[] => {
      const values = routes.map((r) => (r === undefined ? "" : valueOf(r, key)));
      if (values.every((v) => v === "") && key !== "as_path") return [];
      return [{ name, values, cells: routes.map((r, i) => cell(r, key, values[i] ?? "", routes)) }];
    }),
    plain(
      "Reported",
      of.map((v) => BASIS[v.basis].name),
      true,
    ),
    plain(
      "Last change",
      routes.map((r) => (r === undefined ? "" : ago(r.changed_at))),
      true,
    ),
  ];
  const differs = (r: Row) => r.aside !== true && new Set(r.values).size > 1;
  const n = rows.filter(differs).length;
  return (
    <>
      {of.length > 1 && (
        <div className="sides-head">
          <p>{n === 0 ? "Every attribute is the same." : `${n} of ${rows.length - 2} differ.`}</p>
          {n > 0 && (
            <label className="check" htmlFor={box}>
              <input id={box} type="checkbox" checked={only} onChange={(e) => setOnly(e.target.checked)} />
              Only what differs
            </label>
          )}
        </div>
      )}
      <table className="sides" aria-label="Side by side">
        <thead>
          <tr>
            <td />
            {heads.map((h, i) => (
              <th key={i} scope="col">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows
            .filter((r) => !only || n === 0 || differs(r))
            .map((r) => (
              <tr key={r.name} className={differs(r) ? "differs" : undefined}>
                <th scope="row">
                  {r.name}
                  {differs(r) && (
                    <>
                      <span aria-hidden="true"> ≠</span>
                      <span className="sr">, differs</span>
                    </>
                  )}
                </th>
                {heads.map((_, i) => (
                  <td key={i}>
                    {i < of.length && (r.cells[i] === "" ? <span className="quiet">None</span> : r.cells[i])}
                  </td>
                ))}
              </tr>
            ))}
        </tbody>
      </table>
    </>
  );
}

function cell(r: Route | undefined, key: keyof Route, value: string, all: (Route | undefined)[]): ReactNode {
  if (key === "as_path")
    return r === undefined ? <span className="quiet">No route</span> : <PathCell path={r.as_path} />;
  if (!isList(key) || r === undefined) return value === "" ? "" : <span className="addr">{value}</span>;
  if (r[key].length === 0) return "";
  return (
    <ul className="bare">
      {r[key].map((c) => {
        const alone = all.length > 1 && !all.every((x) => x?.[key].includes(c));
        return (
          <li key={c} className={alone ? "alone" : undefined}>
            {key.endsWith("communities") ? <Community of={c} /> : <span className="addr">{c}</span>}
            {alone && <span className="sr">, not on all</span>}
          </li>
        );
      })}
    </ul>
  );
}
