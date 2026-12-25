import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { call, client } from "../lib/api";
import { familyName } from "../lib/bgp";
import { count } from "../lib/format";
import { useCan } from "../lib/session";
import { Empty, Load, Status, Table } from "../ui/base";
import { Find } from "../ui/route";
import { VRFForm } from "./VRFs";

function Refs({ of }: { of: { id: number; name: string }[] }) {
  return of.map((v, i) => (
    <span key={v.id}>
      {i > 0 && ", "}
      <Link to="/vrfs/$id" params={{ id: String(v.id) }}>
        {v.name}
      </Link>
    </span>
  ));
}

export function Targets() {
  const [naming, setNaming] = useState<string>();
  const operator = useCan("operator");
  const targets = useQuery({ queryKey: ["targets"], queryFn: () => call(client.GET("/api/v1/route-targets")) });
  return (
    <>
      <div className="head">
        <h1>Route targets</h1>
        <p>Every route target the collectors have seen, and the VRFs that use it.</p>
      </div>
      {naming !== undefined && (
        <VRFForm
          initial={{ name: "", import_targets: [naming], export_targets: [naming] }}
          onClose={() => setNaming(undefined)}
        />
      )}
      <Load of={targets}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No route target seen yet">
              <p>They appear once a router sends VPN or EVPN routes.</p>
            </Empty>
          ) : (
            <Table
              label="Route targets"
              rows={l.items}
              id={(t) => t.route_target}
              columns={[
                { head: "Route target", cell: (t) => <Find q={`rt:${t.route_target}`}>{t.route_target}</Find> },
                { head: "Exported by", cell: (t) => <Refs of={t.exported_by} /> },
                { head: "Imported by", cell: (t) => <Refs of={t.imported_by} /> },
                {
                  head: "Catalog",
                  cell: (t) =>
                    t.exported_by.length + t.imported_by.length > 0 ? (
                      "Known"
                    ) : operator ? (
                      <button type="button" className="link" onClick={() => setNaming(t.route_target)}>
                        Name this VRF
                      </button>
                    ) : (
                      <Status tone="warning">Unknown</Status>
                    ),
                },
                { head: "Families", cell: (t) => t.families.map(familyName).join(", ") },
                {
                  head: "Routers",
                  num: true,
                  cell: (t) => <span title={t.next_hops.join(", ")}>{t.next_hops.length}</span>,
                },
                {
                  head: "Distinguishers",
                  num: true,
                  cell: (t) => <span title={t.rds.join(", ")}>{t.rds.length}</span>,
                },
                { head: "Routes", num: true, cell: (t) => count(t.routes) },
              ]}
            />
          )
        }
      </Load>
    </>
  );
}
