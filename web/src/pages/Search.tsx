import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { call, client, query, type Route } from "../lib/api";
import { FAMILIES, familyName, viewName } from "../lib/bgp";
import { ago, plural } from "../lib/format";
import { ASPath, RouteLink } from "../ui/route";
import { Empty, errorText, Notice, SelectField, Table } from "../ui/base";

const HELP: [string, string][] = [
  ["10.1.2.3", "Longest match for an address"],
  ["within:10.0.0.0/8", "Everything inside a prefix"],
  ["covering:10.1.2.0/24", "Everything that contains a prefix"],
  ["AS65000", "AS anywhere in the path"],
  ["origin:65000", "Originated by an AS"],
  ['path:"^65000_65001_"', "Regular expression over the path"],
  ["rt:65000:100", "Route target"],
  ["vrf:NAME", "Routes a VRF imports"],
  ["router:pe1 rib:loc-rib", "One router, one table"],
  ["00:50:56:aa:bb:cc", "MAC address"],
  ["vni:10010 type:2", "VNI and EVPN route type"],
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
      <p className="hint">Terms combine: every one of them must match.</p>
    </details>
  );
}

export function Search() {
  const { q = "", family = "", at } = useSearch({ from: "/search" });
  const navigate = useNavigate({ from: "/search" });
  const pages = useInfiniteQuery({
    queryKey: ["routes", q, family, at],
    initialPageParam: "",
    queryFn: ({ pageParam }) =>
      call(
        client.GET("/api/v1/routes", { params: { query: query({ q, family, at, cursor: pageParam, limit: 100 }) } }),
      ),
    getNextPageParam: (p) => p.next_cursor,
    placeholderData: keepPreviousData,
  });
  const totals = useQuery({
    queryKey: ["count", q, family, at],
    queryFn: () => call(client.GET("/api/v1/routes/count", { params: { query: query({ q, family, at }) } })),
    placeholderData: keepPreviousData,
  });
  const rows = pages.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <div className="head">
        <h1>{q === "" ? "All routes" : <span className="addr">{q}</span>}</h1>
        <p>
          {totals.data !== undefined &&
            `${plural(totals.data.destinations, "destination")}, ${plural(totals.data.paths, "path")}`}
        </p>
      </div>
      <div className="filters">
        <SelectField
          label="Family"
          value={family}
          options={[["", "All families"], ...Object.entries(FAMILIES)]}
          onChange={(v) => void navigate({ search: (s) => ({ ...s, family: v === "" ? undefined : v }) as typeof s })}
        />
        <Link className="button" to="/changes" search={query({ q, family })}>
          Watch changes
        </Link>
      </div>
      <SearchHelp />
      {pages.error !== null && <Notice tone="critical">{errorText(pages.error)}</Notice>}
      {pages.isPending && <p className="loading">Loading</p>}
      {pages.data !== undefined && rows.length === 0 && (
        <Empty title={at === undefined ? "No route matches" : "No route matched at that time"}>
          <p>Check the spelling, widen the search, or choose another family.</p>
        </Empty>
      )}
      {rows.length > 0 && (
        <div className={pages.isPlaceholderData ? "stale" : undefined}>
          <Table<Route>
            label="Routes"
            rows={rows}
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
          {pages.hasNextPage && (
            <button type="button" disabled={pages.isFetchingNextPage} onClick={() => void pages.fetchNextPage()}>
              Show more routes
            </button>
          )}
        </div>
      )}
    </>
  );
}
