import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useId, useState } from "react";
import { call, client, type Maintenance } from "../lib/api";
import { fromInput, stamp, toInput } from "../lib/format";
import { peersQuery } from "../lib/queries";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Field, Load, Notice, Status, Table, TextField } from "./base";

const HOUR = 3_600_000;

/** Adds names one by one, with suggestions. Networks have too many routers for a list to tick. */
function Names({
  label,
  hint,
  known,
  value,
  onChange,
}: {
  label: string;
  hint?: string;
  known: string[];
  value: string[];
  onChange: (v: string[]) => void;
}) {
  const [text, setText] = useState("");
  const list = useId();
  const add = (v: string) => {
    if (v !== "" && !value.includes(v)) onChange([...value, v]);
    setText("");
  };
  return (
    <>
      <Field label={label} {...(hint === undefined ? {} : { hint })}>
        {(id, by) => (
          <>
            <input
              id={id}
              aria-describedby={by}
              list={list}
              value={text}
              autoComplete="off"
              onChange={(e) => (known.includes(e.target.value) ? add(e.target.value) : setText(e.target.value))}
              onKeyDown={(e) => {
                if (e.key !== "Enter" || text === "") return;
                e.preventDefault();
                add(text.trim());
              }}
              onBlur={() => add(text.trim())}
            />
            <datalist id={list}>
              {known.slice(0, 1000).map((k) => (
                <option key={k} value={k} />
              ))}
            </datalist>
          </>
        )}
      </Field>
      {value.length > 0 && (
        <ul className="tags scroll">
          {value.map((v) => (
            <li key={v}>
              {v}{" "}
              <button
                type="button"
                className="link"
                aria-label={`Remove ${v}`}
                onClick={() => onChange(value.filter((x) => x !== v))}
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function MaintenanceForm({ of, onClose }: { of: Maintenance | undefined; onClose: () => void }) {
  const [now] = useState(() => Date.now());
  const [name, setName] = useState(of?.name ?? "");
  const [from, setFrom] = useState(toInput(of?.starts_at ?? now).slice(0, 16));
  const [to, setTo] = useState(toInput(of?.ends_at ?? now + 2 * HOUR).slice(0, 16));
  const [routers, setRouters] = useState(of?.routers ?? []);
  const [locations, setLocations] = useState(of?.locations ?? []);
  const peers = useQuery(peersQuery);
  const queries = useQueryClient();
  const distinct = (xs: (string | undefined)[]) =>
    [...new Set(xs)].flatMap((x) => (x === undefined || x === "" ? [] : [x])).toSorted();
  const save = useMutation({
    mutationFn: () => {
      const body = { name, starts_at: fromInput(from) ?? "", ends_at: fromInput(to) ?? "", routers, locations };
      return of === undefined
        ? call(client.POST("/api/v1/maintenance", { body }))
        : call(client.PUT("/api/v1/maintenance/{id}", { params: { path: { id: of.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["maintenance"] });
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={of === undefined ? "Plan maintenance" : `Edit ${of.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} placeholder="Replace line card in Frankfurt" required />
        <div className="pair">
          {(
            [
              ["Start, UTC", from, setFrom],
              ["End, UTC", to, setTo],
            ] as const
          ).map(([label, value, set]) => (
            <Field key={label} label={label}>
              {(id) => (
                <input id={id} type="datetime-local" value={value} required onChange={(e) => set(e.target.value)} />
              )}
            </Field>
          ))}
        </div>
        <Names
          label="Locations"
          known={distinct((peers.data?.items ?? []).map((p) => p.location))}
          value={locations}
          onChange={setLocations}
        />
        <Names
          label="Routers"
          hint="With neither locations nor routers, every alert waits"
          known={distinct((peers.data?.items ?? []).map((p) => p.router_name))}
          value={routers}
          onChange={setRouters}
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save maintenance
          </button>
        </div>
      </form>
    </Dialog>
  );
}

const about = (m: Maintenance): string => {
  const all = [...m.locations, ...m.routers];
  if (all.length === 0) return "The whole network";
  return all.length > 4 ? `${all.slice(0, 4).join(", ")} and ${all.length - 4} more` : all.join(", ");
};

/** Planned work, during which alerts wait. */
export function MaintenanceWindows() {
  const operator = useCan("operator");
  const [now] = useState(() => Date.now());
  const [editing, setEditing] = useState<{ of: Maintenance | undefined }>();
  const [removing, setRemoving] = useState<Maintenance>();
  const queries = useQueryClient();
  const planned = useQuery({ queryKey: ["maintenance"], queryFn: () => call(client.GET("/api/v1/maintenance")) });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/maintenance/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries({ queryKey: ["maintenance"] });
    },
  });
  return (
    <section>
      <div className="head">
        <h2>Maintenance</h2>
        <p>Alerts about routers you work on wait, and are sent at the end if the problem is still there.</p>
        {operator && (
          <button type="button" onClick={() => setEditing({ of: undefined })}>
            Plan maintenance
          </button>
        )}
      </div>
      {editing !== undefined && <MaintenanceForm of={editing.of} onClose={() => setEditing(undefined)} />}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete maintenance"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Alerts that wait for it are sent right away.
        </Confirm>
      )}
      <Load of={planned}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="Nothing planned" />
          ) : (
            <Table<Maintenance>
              label="Maintenance"
              rows={l.items}
              id={(m) => m.id}
              find={(m) => `${m.name} ${about(m)}`}
              columns={[
                {
                  head: "State",
                  cell: (m) =>
                    new Date(m.ends_at).getTime() < now ? (
                      <Status tone="neutral">Over</Status>
                    ) : new Date(m.starts_at).getTime() <= now ? (
                      <Status tone="warning">Alerts wait</Status>
                    ) : (
                      <Status tone="info">Planned</Status>
                    ),
                },
                {
                  head: "Name",
                  sort: (m) => m.name,
                  cell: (m) => (
                    <>
                      {m.name} {m.reference !== undefined && <span className="hint">{m.reference}</span>}
                    </>
                  ),
                },
                { head: "About", wide: true, cell: about },
                { head: "Start", sort: (m) => m.starts_at, cell: (m) => stamp(m.starts_at) },
                { head: "End", sort: (m) => m.ends_at, cell: (m) => stamp(m.ends_at) },
                ...(operator
                  ? [
                      {
                        head: "Actions",
                        cell: (m: Maintenance) => (
                          <span className="row-actions">
                            <button type="button" className="link" onClick={() => setEditing({ of: m })}>
                              Edit
                            </button>
                            <button type="button" className="link" onClick={() => setRemoving(m)}>
                              Delete
                            </button>
                          </span>
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
