import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client } from "../lib/api";
import { ago, stamp } from "../lib/format";
import { meQuery, useAccess, useCan } from "../lib/session";
import { AccessRules } from "./Access";
import { Confirm, Dialog, Empty, errorText, Load, Notice, SelectField, Status, Table, TextField } from "../ui/base";

type Role = "viewer" | "operator" | "admin";
const ROLES = [
  ["viewer", "Viewer, can look at everything"],
  ["operator", "Operator, can also edit VRFs, rules and anomalies"],
  ["admin", "Administrator, can also manage access"],
] as const;

function Password() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const change = useMutation({
    mutationFn: () =>
      call(client.PUT("/api/v1/auth/password", { body: { current_password: current, new_password: next } })),
    onSuccess: () => {
      setCurrent("");
      setNext("");
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    change.mutate();
  };
  return (
    <form className="narrow" onSubmit={submit}>
      {change.isSuccess && <Notice tone="good">Password changed. Your other sessions were signed out.</Notice>}
      {change.error !== null && <Notice tone="critical">{errorText(change.error)}</Notice>}
      <TextField
        label="Current password"
        type="password"
        value={current}
        onChange={setCurrent}
        autoComplete="current-password"
        required
      />
      <TextField
        label="New password"
        type="password"
        value={next}
        onChange={setNext}
        autoComplete="new-password"
        hint="At least 12 characters"
        required
      />
      <button type="submit" disabled={change.isPending}>
        Change password
      </button>
    </form>
  );
}

function KeyForm({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState("");
  const [role, setRole] = useState<"viewer" | "operator">("viewer");
  const [days, setDays] = useState("90");
  const queries = useQueryClient();
  const create = useMutation({
    mutationFn: () => call(client.POST("/api/v1/api-keys", { body: { name, role, expires_in_days: Number(days) } })),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["api-keys"] }),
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
        <SelectField label="Role" value={role} options={[ROLES[0], ROLES[1]]} onChange={setRole} />
        <TextField label="Days until it expires" type="number" value={days} onChange={setDays} required />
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

function Keys() {
  const [adding, setAdding] = useState(false);
  const [revoking, setRevoking] = useState<{ id: number; name: string }>();
  const queries = useQueryClient();
  const keys = useQuery({ queryKey: ["api-keys"], queryFn: () => call(client.GET("/api/v1/api-keys")) });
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
        <button type="button" onClick={() => setAdding(true)}>
          Create API key
        </button>
      </div>
      {adding && <KeyForm onClose={() => setAdding(false)} />}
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
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No API key yet" />
          ) : (
            <Table
              label="API keys"
              rows={l.items}
              id={(k) => k.id}
              columns={[
                { head: "Name", cell: (k) => k.name },
                { head: "Starts with", cell: (k) => <span className="addr">{k.hint}</span> },
                { head: "Role", cell: (k) => k.role },
                { head: "Created by", cell: (k) => k.created_by },
                { head: "Expires", cell: (k) => stamp(k.expires_at) },
                { head: "Last used", cell: (k) => (k.last_used_at === undefined ? "Never" : ago(k.last_used_at)) },
                {
                  head: "Action",
                  cell: (k) =>
                    k.revoked_at === undefined ? (
                      <button type="button" className="link" onClick={() => setRevoking(k)}>
                        Revoke
                      </button>
                    ) : (
                      "Revoked"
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

function UserForm({ user, onClose }: { user?: { id: number; username: string }; onClose: () => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: async () => {
      if (user === undefined) await call(client.POST("/api/v1/users", { body: { username, password, role } }));
      else
        await call(
          client.PUT("/api/v1/users/{id}/password", { params: { path: { id: user.id } }, body: { password } }),
        );
    },
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["users"] });
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={user === undefined ? "Add account" : `Set password for ${user.username}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        {user === undefined && (
          <>
            <TextField label="Username" value={username} onChange={setUsername} autoComplete="off" required />
            <SelectField label="Role" value={role} options={ROLES} onChange={setRole} />
          </>
        )}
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
            {user === undefined ? "Add account" : "Set password"}
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function Users() {
  const me = useQuery(meQuery);
  const [form, setForm] = useState<"new" | { id: number; username: string }>();
  const queries = useQueryClient();
  const users = useQuery({ queryKey: ["users"], queryFn: () => call(client.GET("/api/v1/users")) });
  const update = useMutation({
    mutationFn: ({ id, role, disabled }: { id: number; role: Role; disabled: boolean }) =>
      call(client.PATCH("/api/v1/users/{id}", { params: { path: { id } }, body: { role, disabled } })),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["users"] }),
  });
  return (
    <section>
      <div className="head">
        <h2>Accounts</h2>
        <button type="button" onClick={() => setForm("new")}>
          Add account
        </button>
      </div>
      {form !== undefined && (
        <UserForm {...(form === "new" ? {} : { user: form })} onClose={() => setForm(undefined)} />
      )}
      {update.error !== null && <Notice tone="critical">{errorText(update.error)}</Notice>}
      <Load of={users}>
        {(l) => (
          <Table
            label="Accounts"
            rows={l.items}
            id={(u) => u.id}
            columns={[
              { head: "Username", cell: (u) => u.username },
              {
                head: "Role",
                cell: (u) =>
                  u.sso ? (
                    <span title={u.groups.join(", ")}>{u.role}, from single sign-on</span>
                  ) : (
                    <select
                      aria-label={`Role of ${u.username}`}
                      value={u.role}
                      disabled={u.username === me.data?.name}
                      onChange={(e) => update.mutate({ id: u.id, role: e.target.value as Role, disabled: u.disabled })}
                    >
                      {ROLES.map(([r]) => (
                        <option key={r}>{r}</option>
                      ))}
                    </select>
                  ),
              },
              {
                head: "State",
                cell: (u) =>
                  u.disabled ? <Status tone="neutral">Disabled</Status> : <Status tone="good">Active</Status>,
              },
              { head: "Last sign-in", cell: (u) => (u.last_login_at === undefined ? "Never" : ago(u.last_login_at)) },
              {
                head: "Actions",
                cell: (u) => (
                  <span className="actions start">
                    {!u.sso && (
                      <button type="button" className="link" onClick={() => setForm(u)}>
                        Set password
                      </button>
                    )}
                    {u.username !== me.data?.name && (
                      <button
                        type="button"
                        className="link"
                        onClick={() =>
                          update.mutate({
                            id: u.id,
                            role: u.role === "limited" ? "viewer" : u.role,
                            disabled: !u.disabled,
                          })
                        }
                      >
                        {u.disabled ? "Enable" : "Disable"}
                      </button>
                    )}
                  </span>
                ),
              },
            ]}
          />
        )}
      </Load>
    </section>
  );
}

function Audit() {
  const log = useQuery({
    queryKey: ["audit"],
    queryFn: () => call(client.GET("/api/v1/audit", { params: { query: { limit: 100 } } })),
  });
  return (
    <section>
      <h2>Audit log</h2>
      <Load of={log}>
        {(l) => (
          <Table
            label="Audit log"
            rows={l.items}
            id={(e) => e.id}
            columns={[
              { head: "Time", cell: (e) => stamp(e.time) },
              { head: "Who", cell: (e) => e.actor },
              { head: "Action", cell: (e) => e.action },
              { head: "Target", wide: true, cell: (e) => e.target },
              { head: "Address", cell: (e) => <span className="addr">{e.ip}</span> },
            ]}
          />
        )}
      </Load>
    </section>
  );
}

export function Settings() {
  const me = useQuery(meQuery);
  const admin = useCan("admin");
  const { full, vrfs, global } = useAccess();
  return (
    <>
      <div className="head">
        <h1>{me.data?.name}</h1>
        <p>
          Role: {me.data?.role}. {full && <Link to="/reference">API reference</Link>}
        </p>
      </div>
      {!full && (
        <p>
          Your access covers{" "}
          {[global ? "the global table" : "", ...vrfs.map((v) => `VRF ${v}`)].filter(Boolean).join(", ")}.
        </p>
      )}
      {me.data?.via === "session" ? (
        <section>
          <h2>Password</h2>
          <Password />
        </section>
      ) : (
        <p>You signed in through your identity provider, which keeps your password and groups.</p>
      )}
      {admin && (
        <>
          <AccessRules />
          <Keys />
          <Users />
          <Audit />
        </>
      )}
    </>
  );
}
