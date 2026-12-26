import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { call, client, type Fleet, query } from "../../lib/api";
import { useASLabels } from "../../lib/asnames";
import { exitName, neighbors, routeName, RPKI } from "../../lib/bgp";
import { plural } from "../../lib/format";
import { timed } from "../../lib/live";
import { kindsQuery } from "../../lib/queries";
import { useAccess } from "../../lib/session";
import { Status, Table } from "../../ui/base";
import type { useExitColors } from "../../ui/exits";
import { PathCell } from "../../ui/PathCell";
import { AS, Community } from "../../ui/route";

export function Paths({
  of,
  color,
  at,
}: {
  of: Fleet;
  color: ReturnType<typeof useExitColors>;
  at: string | undefined;
}) {
  const as = useASLabels(neighbors(of.exits));
  const { full } = useAccess();
  const kinds = useQuery({ ...kindsQuery, enabled: full });
  const rpki = kinds.data?.items.find((k) => k.kind === "rpki-invalid")?.enabled !== false;
  const route = of.paths[0]?.route;
  const key = { family: route?.family ?? "", nlri: route?.nlri ?? "", rd: route?.rd, at };
  const detail = useQuery({
    enabled: full,
    queryKey: ["detail", key],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/detail", {
          params: { query: { ...query(key), family: key.family, nlri: key.nlri } },
        }),
      ),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  return (
    <section>
      <div className="head">
        <h2>Paths in use</h2>
        <p>{plural(of.paths.length, "different path")}</p>
      </div>
      {(detail.data?.origins ?? []).map((o) => {
        const state = RPKI[o.state] ?? { name: o.state, tone: "neutral" as const };
        return (
          <p key={o.asn}>
            Originated by <AS n={o.asn} q={`origin:${o.asn}`} />{" "}
            {rpki && o.state !== "unknown" && <Status tone={state.tone}>{state.name}</Status>}
            {(rpki ? o.roas : []).map((r) => (
              <span key={`${r.prefix}-${r.asn}-${r.max_length}`} className="hint">
                {" "}
                AS{r.asn} may announce {r.prefix} up to /{r.max_length}
              </span>
            ))}
          </p>
        );
      })}
      <Table
        label="Paths in use"
        rows={of.paths}
        id={(p) => p.route.id}
        columns={[
          { head: "Routers", num: true, cell: (p) => p.routers },
          {
            head: "Leaves through",
            cell: (p) =>
              p.exits.map((i) => {
                const e = of.exits[i];
                return e === undefined ? null : (
                  <span key={i} className="exit-tag">
                    <span className="swatch" style={{ background: color(e) }} />
                    {exitName(e, as)}
                  </span>
                );
              }),
          },
          { head: "Destination", cell: (p) => routeName(p.route.nlri) },
          { head: "AS path", cell: (p) => <PathCell path={p.route.as_path} /> },
          {
            head: "Reflected by",
            cell: (p) =>
              p.route.cluster_list.length === 0 ? "" : <span className="addr">{p.route.cluster_list.join(" ")}</span>,
          },
          { head: "Local pref", num: true, cell: (p) => p.route.local_pref ?? "" },
          { head: "MED", num: true, cell: (p) => p.route.med ?? "" },
          {
            head: "Communities",
            wide: true,
            cell: (p) => (
              <ul className="plain">
                {[...p.route.communities, ...p.route.large_communities].map((c) => (
                  <li key={c}>
                    <Community of={c} />
                  </li>
                ))}
              </ul>
            ),
          },
        ]}
      />
    </section>
  );
}
