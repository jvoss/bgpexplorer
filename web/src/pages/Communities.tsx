import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { call, client, type CommunityName } from "../lib/api";
import { ago, count } from "../lib/format";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Load, Notice, Status, Table, TextField } from "../ui/base";
import { Find } from "../ui/route";

function CommunityForm({ of, onClose }: { of: CommunityName | undefined; onClose: () => void }) {
  const [pattern, setPattern] = useState(of?.pattern ?? "");
  const [text, setText] = useState(of?.text ?? "");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const body = { pattern, text };
      return of === undefined
        ? call(client.POST("/api/v1/communities/own", { body }))
        : call(client.PUT("/api/v1/communities/own/{id}", { params: { path: { id: of.id } }, body }));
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
    <Dialog title={of === undefined ? "Explain a community" : `Edit ${of.pattern}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField
          label="Community"
          value={pattern}
          onChange={setPattern}
          placeholder="64500:100 or 64500:1:100"
          hint="A standard community has two numbers, a large one three. For many at once, write a range as in 64500:100-199, x for one digit, or nnn for any number"
          required
        />
        <TextField
          label="Meaning"
          value={text}
          onChange={setText}
          placeholder="Learned from a customer"
          hint="$0, $1 and so on stand for what x and nnn match"
          required
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save meaning
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function PublicList({ entries, loaded }: { entries: number; loaded: string | undefined }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const load = useMutation({
    mutationFn: async (file: File) => {
      const list = await file.text();
      return call(client.PUT("/api/v1/communities/public", { body: { list } }));
    },
    onSuccess: () => queries.invalidateQueries(),
  });
  return (
    <section>
      <h2>Communities of other networks</h2>
      {loaded === undefined ? (
        <p>None yet.</p>
      ) : (
        <p>
          <Status tone="good">{count(entries)} entries</Status>, loaded {ago(loaded)}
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
        One per line, such as <code>174:21000,Learned in North America</code>. NLNOG collects what several hundred
        networks publish. The server can fetch that list every day by itself when BGPX_COMMUNITIES_SOURCE names its
        address.
      </p>
    </section>
  );
}

export function Communities() {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [editing, setEditing] = useState<{ of: CommunityName | undefined }>();
  const [removing, setRemoving] = useState<CommunityName>();
  const own = useQuery({ queryKey: ["own-communities"], queryFn: () => call(client.GET("/api/v1/communities/own")) });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/communities/own/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries();
    },
  });
  return (
    <>
      <div className="head">
        <h1>Communities</h1>
        <p>What standard and large communities mean. Pages and the API show it with every route.</p>
      </div>
      {editing !== undefined && <CommunityForm of={editing.of} onClose={() => setEditing(undefined)} />}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.pattern}?`}
          action="Delete meaning"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Routes keep the community. It only loses its explanation.
        </Confirm>
      )}
      <Load of={own}>
        {(o) => (
          <>
            <section>
              <div className="head">
                <h2>Your communities</h2>
                {operator && (
                  <button type="button" className="primary" onClick={() => setEditing({ of: undefined })}>
                    Add community
                  </button>
                )}
              </div>
              {o.items.length === 0 ? (
                <Empty title="No community explained yet">
                  <p>Write down what the communities in your routing policy mean, so that nobody has to look it up.</p>
                </Empty>
              ) : (
                <Table<CommunityName>
                  label="Your communities"
                  rows={o.items}
                  id={(c) => c.id}
                  find={(c) => `${c.pattern} ${c.text}`}
                  columns={[
                    {
                      head: "Community",
                      sort: (c) => c.pattern,
                      cell: (c) =>
                        /^[\d:]+$/.test(c.pattern) ? (
                          <Find q={`community:${c.pattern}`}>{c.pattern}</Find>
                        ) : (
                          <span className="addr">{c.pattern}</span>
                        ),
                    },
                    {
                      head: "Kind",
                      sort: (c) => c.pattern.split(":").length,
                      cell: (c) => (c.pattern.split(":").length === 3 ? "Large" : "Standard"),
                    },
                    { head: "Meaning", wide: true, sort: (c) => c.text, cell: (c) => c.text },
                    ...(operator
                      ? [
                          {
                            head: "Actions",
                            cell: (c: CommunityName) => (
                              <span className="row-actions">
                                <button type="button" className="link" onClick={() => setEditing({ of: c })}>
                                  Edit
                                </button>
                                <button type="button" className="link" onClick={() => setRemoving(c)}>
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
            <PublicList entries={o.public} loaded={o.public_loaded_at} />
          </>
        )}
      </Load>
    </>
  );
}
