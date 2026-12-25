import { Addr } from "../ui/NetBox";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, type Peer } from "../lib/api";
import { familyName, RIBS } from "../lib/bgp";
import { ago, count, plural, stamp } from "../lib/format";
import { collectorsQuery, peersQuery } from "../lib/queries";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { Find } from "../ui/route";
import { Confirm, Empty, Load, Notice, Status, Table } from "../ui/base";

const natural = new Intl.Collator("en", { numeric: true });

export interface Router {
  name: string;
  location: string;
  address: string;
  views: Peer[];
  down: Peer[];
  routes: number;
}

/** One entry per router, whatever the number of sessions and collectors behind it. */
export function byRouter(peers: Peer[]): Router[] {
  const groups = Map.groupBy(peers, (p) => p.router_name);
  return [...groups]
    .map(([name, views]) => ({
      name,
      views: views.toSorted(
        (a, b) =>
          a.source.localeCompare(b.source) ||
          Number(b.rib === "loc-rib") - Number(a.rib === "loc-rib") ||
          natural.compare(a.address, b.address) ||
          a.collector.localeCompare(b.collector),
      ),
      location: views[0]?.location ?? "",
      address: views[0]?.router ?? "",
      down: views.filter((v) => !v.up),
      routes: views
        .filter((v) => v.collector === v.speaker)
        .reduce((n, v) => n + Object.values(v.routes).reduce((a, b) => a + b, 0), 0),
    }))
    .toSorted((a, b) => Number(b.down.length > 0) - Number(a.down.length > 0) || natural.compare(a.name, b.name));
}

function shows(p: Peer): string {
  if (p.source === "bgp") return "BGP, the best paths it advertises";
  if (p.rib === "loc-rib") return "BMP, its own routing table";
  return `BMP, ${RIBS[p.rib as keyof typeof RIBS].name} of AS${p.asn} ${p.address}`;
}

function state(r: Router) {
  if (r.down.length === 0) return <Status tone="good">Up</Status>;
  if (r.down.length === r.views.length) return <Status tone="critical">Down</Status>;
  // The same view may still arrive at another collector.
  const lost = r.down.filter(
    (d) => !r.views.some((v) => v.up && v.source === d.source && v.rib === d.rib && v.address === d.address),
  );
  return lost.length === 0 ? (
    <Status tone="warning">Up, redundancy lost</Status>
  ) : (
    <Status tone="serious">
      {lost.length} of {r.views.length} down
    </Status>
  );
}

const resets = (r: Router): number => r.views.reduce((n, v) => n + v.flaps, 0);

function Sessions({ of }: { of: Router }) {
  return (
    <Table<Peer>
      label={`Sessions of ${of.name}`}
      rows={of.views}
      id={(p) => p.collector + p.id}
      columns={[
        {
          head: "State",
          cell: (p) =>
            p.up ? <Status tone="good">Up</Status> : <Status tone="critical">{p.down_reason ?? "Down"}</Status>,
        },
        { head: "Shows", cell: shows },
        {
          head: "Collector",
          cell: (p) => (p.up && p.speaker !== p.collector ? `${p.collector}, standby` : p.collector),
        },
        {
          head: "Routes",
          wide: true,
          cell: (p) =>
            Object.entries(p.routes)
              .map(([f, n]) => `${count(n)} ${familyName(f)}`)
              .join(", "),
        },
        { head: "Since", cell: (p) => <span title={stamp(p.since)}>{ago(p.since)}</span> },
        { head: "Resets", num: true, cell: (p) => count(p.flaps) },
      ]}
    />
  );
}

function Routers({ peers }: { peers: Peer[] }) {
  const [text, setText] = useState("");
  const [bad, setBad] = useState(false);
  const [open, setOpen] = useState<string>();
  const all = byRouter(peers);
  const rows = all.filter(
    (r) =>
      (!bad || r.down.length > 0) && `${r.name} ${r.location} ${r.address}`.toLowerCase().includes(text.toLowerCase()),
  );
  const chosen = all.find((r) => r.name === open);
  const down = all.filter((r) => r.down.length === r.views.length).length;
  return (
    <section>
      <div className="head">
        <h2>Routers</h2>
        <p>
          {count(all.length - down)} of {count(all.length)} up, over {plural(peers.length, "session")}
        </p>
        <div className="actions">
          <label className="check">
            <input type="checkbox" checked={bad} onChange={(e) => setBad(e.target.checked)} />
            Only problems
          </label>
          <input
            type="search"
            aria-label="Filter routers"
            placeholder="Router, location or address"
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
        </div>
      </div>
      {chosen !== undefined && (
        <section className="panel">
          <div className="head">
            <h3>{chosen.name}</h3>
            <Link to="/search" search={{ q: term("router", chosen.name) }}>
              Show its routes
            </Link>
            <button type="button" onClick={() => setOpen(undefined)}>
              Close
            </button>
          </div>
          <Sessions of={chosen} />
        </section>
      )}
      {rows.length === 0 ? (
        <Empty title={bad ? "Every session is up" : "No router matches"} />
      ) : (
        <Table<Router>
          label="Routers"
          rows={rows}
          id={(r) => r.name}
          selected={(r) => r.name === open}
          columns={[
            {
              head: "Router",
              sort: (r) => r.name,
              cell: (r) => (
                <button type="button" className="link" aria-expanded={r.name === open} onClick={() => setOpen(r.name)}>
                  {r.name}
                </button>
              ),
            },
            {
              head: "Location",
              sort: (r) => r.location,
              cell: (r) => r.location !== "" && <Find q={term("location", r.location)}>{r.location}</Find>,
            },
            { head: "Address", sort: (r) => r.address, cell: (r) => <Addr ip={r.address} /> },
            { head: "State", sort: (r) => r.down.length, cell: state },
            { head: "Sessions", num: true, sort: (r) => r.views.length, cell: (r) => r.views.length },
            { head: "Collectors", cell: (r) => [...new Set(r.views.map((v) => v.collector))].join(", ") },
            { head: "Routes", num: true, sort: (r) => r.routes, cell: (r) => count(r.routes) },
            { head: "Resets", num: true, sort: resets, cell: (r) => count(resets(r)) },
          ]}
        />
      )}
    </section>
  );
}

