import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useState } from "react";
import { call, client } from "../lib/api";
import { familyName } from "../lib/bgp";
import { ago, count, plural } from "../lib/format";
import { useCan } from "../lib/session";
import { Confirm, Empty, Load, Table } from "../ui/base";
import { Find, nextHopOwner } from "../ui/route";
import { VRFForm } from "./VRFs";

function Names({ of }: { of: { id: number; name: string; customer?: string }[] }) {
  if (of.length === 0) return <p className="hint">No other VRF.</p>;
  return (
    <ul className="plain">
      {of.map((v) => (
        <li key={v.id}>
          <Link to="/vrfs/$id" params={{ id: String(v.id) }}>
            {v.name}
          </Link>{" "}
          <span className="hint">{v.customer}</span>
        </li>
      ))}
    </ul>
  );
}

export function VRFDetail() {
  const { id } = useParams({ from: "/vrfs/$id" });
  const path = { id: Number(id) };
  const [open, setOpen] = useState<"edit" | "delete">();
  const operator = useCan("operator");
  const navigate = useNavigate();
  const queries = useQueryClient();
  const vrf = useQuery({
    queryKey: ["vrf", id],
    queryFn: () => call(client.GET("/api/v1/vrfs/{id}", { params: { path } })),
  });
  const peers = useQuery({ queryKey: ["peers"], queryFn: () => call(client.GET("/api/v1/peers")) });
  const remove = useMutation({
    mutationFn: () => call(client.DELETE("/api/v1/vrfs/{id}", { params: { path } })),
    onSuccess: async () => {
      await navigate({ to: "/vrfs" });
      await queries.invalidateQueries({ queryKey: ["vrfs"] });
      await queries.invalidateQueries({ queryKey: ["topology"] });
    },
  });
  return (
    <Load of={vrf}>
      {({ vrf: v, totals, members, sources, targets }) => (
        <>
          <div className="head">
            <h1>{v.name}</h1>
            <p>{[v.customer, v.description].filter(Boolean).join(". ")}</p>
            {operator && (
              <div className="actions">
                <button type="button" onClick={() => setOpen("edit")}>
                  Edit
                </button>
                <button type="button" onClick={() => setOpen("delete")}>
                  Delete
                </button>
              </div>
            )}
          </div>
          {open === "edit" && <VRFForm id={v.id} initial={v} onClose={() => setOpen(undefined)} />}
          {open === "delete" && (
            <Confirm
              title={`Delete ${v.name}?`}
              action="Delete VRF"
              busy={remove.isPending}
              error={remove.error}
              onConfirm={() => remove.mutate()}
              onClose={() => setOpen(undefined)}
            >
              It disappears from the catalog. Collected routes stay.
            </Confirm>
          )}
          <p className="verdict">
            <Find q={`vrf:"${v.name}"`}>
              {plural(totals.destinations, "destination")} over {plural(totals.paths, "path")}
            </Find>
          </p>
          <section>
            <h2>Routers that export into it</h2>
            {members.length === 0 ? (
              <Empty title="No route carries its export targets">
                <p>Either no router exports into this VRF, or the collector does not receive these routes.</p>
              </Empty>
            ) : (
              <Table
                label="Routers with this VRF"
                rows={members}
                id={(m) => `${m.next_hop}${m.rd}${m.family}`}
                columns={[
                  { head: "Next hop", cell: (m) => <Find q={`nh:${m.next_hop}`}>{m.next_hop}</Find> },
                  {
                    head: "Known as",
                    cell: (m) => nextHopOwner(m.next_hop, peers.data?.items ?? [])?.replace("Belongs to ", ""),
                  },
                  { head: "Distinguisher", cell: (m) => <Find q={`rd:${m.rd}`}>{m.rd}</Find> },
                  { head: "Family", cell: (m) => familyName(m.family) },
                  { head: "Labels or VNIs", cell: (m) => m.labels.slice(0, 6).join(", ") },
                  { head: "Exports with", cell: (m) => m.route_targets.join(" ") },
                  { head: "Routes", num: true, cell: (m) => count(m.routes) },
                  { head: "Last change", cell: (m) => ago(m.last_change) },
                ]}
              />
            )}
          </section>
          <div className="columns">
            <section>
              <h2>Learns routes from</h2>
              <Names of={sources} />
              <p className="hint">Imports {v.import_targets.join(", ") || "nothing"}</p>
            </section>
            <section>
              <h2>Gives routes to</h2>
              <Names of={targets} />
              <p className="hint">Exports {v.export_targets.join(", ") || "nothing"}</p>
            </section>
          </div>
        </>
      )}
    </Load>
  );
}
