import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, type SubmitEvent, useState } from "react";
import { call, client, type Collector, type CollectorInput, type CollectorKey, type Joining } from "../lib/api";
import { ago, stamp } from "../lib/format";
import { collectorsQuery, joiningQuery } from "../lib/queries";
import { useCan } from "../lib/session";
import { Choice, Confirm, Copy, Dialog, Empty, errorText, Load, Notice, Status, Table, TextField } from "../ui/base";

const words = (s: string): string[] => s.split(/[\s,]+/).filter(Boolean);
const digits = (n: number | undefined): string => (n === undefined || n === 0 ? "" : String(n));
const NAME = /^[a-z0-9][a-z0-9.-]{0,62}$/;

export function CollectorState({ of }: { of: Collector }) {
  if (of.revoked) return <Status tone="warning">Access revoked</Status>;
  return of.connected ? <Status tone="good">Online</Status> : <Status tone="critical">Offline</Status>;
}

/** What the fields of a collector hold while somebody types. */
interface Draft {
  location: string;
  asn: string;
  routerID: string;
  bmp: boolean;
  bmpPort: string;
  bgpPort: string;
  listen: string;
  maxPrefixes: string;
}

const draft = (c?: Collector): Draft => ({
  location: c?.location ?? "",
  asn: digits(c?.asn),
  routerID: c?.router_id ?? "",
  bmp: (c?.bmp_port ?? 0) > 0,
  bmpPort: digits(c?.bmp_port) || "11019",
  bgpPort: digits(c?.bgp_port) || "179",
  listen: (c?.listen ?? []).join(" "),
  maxPrefixes: digits(c?.max_prefixes),
});

const input = (d: Draft): CollectorInput => ({
  location: d.location,
  asn: Number(d.asn),
  router_id: d.routerID,
  bgp_port: Number(d.bgpPort),
  bmp_port: d.bmp ? Number(d.bmpPort) : 0,
  listen: words(d.listen),
  max_prefixes: Number(d.maxPrefixes),
});

function Settings({ of: d, onChange }: { of: Draft; onChange: (d: Draft) => void }) {
  const set = (key: keyof Draft) => (value: string) => onChange({ ...d, [key]: value });
  return (
    <>
      <TextField label="Location" value={d.location} onChange={set("location")} hint="Where the collector stands" />
      <TextField
        label="AS number"
        type="number"
        value={d.asn}
        onChange={set("asn")}
        hint="That it uses for BGP, usually your own. Left empty, it takes no BGP"
      />
      {d.asn !== "" && (
        <TextField
          label="Router ID"
          value={d.routerID}
          onChange={set("routerID")}
          required
          hint="An IPv4 address that no router uses, usually that of the collector"
        />
      )}
      <label className="check">
        <input type="checkbox" checked={d.bmp} onChange={(e) => onChange({ ...d, bmp: e.target.checked })} /> Receive
        BMP
      </label>
      <details>
        <summary>More settings</summary>
        <div className="more-settings">
          <TextField label="BGP port" type="number" value={d.bgpPort} onChange={set("bgpPort")} />
          {d.bmp && <TextField label="BMP port" type="number" value={d.bmpPort} onChange={set("bmpPort")} />}
          <TextField
            label="Addresses to listen on"
            value={d.listen}
            onChange={set("listen")}
            hint="Left empty, all of the machine"
          />
          <TextField
            label="Most routes of one router"
            type="number"
            value={d.maxPrefixes}
            onChange={set("maxPrefixes")}
            hint="Left empty, 5 million. A router that sends more is disconnected"
          />
        </div>
      </details>
    </>
  );
}