function Collectors({ peers }: { peers: Peer[] }) {
  const admin = useCan("admin");
  const queries = useQueryClient();
  const [removing, setRemoving] = useState<string>();
  const collectors = useQuery(collectorsQuery);
  const remove = useMutation({
    mutationFn: (id: string) => call(client.DELETE("/api/v1/collectors/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries();
    },
  });
  const of = (id: string) => peers.filter((p) => p.collector === id && p.up);
  return (
    <section>
      <h2>Collectors</h2>
      {removing !== undefined && (
        <Confirm
          title={`Remove ${removing}?`}
          action="Remove collector"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing)}
          onClose={() => setRemoving(undefined)}
        >
          Its sessions leave this list. A collector that connects again comes back.
        </Confirm>
      )}
      <Load of={collectors}>
        {(l) => (
          <Table
            label="Collectors"
            rows={l.items}
            id={(c) => c.id}
            columns={[
              { head: "Name", cell: (c) => c.id },
              {
                head: "State",
                cell: (c) =>
                  c.connected ? <Status tone="good">Online</Status> : <Status tone="critical">Offline</Status>,
              },
              { head: "Location", cell: (c) => c.location },
              { head: "Sessions up", num: true, cell: (c) => count(of(c.id).length) },
              { head: "Standby", num: true, cell: (c) => count(of(c.id).filter((p) => p.speaker !== c.id).length) },
              { head: "Address", cell: (c) => <span className="addr">{c.remote_address}</span> },
              { head: "Last seen", cell: (c) => ago(c.last_seen) },
              { head: "Version", cell: (c) => c.version },
              ...(admin
                ? [
                    {
                      head: "Action",
                      cell: (c: (typeof l.items)[number]) =>
                        c.connected ? (
                          ""
                        ) : (
                          <button type="button" className="link" onClick={() => setRemoving(c.id)}>
                            Remove
                          </button>
                        ),
                    },
                  ]
                : []),
            ]}
          />
        )}
      </Load>
      <p className="hint">
        A router can peer with several collectors. One of them records its changes and the others stand by, so nothing
        is stored twice.
      </p>
    </section>
  );
}

function Log() {
  const events = useQuery({
    queryKey: ["peer-events"],
    queryFn: () => call(client.GET("/api/v1/peers/events", { params: { query: { limit: 200 } } })),
  });
  return (
    <section>
      <h2>Session log</h2>
      <Load of={events}>
        {(l) => (
          <Table
            label="Session log"
            rows={l.items}
            id={(e) => e.id}
            find={(e) => `${e.router_name} ${e.address} ${e.collector} ${e.reason}`}
            columns={[
              { head: "Time", cell: (e) => stamp(e.time) },
              {
                head: "Event",
                cell: (e) => (e.up ? <Status tone="good">Up</Status> : <Status tone="critical">Down</Status>),
              },
              { head: "Router", cell: (e) => e.router_name },
              { head: "Neighbor", cell: (e) => <Addr ip={e.address} /> },
              { head: "Collector", cell: (e) => e.collector },
              { head: "Reason", wide: true, cell: (e) => e.reason },
            ]}
          />
        )}
      </Load>
    </section>
  );
}

export function Network() {
  const peers = useQuery(peersQuery);
  return (
    <>
      <div className="head">
        <h1>Network</h1>
        <p>Routers that send their routes, and the collectors that receive them.</p>
      </div>
      <Load of={peers}>
        {(l) =>
          l.items.length === 0 ? (
            <Notice tone="info">
              No router has connected yet. Add the first one under <Link to="/peering">Peering</Link>, then point its
              BGP or BMP session at a collector.
            </Notice>
          ) : (
            <Routers peers={l.items} />
          )
        }
      </Load>
      <Collectors peers={peers.data?.items ?? []} />
      <Log />
    </>
  );
}
