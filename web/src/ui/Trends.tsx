import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { call, client, query } from "../lib/api";
import { familyName } from "../lib/bgp";
import { ago, count } from "../lib/format";
import { Empty, Load, Table } from "./base";
import { Lines } from "./Chart";
import { RouteLink } from "./route";

export const RANGES = [
  ["1", "1 h"],
  ["6", "6 h"],
  ["24", "24 h"],
  ["168", "7 days"],
  ["720", "30 days"],
] as const;
export type Range = (typeof RANGES)[number][0];

/** What a chart is about. Without a router it is the whole network. */
export interface Scope {
  range: Range;
  family?: string;
  router?: string;
  /** One session of the router. */
  collector?: string;
  peer_id?: string;
}

const params = ({ range, ...only }: Scope) => ({
  query: { ...query({ ...only }), points: 120, from: new Date(Date.now() - Number(range) * 3_600_000).toISOString() },
});

export function RouteChanges({ of }: { of: Scope }) {
  const churn = useQuery({
    queryKey: ["churn", of],
    queryFn: () => call(client.GET("/api/v1/analytics/churn", { params: params(of) })),
    placeholderData: keepPreviousData,
  });
  return (
    <section>
      <h2>Route changes</h2>
      <Load of={churn}>
        {(c) => (
          <Lines
            label="Route changes over time"
            unit="per interval"
            times={c.items.map((p) => p.time)}
            series={[
              { name: "Announced", color: "var(--series-1)", values: c.items.map((p) => p.announces) },
              { name: "Withdrawn", color: "var(--series-2)", values: c.items.map((p) => p.withdraws) },
            ]}
          />
        )}
      </Load>
    </section>
  );
}

export function TableSizes({ of }: { of: Scope }) {
  const sizes = useQuery({
    queryKey: ["sizes", of],
    queryFn: () => call(client.GET("/api/v1/analytics/sizes", { params: params(of) })),
    placeholderData: keepPreviousData,
  });
  return (
    <section>
      <h2>Table size</h2>
      <Load of={sizes}>
        {({ items }) => {
          if (items.length === 0)
            return (
              <Empty title="No measurement in this range yet">
                <p>Table sizes are measured every few minutes.</p>
              </Empty>
            );
          const times = [...new Set(items.map((p) => p.time))];
          const at = new Map(items.map((p) => [p.family + p.time, p.routes]));
          return (
            <div className="multiples">
              {[...new Set(items.map((p) => p.family))].map((f) => (
                <div key={f}>
                  <h3>{familyName(f)}</h3>
                  <Lines
                    label={`${familyName(f)} table size`}
                    unit="paths"
                    times={times}
                    series={[{ name: "Paths", color: "var(--series-1)", values: times.map((t) => at.get(f + t) ?? 0) }]}
                  />
                </div>
              ))}
            </div>
          );
        }}
      </Load>
    </section>
  );
}

export function LeastStable({ of: { range, router } }: { of: Pick<Scope, "range" | "router"> }) {
  const flapping = useQuery({
    queryKey: ["flapping", range, router],
    queryFn: () =>
      call(
        client.GET("/api/v1/analytics/flapping", {
          params: { query: { ...query({ router }), hours: Math.min(Number(range), 168), limit: 20 } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  return (
    <section>
      <h2>Least stable routes</h2>
      <Load of={flapping}>
        {(f) =>
          f.items.length === 0 ? (
            <Empty title="No route changed repeatedly in this range" />
          ) : (
            <Table
              label="Least stable routes"
              rows={f.items}
              id={(r) => `${r.family}${r.rd ?? ""}${r.nlri}`}
              columns={[
                { head: "Destination", cell: (r) => <RouteLink route={r} /> },
                { head: "Family", cell: (r) => familyName(r.family) },
                { head: "Changes", num: true, cell: (r) => count(r.changes) },
                {
                  head: "Same path",
                  num: true,
                  cell: (r) => (
                    <>
                      {count(r.same_path)}
                      {r.attributes.length > 0 && <div className="hint">Changed {r.attributes.join(", ")}</div>}
                    </>
                  ),
                },
                { head: "Withdrawals", num: true, cell: (r) => count(r.withdraws) },
                { head: "Views", num: true, cell: (r) => count(r.peers) },
                { head: "Last change", cell: (r) => ago(r.last) },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}

const DROPS = [
  ["rejected", "Rejected"],
  ["as_loops", "AS loops"],
  ["originator_loops", "Originator loops"],
  ["cluster_loops", "Cluster loops"],
  ["confederation_loops", "Confederation loops"],
] as const;

/** What a router threw away, by its own count. */
export function Drops({ of, bmp }: { of: Scope & { router: string }; bmp: boolean }) {
  const drops = useQuery({
    queryKey: ["drops", of],
    queryFn: () => {
      const { query: q } = params(of);
      return call(client.GET("/api/v1/analytics/drops", { params: { query: { ...q, router: of.router } } }));
    },
    placeholderData: keepPreviousData,
    enabled: bmp,
  });
  return (
    <section>
      <h2>Dropped by the router</h2>
      {bmp ? (
        <Load of={drops}>
          {({ items }) => {
            if (items.length === 0)
              return (
                <Empty title="The router sent no statistics in this range">
                  <p>
                    Turn them on where BMP is configured, on FRRouting with <code>bmp stats interval 60000</code>.
                  </p>
                </Empty>
              );
            const some = DROPS.filter(([kind]) => items.some((p) => p[kind] > 0));
            if (some.length === 0) return <Empty title="The router dropped nothing in this range" />;
            return (
              <Lines
                label="Dropped by the router"
                unit="per interval"
                times={items.map((p) => p.time)}
                series={some.map(([kind, name], i) => ({
                  name,
                  color: `var(--strand-${i + 1})`,
                  values: items.map((p) => p[kind]),
                }))}
              />
            );
          }}
        </Load>
      ) : (
        <Empty title="Not known for this router">
          <p>What a router rejects only comes over BMP, and this one has only BGP sessions with a collector.</p>
        </Empty>
      )}
    </section>
  );
}
