import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { paths } from "../gen/api";
import { call, client } from "../lib/api";
import { evpnType, FAMILIES } from "../lib/bgp";
import { Bars } from "../ui/Chart";
import { Choice, Load, SelectField } from "../ui/base";
import { AS, Community, Find } from "../ui/route";
import { LeastStable, type Range, RANGES, RouteChanges, TableSizes } from "../ui/Trends";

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
      <RouteChanges of={{ range, family }} />
      <TableSizes of={{ range, family }} />
      <LeastStable of={{ range }} />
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
