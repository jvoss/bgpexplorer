import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import type { paths } from "../gen/api";
import { call, client, query } from "../lib/api";
import { evpnType, FAMILIES, familyName } from "../lib/bgp";
import { ago, count } from "../lib/format";
import { Bars, Lines } from "../ui/Chart";
import { Choice, Empty, Load, SelectField, Table } from "../ui/base";
import { AS, Community, Find, RouteLink } from "../ui/route";

const RANGES = [
  ["1", "1 h"],
  ["6", "6 h"],
  ["24", "24 h"],
  ["168", "7 days"],
  ["720", "30 days"],
] as const;
type Range = (typeof RANGES)[number][0];

type Family = NonNullable<
  NonNullable<paths["/api/v1/analytics/distribution/{by}"]["get"]["parameters"]["query"]>["family"]
>;
type By =
  | "origin_as"
  | "transit_as"
  | "neighbor_as"
  | "next_hop"
  | "community"
  | "route_target"
  | "prefix_length"
  | "as_path_length"
  | "evpn_type"
  | "vni";

const as = (k: string) => <AS n={Number(k)} />;
const GROUPS: { by: By; title: string; label: (k: string) => React.ReactNode }[] = [
  { by: "origin_as", title: "Origin AS", label: (k) => <AS n={Number(k)} q={`origin:${k}`} /> },
  { by: "transit_as", title: "Transit AS", label: as },
  { by: "neighbor_as", title: "Neighbor AS", label: as },
  { by: "next_hop", title: "Next hop", label: (k) => <Find q={`nh:${k}`}>{k}</Find> },
  { by: "community", title: "Community", label: (k) => <Community of={k} /> },
  { by: "route_target", title: "Route target", label: (k) => <Find q={`rt:${k}`}>{k}</Find> },
  { by: "prefix_length", title: "Prefix length", label: (k) => `/${k}` },
  { by: "as_path_length", title: "AS path length", label: (k) => (k === "0" ? "Local" : `${k} AS`) },
  { by: "evpn_type", title: "EVPN route type", label: (k) => `${k} ${evpnType(Number(k))}` },
  { by: "vni", title: "VNI", label: (k) => <Find q={`vni:${k}`}>{k}</Find> },
];

function Distribution({ by, title, label, family }: (typeof GROUPS)[number] & { family: string }) {
  const q = useQuery({
    queryKey: ["distribution", by, family],
    queryFn: () =>
      call(
        client.GET("/api/v1/analytics/distribution/{by}", {
          params: { path: { by }, query: { ...(family !== "" && { family: family as Family }), limit: 12 } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  if (q.data?.items.length === 0) return null;
  return (
    <section>
      <h3>{title}</h3>
      <Load of={q}>
        {(d) => (
          <Bars unit="destinations" rows={d.items.map((b) => ({ key: b.key, label: label(b.key), value: b.count }))} />
        )}
      </Load>
    </section>
  );
}

export function Analytics() {
  const [range, setRange] = useState<Range>("6");
  const [family, setFamily] = useState("");
  const params = () => ({
    query: { ...query({ family, points: 120 }), from: new Date(Date.now() - Number(range) * 3_600_000).toISOString() },
  });
  const churn = useQuery({
    queryKey: ["churn", range, family],
    queryFn: () => call(client.GET("/api/v1/analytics/churn", { params: params() })),
    placeholderData: keepPreviousData,
  });
  const sizes = useQuery({
    queryKey: ["sizes", range, family],
    queryFn: () => call(client.GET("/api/v1/analytics/sizes", { params: params() })),
    placeholderData: keepPreviousData,
  });
  const flapping = useQuery({
    queryKey: ["flapping", range],
    queryFn: () =>
      call(
        client.GET("/api/v1/analytics/flapping", {
          params: { query: { hours: Math.min(Number(range), 168), limit: 20 } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  const table = useMemo(() => {
    const times = [...new Set(sizes.data?.items.map((p) => p.time))];
    const families = [...new Set(sizes.data?.items.map((p) => p.family))];
    const at = new Map(sizes.data?.items.map((p) => [p.family + p.time, p.routes]));
    return families.map((f) => ({ family: f, times, values: times.map((t) => at.get(f + t) ?? 0) }));
  }, [sizes.data]);
  return (
    <>
      <div className="head">
        <h1>Analytics</h1>
      </div>
      <div className="filters">
        <Choice label="Time range" value={range} options={RANGES} onChange={setRange} />
        <SelectField
          label="Family"
          value={family}
          options={[["", "All families"], ...Object.entries(FAMILIES)]}
          onChange={setFamily}
        />
      </div>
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
      <section>
        <h2>Table size</h2>
        <Load of={sizes}>
          {() =>
            table.length === 0 ? (
              <Empty title="No measurement in this range yet">
                <p>Table sizes are measured every few minutes.</p>
              </Empty>
            ) : (
              <div className="multiples">
                {table.map((t) => (
                  <div key={t.family}>
                    <h3>{familyName(t.family)}</h3>
                    <Lines
                      label={`${familyName(t.family)} table size`}
                      unit="paths"
                      times={t.times}
                      series={[{ name: "Paths", color: "var(--series-1)", values: t.values }]}
                    />
                  </div>
                ))}
              </div>
            )
          }
        </Load>
      </section>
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
      <section>
        <h2>What the tables hold now</h2>
        <p>Destinations by attribute, largest first. In a large network these numbers can be some minutes old.</p>
        <div className="multiples">
          {GROUPS.map((g) => (
            <Distribution key={g.by} {...g} family={family} />
          ))}
        </div>
      </section>
    </>
  );
}
