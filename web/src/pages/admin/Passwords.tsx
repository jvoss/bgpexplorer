import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { call, client } from "../../lib/api";
import { stamp } from "../../lib/format";
import { meQuery } from "../../lib/session";
import { Dialog, errorText, Notice } from "../../ui/base";

/** Whether accounts of this site may sign in, for sites that have another way in. */
export function Passwords() {
  const [asking, setAsking] = useState(false);
  const queries = useQueryClient();
  const me = useQuery(meQuery);
  const found = useQuery({ queryKey: ["sign-in"], queryFn: () => call(client.GET("/api/v1/sign-in")) });
  const save = useMutation({
    mutationFn: (passwords: boolean) => call(client.PUT("/api/v1/sign-in", { body: { passwords } })),
    onSuccess: async () => {
      setAsking(false);
      await queries.invalidateQueries({
        predicate: ({ queryKey: [root] }) => root === "sign-in" || root === "auth-options" || root === "people",
      });
    },
  });
  const now = found.data;
  if (now?.available !== true) return null;
  const through = me.data?.via === "sso" || me.data?.via === "proxy";
  const hint = now.fixed
    ? "The setting BGPX_DISABLE_PASSWORD_LOGIN of the server decides this."
    : now.passwords
      ? through
        ? "Keep this on if you want a way in while single sign-on is down."
        : "Sign in through single sign-on to turn this off. That shows that an administrator still gets in."
      : "Off, so single sign-on is the only way in. API keys of these accounts still work.";
  return (
    <>
      {save.error !== null && !asking && <Notice tone="critical">{errorText(save.error)}</Notice>}
      <fieldset className="switches" disabled={now.fixed || (now.passwords && !through) || save.isPending}>
        <legend>Passwords</legend>
        <label>
          <input
            type="checkbox"
            role="switch"
            checked={now.passwords}
            onChange={() => {
              save.reset();
              if (now.passwords) setAsking(true);
              else save.mutate(true);
            }}
          />
          <span>
            Accounts of this site can sign in with a password
            <span className="hint">{hint}</span>
            {now.updated_at !== undefined && (
              <span className="hint">
                Last changed {stamp(now.updated_at)} by {now.updated_by ?? "someone"}.
              </span>
            )}
          </span>
        </label>
      </fieldset>
      {asking && (
        <Dialog title="Turn off passwords" onClose={() => setAsking(false)}>
          {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
          <p>
            Single sign-on becomes the only way in. Everybody who used a password is signed out now. Their API keys keep
            working.
          </p>
          <p>
            If single sign-on ever fails, set <code>BGPX_DISABLE_PASSWORD_LOGIN=false</code> on the server and restart
            it.
          </p>
          <div className="actions">
            <button type="button" onClick={() => setAsking(false)}>
              Cancel
            </button>
            <button type="button" className="danger" disabled={save.isPending} onClick={() => save.mutate(false)}>
              Turn off
            </button>
          </div>
        </Dialog>
      )}
    </>
  );
}
