import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, type Person, query } from "../../lib/api";
import { ago, plural, stamp } from "../../lib/format";
import { one } from "../../lib/scope";
import { useServerPages } from "../../lib/rows";
import { meQuery } from "../../lib/session";
import { Dialog, Empty, errorText, Finder, Load, Notice, SelectField, Status, Table, TextField } from "../../ui/base";
import { Passwords } from "./Passwords";

type Role = "viewer" | "operator" | "admin";

export const ROLES: readonly (readonly [Role, string])[] = [
  ["viewer", "Viewer, can look at everything"],
  ["operator", "Operator, can also edit VRFs, rules and anomalies"],
  ["admin", "Administrator, can also manage the site"],
];

export const ACCESS: Record<Person["access"], string> = {
  none: "No access",
  limited: "Limited",
  viewer: "Viewer",
  operator: "Operator",
  admin: "Administrator",
};
export const ACCESS_KEYS = Object.keys(ACCESS) as Person["access"][];
export const ACCESS_FILTER = [["", "Any"], ...Object.entries(ACCESS)] as [string, string][];

export function AccessOf({ of: p }: { of: Pick<Person, "access" | "rule_name"> }) {
  return p.access === "none" ? <Status tone="neutral">{ACCESS.none}</Status> : <>{ACCESS[p.access]}</>;
}

/** Where somebody's access comes from. */
const source = (p: Person): string =>
  p.sso ? (p.access === "none" ? "No rule matches" : (p.rule_name ?? "Server settings")) : "Set here";

