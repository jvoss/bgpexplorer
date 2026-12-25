import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { type APIKey, call, client, query } from "../../lib/api";
import { ago, stamp } from "../../lib/format";
import { useServerPages } from "../../lib/rows";
import {
  Confirm,
  Dialog,
  Empty,
  errorText,
  Finder,
  Load,
  Notice,
  SelectField,
  Status,
  Table,
  TextField,
} from "../../ui/base";
import { one } from "../../lib/scope";
import { ROLES } from "./People";

const NEVER = "0";
const LIVES: [string, string][] = [
  ["30", "30 days"],
  ["90", "90 days"],
  ["180", "180 days"],
  ["365", "One year"],
];

interface KeyFormProps {
  lasting: boolean;
  /** Makes a key for the person who is signed in, rather than a shared one. */
  own?: boolean;
  onClose: () => void;
}

const LIMITS = [
  ["viewer", "Only look"],
  ["operator", "The same as me, without administration"],
] as const;

export function KeyForm({ lasting, own = false, onClose }: KeyFormProps) {
  const [name, setName] = useState("");
  const [role, setRole] = useState<"viewer" | "operator">("viewer");
  const [days, setDays] = useState("90");
  const queries = useQueryClient();
  const create = useMutation({
    mutationFn: () => {
      const body = { name, role, expires_in_days: Number(days) };
      return call(own ? client.POST("/api/v1/auth/keys", { body }) : client.POST("/api/v1/api-keys", { body }));
    },
    onSuccess: () => queries.invalidateQueries({ queryKey: [own ? "own-keys" : "api-keys"] }),
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    create.mutate();
  };
  if (create.data !== undefined) {
    return (
      <Dialog title="API key created" onClose={onClose}>
        <p>Copy the key now, it is not shown again. Send it as a bearer token.</p>
        <p className="secret">{create.data.secret}</p>
        <div className="actions">
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        </div>
      </Dialog>
    );
  }
  return (
    <Dialog title="Create API key" onClose={onClose}>
      <form onSubmit={submit}>
        {create.error !== null && <Notice tone="critical">{errorText(create.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} hint="What uses the key" required />
        <SelectField
          label={own ? "It can" : "Role"}
          value={role}
          options={own ? LIMITS : ROLES.filter((r): r is readonly ["viewer" | "operator", string] => r[0] !== "admin")}
          onChange={setRole}
        />
        <SelectField
          label="Expires after"
          value={days}
          options={lasting ? [...LIVES, [NEVER, "Never"]] : LIVES}
          onChange={setDays}
          {...(days === NEVER ? { hint: "It works until somebody revokes it" } : {})}
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={create.isPending}>
            Create key
          </button>
        </div>
      </form>
    </Dialog>
  );
}

export function KeyState({ of: k }: { of: APIKey }) {
  if (k.revoked_at !== undefined) return <Status tone="neutral">Revoked</Status>;
  if (k.expires_at === undefined) return <Status tone="info">Never expires</Status>;
  if (new Date(k.expires_at) < new Date()) return <Status tone="neutral">Expired</Status>;
  return <Status tone="good">Until {stamp(k.expires_at).slice(0, 11)}</Status>;
}

const STATES = [
  ["", "Any"],
  ["usable", "Usable"],
  ["ended", "Revoked or expired"],
] as const;

export function Keys() {
  const { q = "", state = "" } = useSearch({ from: "/admin/$part" });
  const navigate = useNavigate({ from: "/admin/$part" });
  const set = (part: Record<string, string>) =>
    void navigate({ search: (s) => query({ ...s, ...part }), replace: true });
  const [adding, setAdding] = useState(false);
  const [revoking, setRevoking] = useState<APIKey>();
  const queries = useQueryClient();
  const [keys, pages] = useServerPages(["api-keys", q, state], async (before, limit) => {
    const p = await call(
      client.GET("/api/v1/api-keys", {
        params: {
          query: query({
            q,
            state: one(state, ["usable", "ended"]),
            before: before === "" ? undefined : Number(before),
            limit,
          }),
        },
      }),
    );
    return { ...p, next: p.items.length === limit ? String(p.items.at(-1)?.id) : undefined };
  });
  const revoke = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/api-keys/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRevoking(undefined);
      await queries.invalidateQueries({ queryKey: ["api-keys"] });
    },
  });
  return (
    <section>
      <div className="head">
        <h2>API keys</h2>
        <p>Shared keys for tools, and the personal keys that people made on their own page.</p>
        <button type="button" onClick={() => setAdding(true)}>
          Create shared key
        </button>
      </div>
      <div className="filters">
        <Finder label="Key" placeholder="Name or creator" value={q} onChange={(v) => set({ q: v })} />
        <SelectField label="State" value={state} options={STATES} onChange={(v) => set({ state: v })} />
      </div>
      {adding && <KeyForm lasting={keys.data?.lasting_allowed === true} onClose={() => setAdding(false)} />}
      {revoking !== undefined && (
        <Confirm
          title={`Revoke ${revoking.name}?`}
          action="Revoke key"
          busy={revoke.isPending}
          error={revoke.error}
          onConfirm={() => revoke.mutate(revoking.id)}
          onClose={() => setRevoking(undefined)}
        >
          Tools that use it lose access at once.
        </Confirm>
      )}
      <Load of={keys}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title={q === "" && state === "" ? "No API key yet" : "No API key matches"} />
          ) : (
            <Table<APIKey>
              label="API keys"
              rows={items}
              pages={pages}
              id={(k) => k.id}
              columns={[
                { head: "Name", cell: (k) => k.name },
                { head: "Starts with", cell: (k) => <span className="addr">{k.hint}</span> },
                { head: "Role", cell: (k) => k.role },
                { head: "Belongs to", cell: (k) => (k.personal ? k.created_by : `Shared, made by ${k.created_by}`) },
                { head: "State", cell: (k) => <KeyState of={k} /> },
                { head: "Last used", cell: (k) => (k.last_used_at === undefined ? "Never" : ago(k.last_used_at)) },
                {
                  head: "Action",
                  cell: (k) =>
                    k.revoked_at === undefined && (
                      <button type="button" className="link" onClick={() => setRevoking(k)}>
                        Revoke
                      </button>
                    ),
                },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
