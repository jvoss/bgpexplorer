import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, query, type Topology, type VRF, type VRFInput } from "../lib/api";
import { count, plural } from "../lib/format";
import { useServerPages } from "../lib/rows";
import { useCan } from "../lib/session";
import { ReportedVRFs } from "./ReportedVRFs";
import { Dialog, Empty, errorText, Finder, Load, Notice, Table, TextField } from "../ui/base";

const split = (s: string): string[] => s.split(/[\s,]+/).filter(Boolean);

export function VRFForm({ initial, id, onClose }: { initial?: VRFInput; id?: number; onClose: () => void }) {
  const [name, setName] = useState(initial?.name ?? "");
  const [customer, setCustomer] = useState(initial?.customer ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [imports, setImports] = useState((initial?.import_targets ?? []).join(" "));
  const [exports, setExports] = useState((initial?.export_targets ?? []).join(" "));
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const body = { name, customer, description, import_targets: split(imports), export_targets: split(exports) };
      return id === undefined
        ? call(client.POST("/api/v1/vrfs", { body }))
        : call(client.PUT("/api/v1/vrfs/{id}", { params: { path: { id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries();
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={id === undefined ? "Add VRF" : `Edit ${initial?.name ?? "VRF"}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} required />
        <TextField
          label="Customer"
          value={customer}
          onChange={setCustomer}
          hint="Leaks between different customers raise an anomaly"
        />
        <TextField label="Description" value={description} onChange={setDescription} />
        <TextField
          label="Import targets"
          value={imports}
          onChange={setImports}
          hint="Separate several with spaces, like 65000:100 65000:200"
        />
        <TextField label="Export targets" value={exports} onChange={setExports} />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save VRF
          </button>
        </div>
      </form>
    </Dialog>
  );
}

/** Shows which VRFs take routes from which, one square per pair. */
export function Matrix({ of }: { of: Topology }) {
  const shared = new Map(of.edges.map((e) => [`${e.from}>${e.to}`, e.route_targets]));
  // Most VPNs keep to themselves, and would only fill the matrix with blanks.
  const linked = new Set(of.edges.flatMap((e) => [e.from, e.to]));
  const vrfs = of.vrfs.filter((v) => linked.has(v.id));
  return (
    <div className="table matrix" role="region" aria-label="Route exchange between VRFs" tabIndex={0}>
      <table>
        <thead>
          <tr>
            <th scope="col">Routes from</th>
            {vrfs.map((v) => (
              <th key={v.id} scope="col">
                <span>{v.name}</span>
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {vrfs.map((from) => (
            <tr key={from.id}>
              <th scope="row">
                <Link to="/vrfs/$id" params={{ id: String(from.id) }}>
                  {from.name}
                </Link>
              </th>
              {vrfs.map((to) => {
                const rts = shared.get(`${from.id}>${to.id}`);
                if (from.id === to.id) return <td key={to.id} className="self" />;
                if (rts === undefined) return <td key={to.id} />;
                const other = from.customer !== to.customer;
                return (
                  <td key={to.id} title={`${to.name} imports ${rts.join(", ")} from ${from.name}`}>
                    <span className={other ? "cell other" : "cell"}>
                      <span className="sr">{other ? "Yes, another customer" : "Yes"}</span>
                    </span>
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** A larger matrix is a carpet that nobody can read. */
const MATRIX = 40;

export function VRFs() {
  const { find = "" } = useSearch({ from: "/vrfs" });
  const navigate = useNavigate({ from: "/vrfs" });
  const [adding, setAdding] = useState(false);
  const operator = useCan("operator");
  const [vrfs, pages] = useServerPages<VRF>(["vrfs", "list", find], async (after, limit) => {
    const p = await call(client.GET("/api/v1/vrfs", { params: { query: query({ q: find, after, limit }) } }));
    return { items: p.items, total: p.total, next: p.items.length === limit ? p.items.at(-1)?.name : undefined };
  });
  const topology = useQuery({
    queryKey: ["topology", find],
    queryFn: () => call(client.GET("/api/v1/vrfs/topology", { params: { query: query({ q: find, limit: MATRIX }) } })),
    placeholderData: keepPreviousData,
  });
  const total = vrfs.data?.total ?? 0;
  return (
    <>
      <div className="head">
        <h1>VRFs</h1>
        <p>{vrfs.data !== undefined && `${count(total)} ${find === "" ? "in the catalog" : "match"}`}</p>
        {operator && (
          <button type="button" className="primary" onClick={() => setAdding(true)}>
            Add VRF
          </button>
        )}
      </div>
      {adding && <VRFForm onClose={() => setAdding(false)} />}
      <Finder
        label="Find a VRF by name, customer, description or route target"
        value={find}
        onChange={(v) => void navigate({ search: query({ find: v }), replace: true })}
      />
      <Load of={vrfs} rows={12}>
        {({ items: rows }) => {
          if (rows.length === 0) {
            return find === "" ? (
              <Empty title="The catalog is empty">
                <p>
                  Add your VRFs with their route targets. Routes in the L2VPN and L3VPN tables are then sorted into
                  them. The <Link to="/route-targets">route targets page</Link> lists the ones already seen.
                </p>
              </Empty>
            ) : (
              <Empty title="No VRF matches" />
            );
          }
          return (
            <Table<VRF>
              label="VRFs"
              rows={rows}
              pages={pages}
              id={(v) => v.id}
              columns={[
                {
                  head: "Name",
                  cell: (v) => (
                    <Link to="/vrfs/$id" params={{ id: String(v.id) }}>
                      {v.name}
                    </Link>
                  ),
                },
                { head: "Customer", cell: (v) => v.customer },
                { head: "Description", wide: true, cell: (v) => v.description },
                { head: "Imports", cell: (v) => v.import_targets.join(" ") },
                { head: "Exports", cell: (v) => v.export_targets.join(" ") },
              ]}
            />
          );
        }}
      </Load>
      <ReportedVRFs find={find} />
      <Load of={topology}>
        {(t) =>
          t.edges.length === 0 ? null : (
            <section>
              <h2>Who learns routes from whom</h2>
              <p>
                {t.total > MATRIX && `Among the first ${MATRIX} VRFs. Search above to see others. `}
                {plural(t.edges.length, "pair")} of VRFs share routes. Read a row to see where a VRF&apos;s routes go.
              </p>
              <Matrix of={t} />
              <ul className="legend">
                <li>
                  <span className="cell" /> Same customer
                </li>
                <li>
                  <span className="cell other" /> Different customers
                </li>
              </ul>
            </section>
          )
        }
      </Load>
    </>
  );
}
