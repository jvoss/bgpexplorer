import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { type ASRange, call, client } from "../lib/api";
import { ago, count } from "../lib/format";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Load, Notice, Status, Table, TextField } from "../ui/base";
import { Find } from "../ui/route";

const numbers = (r: ASRange): string => (r.first === r.last ? `AS${r.first}` : `AS${r.first} to AS${r.last}`);

function NameForm({ of, onClose }: { of: ASRange | undefined; onClose: () => void }) {
  const [first, setFirst] = useState(of === undefined ? "" : String(of.first));
  const [last, setLast] = useState(of === undefined || of.last === of.first ? "" : String(of.last));
  const [name, setName] = useState(of?.name ?? "");
  const [description, setDescription] = useState(of?.description ?? "");
  const [ours, setOurs] = useState(of?.ours ?? false);
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const body = { first: Number(first), name, description, ours, ...(last !== "" && { last: Number(last) }) };
      return of === undefined
        ? call(client.POST("/api/v1/as-names/own", { body }))
        : call(client.PUT("/api/v1/as-names/own/{id}", { params: { path: { id: of.id } }, body }));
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
    <Dialog title={of === undefined ? "Name an AS" : `Edit ${of.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="AS number" type="number" value={first} onChange={setFirst} required />
        <TextField
          label="Last AS number of a range"
          type="number"
          value={last}
          onChange={setLast}
          hint="Leave empty to name one AS. In a range, narrower entries go first"
        />
        <TextField label="Name" value={name} onChange={setName} required />
        <TextField label="Description" value={description} onChange={setDescription} />
        <label className="check">
          <input type="checkbox" checked={ours} onChange={(e) => setOurs(e.target.checked)} />
          <span>
            One of our own networks
            <span className="hint">Its prefixes are watched under Insights</span>
          </span>
        </label>
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save name
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function PublicList({ names, loaded }: { names: number; loaded: string | undefined }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const load = useMutation({
    mutationFn: async (file: File) => {
      const list = await file.text();
      return call(client.PUT("/api/v1/as-names/public", { body: { list } }));
    },
    onSuccess: () => queries.invalidateQueries(),
  });
  return (
    <section>
      <h2>Public names</h2>
      {loaded === undefined ? (
        <p>None yet.</p>
      ) : (
        <p>
          <Status tone="good">{count(names)} names</Status>, loaded {ago(loaded)}
        </p>
      )}
      {load.error !== null && <Notice tone="critical">{errorText(load.error)}</Notice>}
      {operator && (
        <label className="upload">
          Load a list from a file
          <input
            type="file"
            accept=".txt,.csv,text/plain,text/csv"
            disabled={load.isPending}
            onChange={(e) => {
              const file = e.target.files?.[0];
              if (file !== undefined) load.mutate(file);
              e.target.value = "";
            }}
          />
        </label>
      )}
      <p className="hint">
        One AS per line, such as <code>13335 CLOUDFLARENET, US</code>. RIPE NCC publishes such a list as asn.txt. The
        server can fetch it every day by itself when BGPX_AS_NAMES_SOURCE names its address.
      </p>
    </section>
  );
}

export function ASNames() {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [editing, setEditing] = useState<{ of: ASRange | undefined }>();
  const [removing, setRemoving] = useState<ASRange>();
  const own = useQuery({ queryKey: ["own-names"], queryFn: () => call(client.GET("/api/v1/as-names/own")) });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/as-names/own/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries();
    },
  });
  return (
    <>
      <div className="head">
        <h1>AS names</h1>
        <p>What AS numbers are called, on every page and in the search.</p>
      </div>
      {editing !== undefined && <NameForm of={editing.of} onClose={() => setEditing(undefined)} />}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete name"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          {numbers(removing)} goes back to the public name, if there is one.
        </Confirm>
      )}
      <Load of={own}>
        {(o) => (
          <>
            <section>
              <div className="head">
                <h2>Your names</h2>
                <p>For numbers you use yourself, or to call a network what you call it.</p>
                {operator && (
                  <button type="button" className="primary" onClick={() => setEditing({ of: undefined })}>
                    Add name
                  </button>
                )}
              </div>
              {o.items.length === 0 ? (
                <Empty title="No name of your own yet">
                  <p>Name a customer, a private AS or a whole range. Your names go before the public ones.</p>
                </Empty>
              ) : (
                <Table<ASRange>
                  label="Your names"
                  rows={o.items}
                  id={(r) => r.id}
                  find={(r) => `${numbers(r)} ${r.name} ${r.description}`}
                  columns={[
                    {
                      head: "AS",
                      sort: (r) => r.first,
                      cell: (r) => (r.first === r.last ? <Find q={`AS${r.first}`}>{numbers(r)}</Find> : numbers(r)),
                    },
                    { head: "Name", sort: (r) => r.name, cell: (r) => r.name },
                    { head: "Whose", sort: (r) => (r.ours ? 0 : 1), cell: (r) => (r.ours ? "Ours" : "") },
                    { head: "Description", wide: true, cell: (r) => r.description },
                    ...(operator
                      ? [
                          {
                            head: "Actions",
                            cell: (r: ASRange) => (
                              <span className="row-actions">
                                <button type="button" className="link" onClick={() => setEditing({ of: r })}>
                                  Edit
                                </button>
                                <button type="button" className="link" onClick={() => setRemoving(r)}>
                                  Delete
                                </button>
                              </span>
                            ),
                          },
                        ]
                      : []),
                  ]}
                />
              )}
            </section>
            <PublicList names={o.public} loaded={o.public_loaded_at} />
          </>
        )}
      </Load>
    </>
  );
}
