import { type CSSProperties, useState } from "react";
import { call, client, type EgressShare, query } from "../lib/api";
import { FAMILIES } from "../lib/bgp";
import { count } from "../lib/format";
import { type PageOf, useServerPages } from "../lib/rows";
import { term } from "../lib/scope";
import { Choice, Counted, Empty, Finder, Load, SelectField, Table } from "../ui/base";
import { Find } from "../ui/route";

const COLUMNS = 10;
type Family = "ipv4-unicast" | "ipv6-unicast" | "vpnv4" | "vpnv6" | "l2vpn-evpn";
const SHOWN: Family[] = ["ipv4-unicast", "ipv6-unicast", "vpnv4", "vpnv6", "l2vpn-evpn"];

function percent(x: number): string {
  if (x === 0) return "";
  return x < 0.01 ? "<1%" : `${Math.floor(x * 100)}%`;
}

const Cell = ({ of }: { of: number }) => (
  <span className="heat" style={{ "--share": of } as CSSProperties}>
    {percent(of)}
  </span>
);

type By = "location" | "router";
interface SharePage extends PageOf<EgressShare> {
  exits: string[];
  others: number;
  located: boolean;
  counted_at: string;
}

export function Egress() {
  const [family, setFamily] = useState<Family>("ipv4-unicast");
  const [chosen, setBy] = useState<By>();
  const [q, setQ] = useState("");
  const [order, setOrder] = useState<{ by: string; down: boolean }>();
  const ask = async (by: By, cursor: string, limit: number): Promise<SharePage> => {
    const offset = Number(cursor);
    const p = await call(
      client.GET("/api/v1/analytics/egress/shares", {
        params: {
          query: {
            ...query({ q }),
            ...(order !== undefined && { sort: order.by, desc: order.down }),
            family,
            by,
            exits: COLUMNS,
            offset,
            limit,
          },
        },
      }),
    );
    return { ...p, next: offset + p.items.length < p.total ? String(offset + limit) : undefined };
  };
  const [shares, pages] = useServerPages<EgressShare, SharePage>(["egress", family, chosen, q, order], async (c, n) => {
    const p = await ask(chosen ?? "location", c, n);
    // Where nobody said where the routers stand, one row for all of them says nothing.
    return chosen === undefined && !p.located ? ask("router", c, n) : p;
  });
  const by = chosen ?? (shares.data?.located === false ? "router" : "location");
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
        <Choice<By>
          label="Rows"
          value={by}
          options={[
            ["location", "By location"],
            ["router", "By router"],
          ]}
          onChange={(v) => {
            setBy(v);
            setOrder(undefined);
          }}
        />
        <Finder label={by === "location" ? "Find a location" : "Find a router"} value={q} onChange={setQ} />
      </div>
      <Load of={shares} rows={12}>
        {(e) =>
          e.items.length === 0 ? (
            <Empty title={q === "" ? "No router has routes in this table" : "Nothing matches"} />
          ) : (
            <section>
              <Counted at={e.counted_at} />
              <Table<EgressShare>
                label="Egress routers"
                rows={e.items}
                pages={pages}
                order={{
                  by: order?.by ?? "name",
                  down: order?.down ?? false,
                  set: (o, down) => setOrder({ by: o, down }),
                }}
                id={(l) => l.name}
                columns={[
                  {
                    head: by === "location" ? "Location" : "Router",
                    by: "name",
                    cell: (l) =>
                      l.name === "" ? (
                        <span className="quiet">No location</span>
                      ) : (
                        <Find q={term(by, l.name)}>{l.name}</Find>
                      ),
                  },
                  ...(by === "location"
                    ? [{ head: "Routers", num: true, by: "routers", cell: (l: EgressShare) => count(l.routers) }]
                    : []),
                  ...e.exits.map((exit, i) => ({
                    head: exit,
                    num: true,
                    by: exit,
                    cell: (l: EgressShare) => <Cell of={(l.uses[i] ?? 0) / Math.max(1, l.destinations)} />,
                  })),
                  ...(e.others > 0
                    ? [
                        {
                          head: `${count(e.others)} others`,
                          num: true,
                          cell: (l: EgressShare) => <Cell of={l.others / Math.max(1, l.destinations)} />,
                        },
                      ]
                    : []),
                ]}
              />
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
