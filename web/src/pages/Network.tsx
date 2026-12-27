import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import type { paths } from "../gen/api";
import { call, client, type Peer, type PeerEvent, query, type RouterInfo } from "../lib/api";
import { familyName, RIBS } from "../lib/bgp";
import { ago, count, plural, stamp } from "../lib/format";
import { collectorsQuery } from "../lib/queries";
import { type PageOf, useServerPages } from "../lib/rows";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { useSettled } from "../lib/settled";
import { Confirm, Empty, Load, Notice, Status, Table } from "../ui/base";
import { NameRouter } from "../ui/NameRouter";
import { Addr } from "../ui/NetBox";
import { RouterCounts } from "../ui/RouterCounts";
import { Changed, Find } from "../ui/route";
import { CollectorState } from "./CollectorList";

function shows(p: Peer): string {
  if (p.source === "bgp") return "BGP, the best paths it advertises";
  const vrf = p.vrf_name ?? p.vrf_rd;
  const where = vrf === undefined ? "" : ` in VRF ${vrf}`;
  if (p.rib === "loc-rib") return `BMP, its own routing table${where}`;
  return `BMP, ${RIBS[p.rib as keyof typeof RIBS].name} of AS${p.asn} ${p.address}${where}`;
}

function state(r: RouterInfo) {
  if (r.down === 0) return <Status tone="good">Up</Status>;
  if (r.down === r.sessions) return <Status tone="critical">Down</Status>;
  // The same view may still arrive at another collector.
  return r.lost === 0 ? (
    <Status tone="warning">Up, redundancy lost</Status>
  ) : (
    <Status tone="serious">
      {count(r.lost)} of {count(r.sessions)} down
    </Status>
  );
}

const peersOf = (router: string) => ({
  queryKey: ["peers", router],
  queryFn: () => call(client.GET("/api/v1/peers", { params: { query: { router } } })),
});

/** Changes what a router is called. */
function EditRouter({ of, onNamed }: { of: string; onNamed: (now: string | undefined) => void }) {
  const [editing, setEditing] = useState(false);
  const peers = useQuery(peersOf(of)).data?.items ?? [];
  return (
    <>
      <button type="button" disabled={peers.length === 0} onClick={() => setEditing(true)}>
        Edit
      </button>
      {editing && (
        <NameRouter
          name={of}
          peers={peers}
          onClose={(now) => {
            setEditing(false);
            onNamed(now);
          }}
        />
      )}
    </>
  );
}

function Sessions({ of, onGone }: { of: string; onGone: () => void }) {
  const peers = useQuery(peersOf(of));
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [removing, setRemoving] = useState<Peer | "all">();
  const down = peers.data?.items.filter((p) => !p.up).length ?? 0;
  const remove = useMutation({
    mutationFn: (p: Peer | "all") =>
      call(
        client.DELETE("/api/v1/peers", {
          params: { query: { router: of, ...(p !== "all" && { collector: p.collector, id: p.id }) } },
        }),
      ),
    onSuccess: async ({ removed }) => {
      setRemoving(undefined);
      if (removed === peers.data?.items.length) onGone();
      await Promise.all(["peers", "routers", "overview"].map((k) => queries.invalidateQueries({ queryKey: [k] })));
    },
  });
  return (
    <>
      {removing !== undefined && (
        <Confirm
          title={removing === "all" ? `Remove ${plural(down, "session")} of ${of}?` : `Remove this session of ${of}?`}
          action="Remove"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing)}
          onClose={() => {
            remove.reset();
            setRemoving(undefined);
          }}
        >
          Do this when the router should not have it any more. Nothing warns you about a removed session, and it leaves
          the list of session changes. If the router reports it again, it comes back by itself. The history of its
          routes stays.
        </Confirm>
      )}
      {operator && down > 1 && (
        <div className="actions start">
          <button type="button" onClick={() => setRemoving("all")}>
            Remove all {count(down)} that are down
          </button>
        </div>
      )}
      <Load of={peers}>
        {(l) => {
          const software = l.items.find((p) => p.up && p.software !== undefined)?.software;
          return (
            <>
              {software !== undefined && <p className="hint">Runs {software}</p>}
              <SessionTable of={of} rows={l.items} {...(operator && down > 0 && { onRemove: setRemoving })} />
            </>
          );
        }}
      </Load>
    </>
  );
}

