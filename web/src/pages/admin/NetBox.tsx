import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { call, client, type NetBoxInput, type NetBoxSettings, type RouterLocation } from "../../lib/api";
import { ago, count, stamp } from "../../lib/format";
import { netboxQuery } from "../../lib/netbox";
import { errorText, Field, Load, Notice, SelectField, Table, TextField } from "../../ui/base";

type Places = NonNullable<NetBoxInput["places"]> | "";

const PLACES: [Places, string][] = [
  ["", "Nothing, only what is set here"],
  ["site", "Site"],
  ["location", "Location inside the site"],
  ["site-group", "Site group"],
  ["region", "Region"],
  ["facility", "Facility of the site"],
  ["site-custom", "Custom field of the site"],
  ["device-custom", "Custom field of the device"],
];

const EVERY: [string, string][] = [
  ["15", "Every 15 minutes"],
  ["60", "Every hour"],
  ["360", "Every 6 hours"],
  ["1440", "Every day"],
];

function Routers({ items }: { items: RouterLocation[] }) {
  return (
    <Table<RouterLocation>
      label="Locations of the routers"
      rows={items}
      id={(r) => r.address}
      find={(r) => [r.router, r.address, r.device, r.netbox, r.given].join(" ")}
      columns={[
        { head: "Router", wide: true, cell: (r) => r.router },
        { head: "Address", cell: (r) => <span className="addr">{r.address}</span> },
        { head: "Device in NetBox", cell: (r) => r.device ?? "Not found" },
        { head: "Location in NetBox", cell: (r) => r.netbox },
        { head: "Location used", cell: (r) => (r.given === undefined ? r.location : `${r.given}, set here`) },
      ]}
    />
  );
}

/** What the last sync found. */
function Synced() {
  const queries = useQueryClient();
  const places = useQuery({ queryKey: ["netbox-places"], queryFn: () => call(client.GET("/api/v1/netbox/places")) });
  const sync = useMutation({
    mutationFn: () => call(client.POST("/api/v1/netbox/places/sync")),
    onSettled: () => queries.invalidateQueries({ queryKey: ["netbox-places"] }),
  });
  return (
    <section>
      <div className="head">
        <h2>Locations from NetBox</h2>
        <button type="button" disabled={sync.isPending} onClick={() => sync.mutate()}>
          {sync.isPending ? "Syncing" : "Sync now"}
        </button>
      </div>
      {sync.error !== null && <Notice tone="critical">{errorText(sync.error)}</Notice>}
      <Load of={places}>
        {({ items, synced_at, problem }) => (
          <>
            {problem !== undefined && sync.error === null && (
              <Notice tone="warning">The last sync did not work: {problem}</Notice>
            )}
            <p className="hint">
              {synced_at === undefined
                ? "The first sync starts within a minute."
                : `Last synced ${ago(synced_at)}. ${count(items.filter((r) => r.device !== undefined).length)} of ${count(items.length)} routers found.`}
            </p>
            <Routers items={items} />
          </>
        )}
      </Load>
    </section>
  );
}

function Form({ of }: { of: NetBoxSettings }) {
  const [enabled, setEnabled] = useState(of.enabled);
  const [url, setURL] = useState(of.url);
  const [token, setToken] = useState("");
  const [ca, setCA] = useState(of.ca);
  const [ranges, setRanges] = useState(of.ranges.join("\n"));
  const [places, setPlaces] = useState<Places>(of.places ?? "");
  const [field, setField] = useState(of.places_field ?? "");
  const [every, setEvery] = useState(String(of.places_every ?? 60));
  const custom = places === "site-custom" || places === "device-custom";
  const queries = useQueryClient();
  const body = (): NetBoxInput => ({
    enabled,
    url,
    ca,
    ranges: ranges.split(/[\s,]+/).filter(Boolean),
    places_every: Number(every),
    ...(places === "" ? {} : { places }),
    ...(custom ? { places_field: field } : {}),
    ...(token === "" ? {} : { token }),
  });
  const test = useMutation({ mutationFn: () => call(client.POST("/api/v1/netbox/test", { body: body() })) });
  const preview = useMutation({
    mutationFn: () => call(client.POST("/api/v1/netbox/places/preview", { body: body() })),
  });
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
    preview.reset();
    save.mutate();
  };
  const problem = save.error ?? test.error ?? preview.error;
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
      <SelectField
        label="Location of a router comes from"
        hint="Used for routers that have no location here. What you set on a peer or by address range comes first"
        value={places}
        options={PLACES}
        onChange={(v) => {
          setPlaces(v);
          preview.reset();
        }}
      />
      {custom && (
        <TextField
          label="Name of the custom field"
          value={field}
          onChange={setField}
          placeholder="pop_name"
          hint="The name as NetBox stores it, not its label"
          required
        />
      )}
      {places !== "" && (
        <>
          <SelectField
            label="Sync"
            hint="New routers are looked up within a minute"
            value={every}
            options={EVERY.some(([v]) => v === every) ? EVERY : [...EVERY, [every, `Every ${every} minutes`]]}
            onChange={setEvery}
          />
          <div className="actions start">
            <button type="button" disabled={preview.isPending} onClick={() => preview.mutate()}>
              {preview.isPending ? "Asking NetBox" : "Preview locations"}
            </button>
          </div>
          {preview.data !== undefined && (
            <>
              <p className="hint">Nothing is saved yet. This is what the setting would give.</p>
              <Routers items={preview.data.items} />
            </>
          )}
        </>
      )}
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
  const syncing = settings.data?.enabled === true && settings.data.places !== undefined;
  return (
    <>
      <section>
        <div className="head">
          <h2>NetBox</h2>
          <p>Shows which device, site and purpose an address or prefix has, and can tell where your routers are.</p>
        </div>
        <Load of={settings}>{(s) => <Form key={s.updated_at ?? ""} of={s} />}</Load>
      </section>
      {syncing && <Synced />}
    </>
  );
}
