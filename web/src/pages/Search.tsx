import { keepPreviousData, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { call, client, type Found as Destination, query, type Route } from "../lib/api";
import { familyName, viewName } from "../lib/bgp";
import { ago, count, plural } from "../lib/format";
import { timed } from "../lib/live";
import { useAccess } from "../lib/session";
import { type PageOf, useServerPages } from "../lib/rows";
import { ASPath, RouteLink } from "../ui/route";
import { Choice, Empty, Load, Table } from "../ui/base";

const HELP: [string, string][] = [
  ["10.1.2.3", "Longest match for an address"],
  ["within:10.0.0.0/8", "Everything inside a prefix"],
  ["covering:10.1.2.0/24", "Everything that contains a prefix"],
  ["AS65000", "AS anywhere in the path"],
  ["origin:65000", "Originated by an AS"],
  ['path:"^65000_65001_"', "Regular expression over the path"],
  ["rt:65000:100", "Route target"],
  ["vrf:NAME", "Routes a VRF imports"],
  ["location:Berlin", "Every router at a location"],
  ["router:pe1 rib:loc-rib", "One router, one table"],
  ["table:global", "Outside every VPN, also table:vpn and table:evpn"],
  ["table:evpn 10.60.1.0/24", "IP prefix in EVPN"],
  ["type:5 vni:50001", "EVPN route type and VNI. Type 5 carries IP prefixes"],
  ["00:50:56:aa:bb:cc", "MAC address"],
  ["med:>100 localpref:200", "Compare numbers. Also pathlen, aigp and mobility"],
  ["attr:otc", "Routes with an attribute: med, atomic, cluster, pmsi, sid, tunnel and more"],
  ["attr:other", "Routes with an attribute that has no field of its own"],
  ["attr:99=dead", "Attribute by type number, with bytes its value contains"],
  ["aggregator:65000", "Also originator, encap, rmac, gw and code:igp"],
];

export function SearchHelp() {
  return (
    <details className="search-help">
      <summary>What can I search for?</summary>
      <dl>
        {HELP.map(([q, what]) => (
          <div key={q}>
            <dt>
              <code>{q}</code>
            </dt>
            <dd>{what}</dd>
          </div>
        ))}
      </dl>
      <p className="hint">
        Terms combine: every one of them must match. Only family: and location: can be repeated to mean any of them.
      </p>
    </details>
  );
}

export function Search() {
  const { q = "", by = "destination", at } = useSearch({ from: "/search" });
  const navigate = useNavigate({ from: "/search" });
  const { full } = useAccess();
  const totals = useQuery({
    queryKey: ["count", q, at],
    queryFn: () => call(client.GET("/api/v1/routes/count", { params: { query: query({ q, at }) } })),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  return (
    <>
      <div className="head">
        <h1>{q === "" ? "All routes" : <span className="addr">{q}</span>}</h1>
        <p>
          {totals.data !== undefined &&
            `${plural(totals.data.destinations, "destination")}, ${plural(totals.data.paths, "path")}`}
        </p>
      </div>
      {full && (
        <div className="filters">
          <Choice
            label="Show"
            value={by}
            options={[
              ["destination", "Destinations"],
              ["path", "Every path"],
            ]}
            onChange={(v) => void navigate({ search: (s) => query({ ...s, by: v === "path" ? v : undefined }) })}
          />
          <Link className="button" to="/changes" search={query({ q })}>
            Watch changes
          </Link>
        </div>
      )}
      <SearchHelp />
      {by === "path" && full ? <ByPath key={q} q={q} at={at} /> : <ByDestination key={q} q={q} at={at} />}
    </>
  );
}

interface ListProps {
  q: string;
  at: string | undefined;
}

/** What both lists share: what to say without any. */
function Found<T>({
  of,
  at,
  children,
}: {
  of: UseQueryResult<PageOf<T>>;
  at: string | undefined;
  children: (rows: T[]) => ReactNode;
}) {
  return (
    <Load of={of}>
      {({ items }) =>
        items.length === 0 ? (
          <Empty title={at === undefined ? "No route matches" : "No route matched at that time"}>
            <p>Check the spelling, or take a term away.</p>
          </Empty>
        ) : (
          children(items)
        )
      }
    </Load>
  );
}

export function ByDestination({ q, at }: ListProps) {
  const [of, pages] = useServerPages<Destination>(
    ["found", q, at],
    async (cursor, limit) => {
      const p = await call(
        client.GET("/api/v1/routes/destinations", { params: { query: query({ q, at, cursor, limit }) } }),
      );
      return { items: p.items, next: p.next_cursor };
    },
    timed(at),
  );
  return (
    <Found<Destination> of={of} at={at}>
      {(rows) => (
        <Table<Destination>
          label="Destinations"
          rows={rows}
          pages={pages}
          id={(d) => `${d.family}|${d.rd ?? ""}|${d.nlri}`}
          columns={[
            { head: "Destination", cell: (d) => <RouteLink route={d} at={at} /> },
            { head: "Family", cell: (d) => familyName(d.family) },
            { head: "Distinguisher", cell: (d) => d.rd ?? "" },
            { head: "Routers", num: true, cell: (d) => count(d.routers) },
            { head: "Origin", cell: (d) => d.origin_asns.map((o) => `AS${o}`).join(", ") },
            {
              head: "AS paths",
              wide: true,
              cell: (d) => (
                <>
                  {d.as_paths[0]}
                  {d.as_path_count > 1 && <span className="hint"> and {d.as_path_count - 1} more</span>}
                </>
              ),
            },
            { head: "Next hops", num: true, cell: (d) => count(d.next_hop_count) },
            { head: "Changed", cell: (d) => ago(d.changed_at) },
          ]}
        />
      )}
    </Found>
  );
}

function ByPath({ q, at }: ListProps) {
  const [of, pages] = useServerPages<Route>(
    ["routes", q, at],
    async (cursor, limit) => {
      const p = await call(client.GET("/api/v1/routes", { params: { query: query({ q, at, cursor, limit }) } }));
      return { items: p.items, next: p.next_cursor };
    },
    timed(at),
  );
  return (
    <Found<Route> of={of} at={at}>
      {(rows) => (
        <Table<Route>
          label="Routes"
          rows={rows}
          pages={pages}
          id={(r) => r.id}
          columns={[
            { head: "Destination", cell: (r) => <RouteLink route={r} at={at} /> },
            { head: "Family", cell: (r) => familyName(r.family) },
            { head: "Distinguisher", cell: (r) => r.rd ?? "" },
            { head: "Router", cell: (r) => r.router_name },
            { head: "Seen in", cell: (r) => viewName(r) },
            { head: "Next hop", cell: (r) => <span className="addr">{r.next_hop}</span> },
            { head: "AS path", wide: true, cell: (r) => <ASPath route={r} /> },
            { head: "Changed", cell: (r) => ago(r.changed_at) },
          ]}
        />
      )}
    </Found>
  );
}
