import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { call, client, type NetBoxInput, type NetBoxSettings } from "../../lib/api";
import { stamp } from "../../lib/format";
import { netboxQuery } from "../../lib/netbox";
import { errorText, Field, Load, Notice, TextField } from "../../ui/base";

function Form({ of }: { of: NetBoxSettings }) {
  const [enabled, setEnabled] = useState(of.enabled);
  const [url, setURL] = useState(of.url);
  const [token, setToken] = useState("");
  const [ca, setCA] = useState(of.ca);
  const [ranges, setRanges] = useState(of.ranges.join("\n"));
  const queries = useQueryClient();
  const body = (): NetBoxInput => ({
    enabled,
    url,
    ca,
    ranges: ranges.split(/[\s,]+/).filter(Boolean),
    ...(token === "" ? {} : { token }),
  });
  const test = useMutation({ mutationFn: () => call(client.POST("/api/v1/netbox/test", { body: body() })) });
  const save = useMutation({
    mutationFn: () => call(client.PUT("/api/v1/netbox", { body: body() })),
    onSuccess: async () => {
      setToken("");
      await queries.invalidateQueries();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    test.reset();
    save.mutate();
  };
  const problem = save.error ?? test.error;
  return (
    <form onSubmit={submit} className="ranges stack wide">
      {problem !== null && <Notice tone="critical">{errorText(problem)}</Notice>}
      {save.isSuccess && problem === null && test.data === undefined && <Notice tone="good">Settings saved.</Notice>}
      {test.data !== undefined && problem === null && (
        <Notice tone="good">
          Connected to NetBox {test.data.version}. The token can read addresses and prefixes. Save to use it.
        </Notice>
      )}
      <label className="check">
        <input type="checkbox" role="switch" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
        Look up addresses and prefixes in NetBox
      </label>
      <TextField
        label="Address of NetBox"
        type="url"
        value={url}
        onChange={setURL}
        placeholder="https://netbox.example.net"
        required
      />
      <TextField
        label="API token"
        type="password"
        value={token}
        onChange={setToken}
        autoComplete="off"
        hint={
          of.has_token
            ? "A token is saved. Leave this empty to keep it. It has to be entered again when the address changes"
            : "Create one in NetBox that can only read. It is stored encrypted"
        }
        required={!of.has_token}
      />
      <Field label="Ask only about these ranges" hint="One prefix on each line. Nothing else is ever sent to NetBox">
        {(id, by) => (
          <textarea
            id={id}
            aria-describedby={by}
            rows={6}
            className="addr"
            value={ranges}
            placeholder={"10.0.0.0/8\n2001:db8::/32"}
            required={enabled}
            onChange={(e) => setRanges(e.target.value)}
          />
        )}
      </Field>
      <details>
        <summary>NetBox uses a certificate of our own authority</summary>
        <Field label="Certificate of the authority" hint="In PEM format. Leave it empty for a public certificate">
          {(id, by) => (
            <textarea
              id={id}
              aria-describedby={by}
              rows={6}
              className="addr"
              value={ca}
              placeholder="-----BEGIN CERTIFICATE-----"
              onChange={(e) => setCA(e.target.value)}
            />
          )}
        </Field>
      </details>
      <div className="actions start">
        <button type="submit" className="primary" disabled={save.isPending}>
          Save settings
        </button>
        <button type="button" disabled={test.isPending} onClick={() => test.mutate()}>
          {test.isPending ? "Testing" : "Test connection"}
        </button>
      </div>
      {of.updated_at !== undefined && (
        <p className="hint">
          Last changed {stamp(of.updated_at)} by {of.updated_by ?? "someone"}.
        </p>
      )}
    </form>
  );
}

export function NetBox() {
  const settings = useQuery(netboxQuery);
  return (
    <section>
      <div className="head">
        <h2>NetBox</h2>
        <p>Shows which device, site and purpose an address or prefix has, beside the routes.</p>
      </div>
      <Load of={settings}>{(s) => <Form key={s.updated_at ?? ""} of={s} />}</Load>
    </section>
  );
}
