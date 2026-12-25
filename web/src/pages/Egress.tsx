import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { type CSSProperties, useState } from "react";
import { call, client, type EgressRow } from "../lib/api";
import { FAMILIES } from "../lib/bgp";
import { count } from "../lib/format";
import { term } from "../lib/scope";
import { Choice, Empty, Load, SelectField, Table } from "../ui/base";
import { Find } from "../ui/route";

const COLUMNS = 10;
type Family = "ipv4-unicast" | "ipv6-unicast" | "vpnv4" | "vpnv6" | "l2vpn-evpn";
const SHOWN: Family[] = ["ipv4-unicast", "ipv6-unicast", "vpnv4", "vpnv6", "l2vpn-evpn"];

interface Line {
  name: string;
  routers: number;
  destinations: number;
  uses: Map<string, number>;
}

/** Adds up the routers of each location, or keeps them apart. Those without a location come last. */
export function lines(rows: EgressRow[], by: "location" | "router"): Line[] {
  const groups = Map.groupBy(rows, (r) => (by === "router" ? r.router : r.location));
  return [...groups]
    .map(([name, rs]) => {
      const uses = new Map<string, number>();
      for (const r of rs) for (const u of r.uses) uses.set(u.egress, (uses.get(u.egress) ?? 0) + u.destinations);
      return { name, routers: rs.length, destinations: rs.reduce((n, r) => n + r.destinations, 0), uses };
    })
    .toSorted((a, b) => Number(a.name === "") - Number(b.name === "") || a.name.localeCompare(b.name));
}

const share = (l: Line, egress: string): number => (l.uses.get(egress) ?? 0) / Math.max(1, l.destinations);

function percent(x: number): string {
  if (x === 0) return "";
  return x < 0.01 ? "<1%" : `${Math.floor(x * 100)}%`;
}

const Cell = ({ of }: { of: number }) => (
  <span className="heat" style={{ "--share": of } as CSSProperties}>
    {percent(of)}
  </span>
);

function Overview({ rows }: { rows: EgressRow[] }) {
  const located = rows.some((r) => r.location !== "");
  const [chosen, setBy] = useState<"location" | "router">();
  const by = chosen ?? (located ? "location" : "router");
  const list = lines(rows, by);
  const totals = new Map<string, number>();
  for (const r of rows) for (const u of r.uses) totals.set(u.egress, (totals.get(u.egress) ?? 0) + u.destinations);
  const ranked = [...totals].toSorted((a, b) => b[1] - a[1]).map(([name]) => name);
  const columns = ranked.slice(0, COLUMNS);
  const rest = ranked.slice(COLUMNS);
  return (
    <>
      {located && (
        <Choice
          label="Rows"
          value={by}
          options={[
            ["location", "By location"],
            ["router", "By router"],
          ]}
          onChange={setBy}
        />
      )}
      <Table<Line>
        key={by}
        label="Egress routers"
        rows={list}
        id={(l) => l.name}
        find={(l) => l.name}
        columns={[
          {
            head: by === "location" ? "Location" : "Router",
            sort: (l) => l.name,
            cell: (l) =>
              l.name === "" ? <span className="quiet">No location</span> : <Find q={term(by, l.name)}>{l.name}</Find>,
          },
          ...(by === "location"
            ? [{ head: "Routers", num: true, sort: (l: Line) => l.routers, cell: (l: Line) => count(l.routers) }]
            : []),
          ...columns.map((e) => ({
            head: e,
            num: true,
            sort: (l: Line) => share(l, e),
            cell: (l: Line) => <Cell of={share(l, e)} />,
          })),
          ...(rest.length > 0
            ? [
                {
                  head: `${count(rest.length)} others`,
                  num: true,
                  cell: (l: Line) => <Cell of={rest.reduce((n, e) => n + share(l, e), 0)} />,
                },
              ]
            : []),
        ]}
      />
    </>
  );
}

export function Egress() {
  const [family, setFamily] = useState<Family>("ipv4-unicast");
  const egress = useQuery({
    queryKey: ["egress", family],
    queryFn: () => call(client.GET("/api/v1/analytics/egress", { params: { query: { family } } })),
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <div className="head">
        <h1>Egress</h1>
        <p>
          Where traffic leaves your network. Each column is a router of yours, and the numbers say what share of its
          destinations a row sends out through it.
        </p>
      </div>
      <div className="filters">
        <SelectField
          label="Table"
          value={family}
          options={SHOWN.map((f) => [f, FAMILIES[f] ?? f] as const)}
          onChange={setFamily}
        />
      </div>
      <Load of={egress}>
        {(e) =>
          e.items.length === 0 ? (
            <Empty title="No router has routes in this table" />
          ) : (
            <section>
              <Overview rows={e.items} />
              <p className="hint">
                A name is the router that owns the next hop. An address is a next hop that no peered router owns. The
                routes are counted, not the traffic.
              </p>
            </section>
          )
        }
      </Load>
    </>
  );
}