function SessionTable({ of, rows, onRemove }: { of: string; rows: Peer[]; onRemove?: (p: Peer) => void }) {
  return (
    <Table<Peer>
      label={`Sessions of ${of}`}
      rows={rows}
      id={(p) => p.collector + p.id}
      find={(p) => `${shows(p)} ${p.description ?? ""} ${p.collector} ${p.up ? "up" : "down"}`}
      columns={[
        {
          head: "State",
          wide: rows.some((p) => !p.up), // A reason can be long.
          cell: (p) =>
            p.up ? (
              <Status tone="good">Up</Status>
            ) : (
              <>
                <Status tone="critical">Down</Status>
                {p.down_reason !== undefined && <div className="hint">{p.down_reason}</div>}
              </>
            ),
        },
        {
          head: "Shows",
          cell: (p) => (
            <>
              {shows(p)}
              {p.description !== undefined && <div className="hint">{p.description}</div>}
            </>
          ),
        },
        {
          head: "Collector",
          cell: (p) => (p.up && p.speaker !== p.collector ? `${p.collector}, standby` : p.collector),
        },
        {
          head: "Routes",
          wide: true,
          cell: (p) => (
            <>
              {Object.entries(p.routes)
                .map(([f, n]) => `${count(n)} ${familyName(f)}`)
                .join(", ")}
              <RouterCounts of={p} />
            </>
          ),
        },
        { head: "Since", cell: (p) => <Changed at={p.since} /> },
        { head: "Resets", num: true, cell: (p) => count(p.flaps) },
        ...(onRemove === undefined
          ? []
          : [
              {
                head: "Actions",
                cell: (p: Peer) =>
                  !p.up && (
                    <button type="button" className="link" onClick={() => onRemove(p)}>
                      Remove
                    </button>
                  ),
              },
            ]),
      ]}
    />
  );
}

interface RouterPage extends PageOf<RouterInfo> {
  routers: number;
  up: number;
  sessions: number;
}
type Sort = NonNullable<NonNullable<paths["/api/v1/routers"]["get"]["parameters"]["query"]>["sort"]>;

function Routers() {
  const [text, setText] = useState("");
  const [bad, setBad] = useState(false);
  const [open, setOpen] = useState<string>();
  const operator = useCan("operator");
  const [order, setOrder] = useState<{ by: string; down: boolean }>();
  const q = useSettled(text.trim(), 200);
  const [routers, pages] = useServerPages<RouterInfo, RouterPage>(["routers", q, bad, order], async (cursor, limit) => {
    const offset = Number(cursor);
    const p = await call(
      client.GET("/api/v1/routers", {
        params: {
          query: {
            ...query({ q }),
            ...(bad && { problems: true }),
            ...(order !== undefined && { sort: order.by as Sort, desc: order.down }),
            offset,
            limit,
          },
        },
      }),
    );
    return { ...p, next: offset + p.items.length < p.total ? String(offset + limit) : undefined };
  });
  return (
    <Load of={routers} rows={12}>
      {(l) =>
        l.routers === 0 ? (
          <Notice tone="info">
            No router has connected yet. Add the first one under <Link to="/collectors">Collectors</Link>, then point
            its BGP or BMP session at a collector.
          </Notice>
        ) : (
          <section>
            <div className="head">
              <h2>All routers</h2>
              <p>
                {count(l.up)} of {count(l.routers)} up, over {plural(l.sessions, "session")}
              </p>
              <div className="actions">
                <label className="check">
                  <input type="checkbox" checked={bad} onChange={(e) => setBad(e.target.checked)} />
                  Only problems
                </label>
                <input
                  type="search"
                  aria-label="Filter routers"
                  placeholder="Name or location"
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                />
              </div>
            </div>
            {open !== undefined && (
              <section className="panel">
                <div className="head">
                  <h3>{open}</h3>
                  <Link to="/search" search={{ q: term("router", open) }}>
                    Show its routes
                  </Link>
                  <div className="actions">
                    {operator && <EditRouter key={open} of={open} onNamed={setOpen} />}
                    <button type="button" onClick={() => setOpen(undefined)}>
                      Close
                    </button>
                  </div>
                </div>
                <Sessions key={open} of={open} onGone={() => setOpen(undefined)} />
              </section>
            )}
            {l.items.length === 0 ? (
              <Empty title={bad && q === "" ? "Every session is up" : "No router matches"} />
            ) : (
              <Table<RouterInfo>
                label="Routers"
                rows={l.items}
                pages={pages}
                order={{ by: order?.by, down: order?.down ?? false, set: (by, down) => setOrder({ by, down }) }}
                id={(r) => r.name}
                selected={(r) => r.name === open}
                columns={[
                  {
                    head: "Router",
                    by: "name",
                    cell: (r) => (
                      <button
                        type="button"
                        className="link"
                        aria-expanded={r.name === open}
                        onClick={() => setOpen(r.name)}
                      >
                        {r.name}
                      </button>
                    ),
                  },
                  {
                    head: "Location",
                    by: "location",
                    cell: (r) => r.location !== undefined && <Find q={term("location", r.location)}>{r.location}</Find>,
                  },
                  { head: "Address", by: "address", cell: (r) => <Addr ip={r.address} /> },
                  {
                    head: "State",
                    by: "down",
                    cell: (r) =>
                      r.down === 0 ? (
                        state(r)
                      ) : (
                        <button
                          type="button"
                          className="link"
                          title={`Show the sessions of ${r.name}`}
                          aria-expanded={r.name === open}
                          onClick={() => setOpen(r.name)}
                        >
                          {state(r)}
                        </button>
                      ),
                  },
                  { head: "Sessions", num: true, by: "sessions", cell: (r) => count(r.sessions) },
                  { head: "Collectors", cell: (r) => some(r.collectors) },
                  { head: "Routes", num: true, by: "routes", cell: (r) => count(r.routes) },
                  { head: "Resets", num: true, by: "resets", cell: (r) => count(r.resets) },
                  { head: "Session change", by: "changed", num: true, cell: (r) => <Changed at={r.changed} /> },
                ]}
              />
            )}
          </section>
        )
      }
    </Load>
  );
}

