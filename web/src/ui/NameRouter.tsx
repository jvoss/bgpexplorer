import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { call, client, type Peer } from "../lib/api";
import { Dialog, errorText, Notice, TextField } from "./base";

/** What a router is called, by each address it connects from. Two routers that call themselves the same can so be told apart. */
export function NameRouter({
  name,
  peers,
  onClose,
}: {
  name: string;
  peers: Peer[];
  onClose: (now: string | undefined) => void;
}) {
  const known = [...new Map(peers.map((p) => [p.router, p])).values()];
  const [draft, setDraft] = useState<Record<string, string>>({});
  const queries = useQueryClient();
  const shown = (p: Peer) => draft[p.router] ?? p.router_name;
  const changed = known.filter((p) => shown(p).trim() !== p.router_name);
  const save = useMutation({
    mutationFn: () =>
      call(
        client.PUT("/api/v1/routers/names", {
          body: {
            // What the router says anyway is no name of ours. It may say something else later.
            names: changed.map((p) => {
              const to = shown(p).trim();
              return { address: p.router, name: to === p.reported_name ? "" : to };
            }),
          },
        }),
      ),
    onSuccess: async () => {
      await queries.invalidateQueries();
      const names = new Set(known.map((p) => shown(p).trim() || p.reported_name));
      onClose(names.size === 1 ? [...names][0] : undefined);
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={`Edit ${name}`} onClose={() => onClose(name)}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        {known.length > 1 && (
          <p>
            It connects from {known.length} addresses. Give all of them one name for one router, or each its own if they
            are different routers.
          </p>
        )}
        {known.map((p) => (
          <TextField
            key={p.router}
            label={known.length > 1 ? `Name at ${p.router}` : "Name"}
            hint={
              p.reported_name === p.router
                ? "The router does not say what it is called. Leave it empty to show its address."
                : `The router is known as ${p.reported_name}. Leave it empty to use that.`
            }
            maxLength={100}
            value={shown(p)}
            onChange={(v) => setDraft({ ...draft, [p.router]: v })}
          />
        ))}
        <p className="hint">Sessions stay up. Routes and history take the new name within a minute.</p>
        <div className="actions">
          <button type="button" onClick={() => onClose(name)}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending || changed.length === 0}>
            Save name
          </button>
        </div>
      </form>
    </Dialog>
  );
}
