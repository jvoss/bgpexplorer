import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { type APIKey, call, client } from "../lib/api";
import { ago } from "../lib/format";
import { meQuery, useAccess } from "../lib/session";
import { Confirm, Copy, Empty, Load, Notice, Table, TextField, errorText } from "../ui/base";
import { KeyForm, KeyState } from "./admin/Keys";
import { ACCESS } from "./admin/People";

function Password() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [revoke, setRevoke] = useState(false);
  const change = useMutation({
    mutationFn: () =>
      call(
        client.PUT("/api/v1/auth/password", {
          body: { current_password: current, new_password: next, revoke_keys: revoke },
        }),
      ),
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
      <label className="check">
        <input type="checkbox" checked={revoke} onChange={(e) => setRevoke(e.target.checked)} /> Also revoke my API keys
      </label>
      <button type="submit" disabled={change.isPending}>
        Change password
      </button>
    </form>
  );
}

function OwnKeys() {
  const [adding, setAdding] = useState(false);
  const [revoking, setRevoking] = useState<APIKey>();
  const queries = useQueryClient();
  const keys = useQuery({ queryKey: ["own-keys"], queryFn: () => call(client.GET("/api/v1/auth/keys")) });
  const revoke = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/auth/keys/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRevoking(undefined);
      await queries.invalidateQueries({ queryKey: ["own-keys"] });
    },
  });
  if (keys.data?.allowed === false && keys.data.items.length === 0) return null;
  const pause = keys.data?.pause_after_days ?? 0;
  return (
    <section>
      <div className="head">
        <h2>Your API keys</h2>
        <p>For your own scripts. A key never does more than you can.</p>
        {keys.data?.allowed === true && (
          <button type="button" onClick={() => setAdding(true)}>
            Create API key
          </button>
        )}
      </div>
      {adding && <KeyForm own lasting={keys.data?.lasting_allowed === true} onClose={() => setAdding(false)} />}
      {revoking !== undefined && (
        <Confirm
          title={`Revoke ${revoking.name}?`}
          action="Revoke key"
          busy={revoke.isPending}
          error={revoke.error}
          onConfirm={() => revoke.mutate(revoking.id)}
          onClose={() => setRevoking(undefined)}
        >
          Scripts that use it lose access at once.
        </Confirm>
      )}
      <Load of={keys}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title="You have no API key" />
          ) : (
            <Table<APIKey>
              label="Your API keys"
              rows={items}
              id={(k) => k.id}
              columns={[
                { head: "Name", cell: (k) => k.name },
                { head: "Starts with", cell: (k) => <span className="addr">{k.hint}</span> },
                { head: "It can", cell: (k) => (k.role === "viewer" ? "Only look" : "The same as you") },
                { head: "State", cell: (k) => <KeyState of={k} /> },
                { head: "Last used", cell: (k) => (k.last_used_at === undefined ? "Never" : ago(k.last_used_at)) },
                {
                  head: "Action",
                  cell: (k) => (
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
      {keys.data?.mcp === true && <Agents />}
      {pause > 0 && <p className="hint">Your keys pause if you do not sign in here for {pause} days.</p>}
    </section>
  );
}

/** How to give an AI agent the same view. */
function Agents() {
  const line = `claude mcp add --transport http bgpexplorer ${location.origin}/mcp --header "Authorization: Bearer YOUR_KEY"`;
  return (
    <details>
      <summary>Connect an AI agent</summary>
      <p>
        Agents that speak MCP can look up and explain routes with one of your keys. A key that can only look is enough:
        the tools change nothing. The address is <code>{location.origin}/mcp</code>. For Claude Code, run:
      </p>
      <pre className="raw">{line}</pre>
      <Copy text={line}>Copy the command</Copy>
    </details>
  );
}

/** Everything about the person who is signed in. What concerns the site is in Administration. */
export function Settings() {
  const me = useQuery(meQuery);
  const { full, vrfs, global } = useAccess();
  const role = me.data?.role;
  return (
    <>
      <div className="head">
        <h1>{me.data?.name}</h1>
        <p>
          {role !== undefined && role !== "guest" && `Access: ${ACCESS[role]}. `}
          {full && <Link to="/reference">API reference</Link>}
        </p>
      </div>
      {!full && (
        <p>You see {[global ? "the global table" : "", ...vrfs.map((v) => `VRF ${v}`)].filter(Boolean).join(", ")}.</p>
      )}
      {me.data?.via === "session" ? (
        <section>
          <h2>Password</h2>
          <Password />
        </section>
      ) : (
        <p>You signed in through your identity provider, which keeps your password and groups.</p>
      )}
      <OwnKeys />
    </>
  );
}