const some = (names: string[]): string =>
  names.length > 3 ? `${names.slice(0, 3).join(", ")} and ${names.length - 3} more` : names.join(", ");

function Collectors() {
  const collectors = useQuery(collectorsQuery);
  return (
    <section>
      <h2>Collectors</h2>
      <Load of={collectors}>
        {(l) => (
          <Table
            label="Collectors"
            rows={l.items}
            id={(c) => c.id}
            find={(c) => `${c.id} ${c.location} ${c.remote_address} ${c.version}`}
            columns={[
              { head: "Name", sort: (c) => c.id, cell: (c) => c.id },
              {
                head: "State",
                cell: (c) => <CollectorState of={c} />,
              },
              { head: "Location", cell: (c) => c.location },
              { head: "Sessions up", num: true, sort: (c) => c.sessions, cell: (c) => count(c.sessions) },
              { head: "Standby", num: true, sort: (c) => c.standby, cell: (c) => count(c.standby) },
              { head: "Address", cell: (c) => <span className="addr">{c.remote_address}</span> },
              { head: "Last seen", cell: (c) => ago(c.last_seen) },
              { head: "Version", cell: (c) => c.version },
            ]}
          />
        )}
      </Load>
      <p className="hint">
        A router can peer with several collectors. One of them records its changes and the others stand by, so nothing
        is stored twice. Add and change collectors under <Link to="/collectors">Collectors</Link>.
      </p>
    </section>
  );
}

function Log() {
  const [text, setText] = useState("");
  const q = useSettled(text.trim(), 200);
  const [events, pages] = useServerPages<PeerEvent>(["peer-events", q], async (cursor, limit) => {
    const { items } = await call(
      client.GET("/api/v1/peers/events", { params: { query: { ...query({ q }), before: Number(cursor), limit } } }),
    );
    return { items, next: items.length === limit ? String(items.at(-1)?.id) : undefined };
  });
  return (
    <section>
      <div className="head">
        <h2>Session log</h2>
        <p>The last 7 days</p>
        <div className="actions">
          <input
            type="search"
            aria-label="Filter the session log"
            placeholder="Router or reason"
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
        </div>
      </div>
      <Load of={events} rows={12}>
        {(l) => (
          <Table<PeerEvent>
            label="Session log"
            rows={l.items}
            pages={pages}
            id={(e) => e.id}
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
  return (
    <>
      <div className="head">
        <h1>Routers</h1>
        <p>Routers that send their routes, and the collectors that receive them.</p>
      </div>
      <Routers />
      <Collectors />
      <Log />
    </>
  );
}
