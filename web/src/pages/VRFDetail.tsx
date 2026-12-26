import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useState } from "react";
import { call, client } from "../lib/api";
import { familyName } from "../lib/bgp";
import { ago, count, plural } from "../lib/format";
import { useOwners } from "../lib/owners";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { Confirm, Empty, Finder, Load, Table } from "../ui/base";
import { Find } from "../ui/route";
import { ByDestination } from "./Search";
import { VRFForm } from "./VRFs";

function Names({ of }: { of: { id: number; name: string; customer?: string }[] }) {
  const [shown, setShown] = useState(15);
  if (of.length === 0) return <p className="hint">No other VRF.</p>;
  return (
    <ul className="plain">
      {of.slice(0, shown).map((v) => (
        <li key={v.id}>
          <Link to="/vrfs/$id" params={{ id: String(v.id) }}>
            {v.name}
          </Link>{" "}
          <span className="hint">{v.customer}</span>
        </li>
      ))}
      {of.length > shown && (
        <li>
          <button type="button" onClick={() => setShown(Infinity)}>
            Show {of.length - shown} more
          </button>
        </li>
      )}
    </ul>
  );
}

export function VRFDetail() {
  const { id } = useParams({ from: "/vrfs/$id" });
  const path = { id: Number(id) };
  const [open, setOpen] = useState<"edit" | "delete">();
  const [find, setFind] = useState("");
  const operator = useCan("operator");
  const navigate = useNavigate();
  const queries = useQueryClient();
  const vrf = useQuery({
    queryKey: ["vrf", id],
    queryFn: () => call(client.GET("/api/v1/vrfs/{id}", { params: { path } })),
  });
  const owner = useOwners(vrf.data?.members.map((m) => m.next_hop) ?? []);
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
          <section>
            <h2>
              Routes{" "}
              <span className="quiet">{`${plural(totals.destinations, "destination")}, ${plural(totals.paths, "path")}`}</span>
            </h2>
            <Finder
              label="Find in this VRF"
              placeholder="10.10.3.7, within:10.0.0.0/8, origin:65000, location:Berlin"
              value={find}
              onChange={setFind}
            />
            <ByDestination key={find} q={`${term("vrf", v.name)} ${find}`.trim()} at={undefined} />
          </section>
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
                find={(m) => `${m.next_hop} ${owner(m.next_hop) ?? ""} ${m.rd} ${m.route_targets.join(" ")}`}
                columns={[
                  { head: "Next hop", cell: (m) => <Find q={`nh:${m.next_hop}`}>{m.next_hop}</Find> },
                  {
                    head: "Known as",
                    cell: (m) => owner(m.next_hop)?.replace("Belongs to ", ""),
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