function AddForm({ onClose }: { onClose: () => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => call(client.POST("/api/v1/users", { body: { username, password, role } })),
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["people"] });
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title="Add account" onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <p>People who use single sign-on need no account here. Theirs appears when they first sign in.</p>
        <TextField label="Username" value={username} onChange={setUsername} autoComplete="off" required />
        <SelectField label="Role" value={role} options={ROLES} onChange={setRole} />
        <TextField
          label="Password"
          type="password"
          value={password}
          onChange={setPassword}
          autoComplete="new-password"
          hint="At least 12 characters"
          required
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Add account
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function Manage({ person: p, onClose }: { person: Person; onClose: () => void }) {
  const me = useQuery(meQuery);
  const [password, setPassword] = useState("");
  const [revoke, setRevoke] = useState(false);
  const [done, setDone] = useState("");
  const queries = useQueryClient();
  const path = { path: { id: p.id } };
  const act = useMutation({
    mutationFn: async (job: { run: () => Promise<unknown>; said: string; stay?: boolean }) => job.run(),
    onSuccess: async (_, { said, stay }) => {
      await queries.invalidateQueries({ queryKey: ["people"] });
      if (stay === true) setDone(said);
      else onClose();
    },
  });
  const update = (role: Role, disabled: boolean) =>
    act.mutate({
      said: "",
      run: () => call(client.PATCH("/api/v1/users/{id}", { params: path, body: { role, disabled } })),
    });
  const role: Role = p.role === "limited" ? "viewer" : p.role;
  const self = p.username === me.data?.name;
  const setNew = (e: SubmitEvent) => {
    e.preventDefault();
    act.mutate({
      said: "Password set. Every session of this account was signed out.",
      stay: true,
      run: () =>
        call(client.PUT("/api/v1/users/{id}/password", { params: path, body: { password, revoke_keys: revoke } })),
    });
  };
  return (
    <Dialog title={p.username} onClose={onClose}>
      <div className="stack wide">
        {act.error !== null && <Notice tone="critical">{errorText(act.error)}</Notice>}
        {done !== "" && <Notice tone="good">{done}</Notice>}
        <dl className="facts">
          <div className="fact">
            <dt>Access</dt>
            <dd>
              <AccessOf of={p} />
            </dd>
          </div>
          <div className="fact">
            <dt>Comes from</dt>
            <dd>{source(p)}</dd>
          </div>
          <div className="fact">
            <dt>Last sign-in</dt>
            <dd>{p.last_login_at === undefined ? "Never" : stamp(p.last_login_at)}</dd>
          </div>
          <div className="fact">
            <dt>Signed in now</dt>
            <dd>{plural(p.sessions, "session")}</dd>
          </div>
        </dl>
        {p.sso && (
          <>
            <h3>Groups</h3>
            {p.groups.length === 0 ? (
              <p className="quiet">The identity provider sent none.</p>
            ) : (
              <ul className="tags scroll">
                {p.groups.map((g) => (
                  <li key={g}>
                    <Link to="/admin/$part" params={{ part: "people" }} search={{ group: g }} onClick={onClose}>
                      {g}
                    </Link>
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
        {!p.sso && (
          <>
            <SelectField label="Role" value={role} options={ROLES} onChange={(r) => update(r, p.disabled)} />
            <form onSubmit={setNew} className="stack wide">
              <TextField
                label="New password"
                type="password"
                value={password}
                onChange={setPassword}
                autoComplete="new-password"
                hint="At least 12 characters"
                required
              />
              <label className="check">
                <input type="checkbox" checked={revoke} onChange={(e) => setRevoke(e.target.checked)} /> Also revoke the
                API keys of this account
              </label>
              <button type="submit" disabled={act.isPending}>
                Set password
              </button>
            </form>
          </>
        )}
        <div className="actions">
          <Link
            className="button"
            to="/admin/$part"
            params={{ part: "audit" }}
            search={{ who: p.username }}
            onClick={onClose}
          >
            Show activity
          </Link>
          <button
            type="button"
            disabled={p.sessions === 0 || act.isPending}
            onClick={() =>
              act.mutate({
                said: "",
                run: () => call(client.DELETE("/api/v1/users/{id}/sessions", { params: path })),
              })
            }
          >
            Sign out everywhere
          </button>
          {!self && (
            <button
              type="button"
              className={p.disabled ? undefined : "danger"}
              disabled={act.isPending}
              onClick={() => update(role, !p.disabled)}
            >
              {p.disabled ? "Enable account" : "Disable account"}
            </button>
          )}
          <button type="button" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </Dialog>
  );
}

const KINDS = [
  ["", "Any"],
  ["sso", "Single sign-on"],
  ["local", "Password"],
] as const;
const STATES = [
  ["", "Any"],
  ["active", "Active"],
  ["disabled", "Disabled"],
  ["30", "Unused for 30 days"],
  ["90", "Unused for 90 days"],
] as const;

export function People() {
  const { q = "", group, access = "", kind = "", state = "" } = useSearch({ from: "/admin/$part" });
  const navigate = useNavigate({ from: "/admin/$part" });
  const set = (part: Record<string, string>) =>
    void navigate({ search: (s) => query({ ...s, ...part }), replace: true });
  const [open, setOpen] = useState<"new" | Person>();
  const idle = /^\d+$/.test(state);
  const [people, pages] = useServerPages<Person>(["people", q, group, access, kind, state], async (after, limit) => {
    const p = await call(
      client.GET("/api/v1/users", {
        params: {
          query: query({
            q,
            group,
            access: one(access, ACCESS_KEYS),
            kind: one(kind, ["sso", "local"]),
            state: one(state, ["active", "disabled"]),
            idle_days: idle ? Number(state) : undefined,
            after,
            limit,
          }),
        },
      }),
    );
    return { ...p, next: p.items.length === limit ? p.items.at(-1)?.username : undefined };
  });
  return (
    <section>
      <div className="head">
        <h2>People</h2>
        <p>{people.data?.total !== undefined && plural(people.data.total, "account")}</p>
        <button type="button" onClick={() => setOpen("new")}>
          Add account
        </button>
      </div>
      <Passwords />
      <div className="filters">
        <Finder label="Name" placeholder="Part of a name" value={q} onChange={(v) => set({ q: v })} />
        <SelectField label="Access" value={access} options={ACCESS_FILTER} onChange={(v) => set({ access: v })} />
        <SelectField label="Signs in with" value={kind} options={KINDS} onChange={(v) => set({ kind: v })} />
        <SelectField label="State" value={state} options={STATES} onChange={(v) => set({ state: v })} />
        {group !== undefined && (
          <button type="button" onClick={() => set({ group: "" })}>
            Group: {group}, show all
          </button>
        )}
      </div>
      {open === "new" && <AddForm onClose={() => setOpen(undefined)} />}
      {typeof open === "object" && <Manage person={open} onClose={() => setOpen(undefined)} />}
      <Load of={people}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title="No account matches" />
          ) : (
            <Table<Person>
              label="People"
              rows={items}
              pages={pages}
              id={(p) => p.id}
              columns={[
                {
                  head: "Name",
                  cell: (p) => (
                    <button type="button" className="link" onClick={() => setOpen(p)}>
                      {p.username}
                    </button>
                  ),
                },
                { head: "Access", cell: (p) => <AccessOf of={p} /> },
                { head: "Comes from", cell: source },
                { head: "Signs in with", cell: (p) => (p.sso ? "Single sign-on" : "Password") },
                {
                  head: "Groups",
                  wide: true,
                  cell: (p) =>
                    `${p.groups.slice(0, 3).join(", ")}${p.groups.length > 3 ? ` and ${p.groups.length - 3} more` : ""}`,
                },
                { head: "Last sign-in", cell: (p) => (p.last_login_at === undefined ? "Never" : ago(p.last_login_at)) },
                {
                  head: "State",
                  cell: (p) =>
                    p.disabled ? <Status tone="neutral">Disabled</Status> : <Status tone="good">Active</Status>,
                },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
