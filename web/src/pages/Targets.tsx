import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, query } from "../lib/api";
import { familyName } from "../lib/bgp";
import { count } from "../lib/format";
import { useServerPages } from "../lib/rows";
import { useCan } from "../lib/session";
import { Counted, Empty, Finder, Load, Status, Table } from "../ui/base";
import { Find } from "../ui/route";
import { VRFForm } from "./VRFs";

const NAMES = 4;

function Refs({ of }: { of: { id: number; name: string }[] }) {
  return of.slice(0, NAMES).map((v, i, shown) => (
    <span key={v.id}>
      {i > 0 && ", "}
      <Link to="/vrfs/$id" params={{ id: String(v.id) }}>
        {v.name}
      </Link>
      {i === shown.length - 1 && of.length > NAMES && ` and ${of.length - NAMES} more`}
    </span>
  ));
}

export function Targets() {
  const [naming, setNaming] = useState<string>();
  const operator = useCan("operator");
  const [find, setFind] = useState("");
  const [unknown, setUnknown] = useState(false);
  const [targets, pages] = useServerPages(["targets", find, unknown], async (cursor, limit) => {
    const offset = Number(cursor);
    const p = await call(
      client.GET("/api/v1/route-targets", { params: { query: { ...query({ q: find }), unknown, offset, limit } } }),
    );
    const next = offset + limit < p.total ? String(offset + limit) : undefined;
    return { items: p.items, total: p.total, next, unknown: p.unknown, counted_at: p.counted_at };
  });
  const totals = targets.data;
  return (
    <>
      <div className="head">
        <h1>Route targets</h1>
        <p>Every route target the collectors have seen, and the VRFs that use it.</p>
      </div>
      {naming !== undefined && (
        <VRFForm
          initial={{ name: "", import_targets: [naming], export_targets: [naming] }}
          onClose={() => setNaming(undefined)}
        />
      )}
      <div className="filters">
        <Finder label="Find a route target" value={find} onChange={setFind} />
        <label className="check">
          <input type="checkbox" checked={unknown} onChange={(e) => setUnknown(e.target.checked)} />
          Only unknown ones{totals !== undefined && `, ${count(totals.unknown)}`}
        </label>
      </div>
      <Load of={targets} rows={12}>
        {({ items: rows, counted_at }) => {
          return rows.length === 0 ? (
            <Empty title={find === "" && !unknown ? "No route target seen yet" : "No route target matches"}>
              <p>They appear once a router sends VPN or EVPN routes.</p>
            </Empty>
          ) : (
            <>
              <Counted at={counted_at} />
              <Table
                label="Route targets"
                rows={rows}
                pages={pages}
                id={(t) => t.route_target}
                columns={[
                  { head: "Route target", cell: (t) => <Find q={`rt:${t.route_target}`}>{t.route_target}</Find> },
                  { head: "Exported by", cell: (t) => <Refs of={t.exported_by} /> },
                  { head: "Imported by", cell: (t) => <Refs of={t.imported_by} /> },
                  {
                    head: "Catalog",
                    cell: (t) =>
                      t.exported_by.length + t.imported_by.length > 0 ? (
                        "Known"
                      ) : operator ? (
                        <button type="button" className="link" onClick={() => setNaming(t.route_target)}>
                          Name this VRF
                        </button>
                      ) : (
                        <Status tone="warning">Unknown</Status>
                      ),
                  },
                  { head: "Families", cell: (t) => t.families.map(familyName).join(", ") },
                  {
                    head: "Routers",
                    num: true,
                    cell: (t) => <span title={t.next_hops.join(", ")}>{t.next_hops.length}</span>,
                  },
                  {
                    head: "Distinguishers",
                    num: true,
                    cell: (t) => <span title={t.rds.join(", ")}>{t.rds.length}</span>,
                  },
                  { head: "Routes", num: true, cell: (t) => count(t.routes) },
                ]}
              />
            </>
          );
        }}
      </Load>
    </>
  );
}