function Edit({ of, onClose }: { of: Collector; onClose: () => void }) {
  const [d, setDraft] = useState(draft(of));
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => call(client.PUT("/api/v1/collectors/{id}", { params: { path: { id: of.id } }, body: input(d) })),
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
    <Dialog title={`Edit ${of.id}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <Settings of={d} onChange={setDraft} />
        <p className="hint">Its sessions with routers start again, unless only the location changes.</p>
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save collector
          </button>
        </div>
      </form>
    </Dialog>
  );
}

/** The part of an address that can be a router ID. */
const v4 = (address: string): string => /^(\d+\.\d+\.\d+\.\d+):\d+$/.exec(address)?.[1] ?? "";

function Replace({ name, on, onChange }: { name: string; on: boolean; onChange: (on: boolean) => void }) {
  return (
    <label className="check">
      <input type="checkbox" checked={on} onChange={(e) => onChange(e.target.checked)} /> Take the place of the
      collector {name} that exists already. Its key or certificate stops working
    </label>
  );
}

function Accept({ of, taken, onClose }: { of: CollectorKey; taken: Collector[]; onClose: () => void }) {
  const [name, setName] = useState(of.name);
  const [replace, setReplace] = useState(false);
  const [d, setDraft] = useState({ ...draft(), location: of.location, routerID: v4(of.remote_address) });
  const queries = useQueryClient();
  const old = taken.find((c) => c.id === name);
  const exists = old !== undefined;
  const save = useMutation({
    mutationFn: () =>
      call(
        client.POST("/api/v1/collector-joining/requests/{key}/accept", {
          params: { path: { key: of.fingerprint } },
          body: { id: name, replace: exists && replace, ...input(d) },
        }),
      ),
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
    <Dialog title="Accept a collector" onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <Notice tone="info">
          <p>
            Is this really your collector? Compare its key with the one in its own log, which{" "}
            <code>docker logs bgpx-collector</code> shows. Anybody can choose a name, but not a key.
          </p>
          <p>
            <code className="fingerprint">{of.fingerprint}</code>
          </p>
          <p>It asks from {of.remote_address}.</p>
        </Notice>
        <TextField
          label="Name"
          value={name}
          onChange={setName}
          required
          pattern="[a-z0-9][a-z0-9.\-]*"
          autoComplete="off"
          hint="Lowercase letters, digits, dots and dashes. It cannot change later"
        />
        {exists && (
          <Replace
            name={name}
            on={replace}
            onChange={(on) => {
              setReplace(on);
              if (on && old.joined) setDraft(draft(old)); // It goes on with what the other one did.
            }}
          />
        )}
        <Settings of={d} onChange={setDraft} />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending || (exists && !replace)}>
            Accept collector
          </button>
        </div>
      </form>
    </Dialog>
  );
}

export function command(j: Joining, address: string, name: string, code?: string): string {
  return [
    "docker run -d --name bgpx-collector --network host",
    "--restart unless-stopped --stop-timeout 30 --ulimit nofile=65536",
    "--read-only --cap-drop ALL --security-opt no-new-privileges",
    "-v bgpx-collector:/var/lib/bgpx",
    `-e BGPX_SERVER=${address}`,
    `-e BGPX_SERVER_KEY=${j.fingerprint}`,
    ...(name === "" ? [] : [`-e BGPX_COLLECTOR_NAME=${name}`]),
    ...(code === undefined ? [] : [`-e BGPX_JOIN_CODE=${code}`]),
    j.image,
  ].join(" \\\n  ");
}

type Way = "ask" | "code";

function Add({ joining, taken, onClose }: { joining: Joining; taken: Collector[]; onClose: () => void }) {
  const [name, setName] = useState("");
  const [address, setAddress] = useState(joining.address === "" ? `${location.hostname}:7443` : joining.address);
  const [way, setWay] = useState<Way>("ask");
  const [replace, setReplace] = useState(false);
  const [d, setDraft] = useState(draft());
  const queries = useQueryClient();
  const old = way === "code" ? taken.find((c) => c.id === name) : undefined;
  const exists = old !== undefined;
  const make = useMutation({
    mutationFn: async () => {
      const enabled = joining.enabled || way === "ask";
      if (enabled !== joining.enabled || address !== joining.address) {
        await call(client.PUT("/api/v1/collector-joining", { body: { enabled, ranges: joining.ranges, address } }));
      }
      if (way === "ask") return command(joining, address, name);
      const body = { id: name, hours: 24, replace: exists && replace, ...input(d) };
      const made = await call(client.POST("/api/v1/collector-joining/codes", { body }));
      return command(joining, address, name, made.code);
    },
    onSuccess: () => queries.invalidateQueries(),
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    make.mutate();
  };
  if (make.data !== undefined) {
    return (
      <Dialog title="Start the collector" onClose={onClose}>
        <p>Run this on the machine that your routers will connect to. It needs Docker.</p>
        <pre className="command" aria-label="Command">
          {make.data}
        </pre>
        <p>
          <Copy text={make.data}>Copy command</Copy>
        </p>
        <p>
          {way === "ask"
            ? "It then waits for you to accept it, and appears here within seconds."
            : "It is let in at once. The code works for one collector, within 24 hours, and is not shown again."}
        </p>
        <p className="hint">
          The collector opens the connection, so only the server has to be reachable, at {address}.
        </p>
        <details>
          <summary>For BGP on port 179, the machine has to allow it first</summary>
          <pre className="command">
            {
              "echo net.ipv4.ip_unprivileged_port_start=179 |\n  sudo tee /etc/sysctl.d/50-bgpx.conf\nsudo sysctl --system"
            }
          </pre>
        </details>
        <div className="actions">
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        </div>
      </Dialog>
    );
  }
  return (
    <Dialog title="Add a collector" onClose={onClose}>
      <form onSubmit={submit}>
        {make.error !== null && <Notice tone="critical">{errorText(make.error)}</Notice>}
        <Choice
          label="How it gets in"
          value={way}
          options={[
            ["ask", "I accept it here"],
            ["code", "With a one-time code"],
          ]}
          onChange={setWay}
        />
        <p className="hint">
          {way === "ask"
            ? "The collector asks to join, and you accept it after you compared its key."
            : "For setups without anybody at the screen. Whoever has the code can use it, once."}
        </p>
        <TextField
          label="Name"
          value={name}
          onChange={setName}
          required
          pattern="[a-z0-9][a-z0-9.\-]*"
          autoComplete="off"
          hint="Such as fra-1. Lowercase letters, digits, dots and dashes"
        />
        {exists && (
          <Replace
            name={name}
            on={replace}
            onChange={(on) => {
              setReplace(on);
              if (on && old.joined) setDraft(draft(old)); // It goes on with what the other one did.
            }}
          />
        )}
        <TextField
          label="Address of this server"
          value={address}
          onChange={setAddress}
          required
          hint="As the collector reaches it, with the port for collectors, which is not the one of this page"
        />
        {way === "code" && <Settings of={d} onChange={setDraft} />}
        {way === "ask" && !joining.enabled && (
          <Notice tone="info">
            This also turns requests on. Anybody who reaches the port can then ask, but not join.
          </Notice>
        )}
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="submit"
            className="primary"
            disabled={make.isPending || !NAME.test(name) || (exists && !replace)}
          >
            Show command
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function Rules({ of, onKey, onClose }: { of: Joining; onKey: () => void; onClose: () => void }) {
  const [enabled, setEnabled] = useState(of.enabled);
  const [ranges, setRanges] = useState(of.ranges.join(" "));
  const [address, setAddress] = useState(of.address);
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () =>
      call(client.PUT("/api/v1/collector-joining", { body: { enabled, ranges: words(ranges), address } })),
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
    <Dialog title="Who may ask to join" onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <label className="check">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> New collectors may
          ask to join
        </label>
        <p className="hint">
          Turned off, only one-time codes let new collectors in. Collectors that you accepted stay connected.
        </p>
        <TextField
          label="From these addresses"
          value={ranges}
          onChange={setRanges}
          hint="Such as 10.0.0.0/8 192.0.2.7. Left empty, from anywhere"
        />
        <TextField
          label="Address of this server"
          value={address}
          onChange={setAddress}
          hint="As collectors reach it, such as bgp.example.net:7443"
        />
        <details>
          <summary>Key of this server</summary>
          <p>
            <code className="fingerprint">{of.fingerprint}</code>
          </p>
          <p className="hint">Collectors talk to no server without it. Replace it if somebody else may have it.</p>
          <button type="button" onClick={onKey}>
            Replace key…
          </button>
        </details>
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function Requests({ of, onAccept }: { of: Joining; onAccept: (k: CollectorKey) => void }) {
  const queries = useQueryClient();
  const refuse = useMutation({
    mutationFn: (key: string) =>
      call(client.POST("/api/v1/collector-joining/requests/{key}/refuse", { params: { path: { key } } })),
    onSuccess: () => queries.invalidateQueries(),
  });
  const forget = useMutation({
    mutationFn: (id: number) =>
      call(client.DELETE("/api/v1/collector-joining/codes/{id}", { params: { path: { id } } })),
    onSuccess: () => queries.invalidateQueries(),
  });
  const failed = refuse.error ?? forget.error;
  return (
    <>
      {failed !== null && <Notice tone="critical">{errorText(failed)}</Notice>}
      {of.requests.length > 0 && (
        <Table
          label="Requests to join"
          rows={of.requests}
          id={(k) => k.fingerprint}
          columns={[
            { head: "Asks to join as", cell: (k) => k.name || <span className="quiet">No name</span> },
            {
              head: "State",
              cell: (k) =>
                k.state === "waiting" ? (
                  <Status tone="warning">Waiting for approval</Status>
                ) : (
                  <Status tone="neutral">Refused</Status>
                ),
            },
            { head: "From", cell: (k) => <span className="addr">{k.remote_address}</span> },
            { head: "Key", wide: true, cell: (k) => <span className="addr">{k.fingerprint}</span> },
            { head: "Since", cell: (k) => ago(k.first_seen) },
            {
              head: "Actions",
              cell: (k) => (
                <span className="row-actions">
                  <button type="button" className="link" onClick={() => onAccept(k)}>
                    Accept…
                  </button>
                  {k.state === "waiting" && (
                    <button
                      type="button"
                      className="link"
                      disabled={refuse.isPending}
                      onClick={() => refuse.mutate(k.fingerprint)}
                    >
                      Refuse
                    </button>
                  )}
                </span>
              ),
            },
          ]}
        />
      )}
      {of.codes.length > 0 && (
        <Table
          label="Codes that were not used yet"
          rows={of.codes}
          id={(c) => c.id}
          columns={[
            { head: "Code for", cell: (c) => c.settings.id },
            { head: "Made by", cell: (c) => c.created_by },
            { head: "Works until", cell: (c) => stamp(c.expires_at) },
            {
              head: "Action",
              cell: (c) => (
                <button type="button" className="link" disabled={forget.isPending} onClick={() => forget.mutate(c.id)}>
                  Delete code
                </button>
              ),
            },
          ]}
        />
      )}
    </>
  );
}

const does = (c: Collector) => {
  if (!c.joined) return <span className="quiet">Set in its own file</span>;
  const parts = [
    ...(c.asn === undefined ? [] : [`BGP as AS${c.asn}`]),
    ...(c.bmp_port === undefined ? [] : [`BMP on port ${c.bmp_port}`]),
  ];
  return parts.length === 0 ? <Status tone="warning">Nothing yet, edit it</Status> : parts.join(", ");
};

type Open =
  | { do: "add" | "rules" | "key" }
  | { do: "accept"; key: CollectorKey }
  | { do: "edit" | "revoke" | "remove"; of: Collector };

/** The head of the page and its first list. children goes between them. */
export function CollectorList({ children }: { children: ReactNode }) {
  const admin = useCan("admin");
  const queries = useQueryClient();
  const collectors = useQuery(collectorsQuery);
  const joining = useQuery({ ...joiningQuery, enabled: admin });
  const [open, setOpen] = useState<Open>();
  const close = () => setOpen(undefined);
  const act = useMutation({
    mutationFn: ({ id, what }: { id: string; what: "revoke" | "restore" | "remove" }) => {
      const at = { params: { path: { id } } };
      if (what === "remove") return call(client.DELETE("/api/v1/collectors/{id}", at));
      return what === "revoke"
        ? call(client.POST("/api/v1/collectors/{id}/revoke", at))
        : call(client.POST("/api/v1/collectors/{id}/restore", at));
    },
    onSuccess: async () => {
      close();
      await queries.invalidateQueries();
    },
  });
  const renew = useMutation({
    mutationFn: () => call(client.POST("/api/v1/collector-joining/server-key")),
    onSuccess: async () => {
      close();
      await queries.invalidateQueries();
    },
  });
  const show = (o: Open) => {
    act.reset();
    renew.reset();
    setOpen(o);
  };
  const j = joining.data;
  const taken = collectors.data?.items ?? [];
  return (
    <section>
      <div className="head">
        <h1>Collectors</h1>
        <p>The machines that your routers send routes to. They can stand anywhere, and call this server.</p>
        {admin && j !== undefined && (
          <>
            <button type="button" onClick={() => show({ do: "rules" })}>
              Who may ask
            </button>
            <button
              type="button"
              className="primary"
              disabled={j.problem !== undefined}
              onClick={() => show({ do: "add" })}
            >
              Add collector
            </button>
          </>
        )}
      </div>
      {children}
      {admin && joining.error !== null && <Notice tone="critical">{errorText(joining.error)}</Notice>}
      {j?.problem !== undefined && (
        <Notice tone="warning">
          Collectors cannot be added here. {j.problem}{" "}
          {j.unreadable === true && (
            <button type="button" className="link" onClick={() => show({ do: "key" })}>
              Replace key…
            </button>
          )}
        </Notice>
      )}
      {open?.do === "key" && (
        <Confirm
          title="Replace the key of this server?"
          action="Replace key"
          busy={renew.isPending}
          error={renew.error}
          onConfirm={() => renew.mutate()}
          onClose={close}
        >
          Every collector that you added here refuses the server until you start it again with the new BGPX_SERVER_KEY,
          which Add collector shows. It keeps its own key and settings, and need not be accepted again.
        </Confirm>
      )}
      {j !== undefined && open?.do === "add" && <Add joining={j} taken={taken} onClose={close} />}
      {j !== undefined && open?.do === "rules" && <Rules of={j} onKey={() => show({ do: "key" })} onClose={close} />}
      {open?.do === "accept" && <Accept of={open.key} taken={taken} onClose={close} />}
      {open?.do === "edit" && <Edit of={open.of} onClose={close} />}
      {open?.do === "revoke" && (
        <Confirm
          title={`Revoke the access of ${open.of.id}?`}
          action="Revoke access"
          busy={act.isPending}
          error={act.error}
          onConfirm={() => act.mutate({ id: open.of.id, what: "revoke" })}
          onClose={close}
        >
          It is cut off at once, lets its routers go, and its routes are withdrawn here. History stays. You can let it
          in again later. If somebody may have stolen the machine, also change the passwords of the BGP sessions that it
          had: it kept them on its disk.
        </Confirm>
      )}
      {open?.do === "remove" && (
        <Confirm
          title={`Remove ${open.of.id}?`}
          action="Remove collector"
          busy={act.isPending}
          error={act.error}
          onConfirm={() => act.mutate({ id: open.of.id, what: "remove" })}
          onClose={close}
        >
          {open.of.joined
            ? "Its key is forgotten and its routes are withdrawn here. If it still runs, it has to ask again. History stays."
            : "Its sessions leave this list. A collector that connects again comes back."}
        </Confirm>
      )}
      {open === undefined && act.error !== null && <Notice tone="critical">{errorText(act.error)}</Notice>}
      {j !== undefined && <Requests of={j} onAccept={(key) => show({ do: "accept", key })} />}
      <Load of={collectors}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No collector yet">
              <p>Add the first one. It can run on this machine or close to your routers.</p>
            </Empty>
          ) : (
            <Table
              label="Collectors"
              rows={l.items}
              id={(c) => c.id}
              find={(c) => `${c.id} ${c.location} ${c.remote_address}`}
              columns={[
                { head: "Name", sort: (c) => c.id, cell: (c) => <span title={c.fingerprint}>{c.id}</span> },
                { head: "State", cell: (c) => <CollectorState of={c} /> },
                { head: "Takes", cell: does },
                { head: "Location", sort: (c) => c.location, cell: (c) => c.location },
                { head: "Address", cell: (c) => <span className="addr">{c.remote_address}</span> },
                ...(admin
                  ? [
                      {
                        head: "Actions",
                        cell: (c: Collector) => (
                          <span className="row-actions">
                            {c.joined && (
                              <button type="button" className="link" onClick={() => show({ do: "edit", of: c })}>
                                Edit
                              </button>
                            )}
                            {c.revoked ? (
                              <button
                                type="button"
                                className="link"
                                disabled={act.isPending}
                                onClick={() => act.mutate({ id: c.id, what: "restore" })}
                              >
                                Let in again
                              </button>
                            ) : (
                              <button type="button" className="link" onClick={() => show({ do: "revoke", of: c })}>
                                Revoke
                              </button>
                            )}
                            {(c.joined || (!c.connected && !c.revoked)) && (
                              <button type="button" className="link" onClick={() => show({ do: "remove", of: c })}>
                                Remove
                              </button>
                            )}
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

/** Tells administrators on the start page that somebody waits for them. */
export function WaitingCollectors() {
  const admin = useCan("admin");
  const joining = useQuery({ ...joiningQuery, enabled: admin });
  const n = joining.data?.requests.filter((k) => k.state === "waiting").length ?? 0;
  if (n === 0) return null;
  return (
    <Notice tone="warning">
      {n === 1 ? "A collector waits" : `${n} collectors wait`} for approval. <Link to="/collectors">Look at it</Link>
    </Notice>
  );
}
