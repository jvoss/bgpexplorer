import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import type { paths } from "../gen/api";
import { call, client, query, type RouterInfo } from "../lib/api";
import { ago, count, plural } from "../lib/format";
import { collectorsQuery } from "../lib/queries";
import { type PageOf, useServerPages } from "../lib/rows";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { useSettled } from "../lib/settled";
import { Empty, Load, Notice, Status, Table } from "../ui/base";
import { NameRouter } from "../ui/NameRouter";
import { Addr } from "../ui/NetBox";
import { Changed, Find } from "../ui/route";
import { CollectorState } from "./CollectorList";
import { Log, peersOf, Sessions } from "./network/Sessions";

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
                  <Link to="/network/$router" params={{ router: open }}>
                    Statistics
                  </Link>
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
                  {
                    head: "Routes",
                    num: true,
                    by: "routes",
                    cell: (r) => (
                      <>
                        {(r.routes > 0 || r.arriving === 0) && count(r.routes)}
                        {r.arriving > 0 && <div className="hint">Still arriving</div>}
                      </>
                    ),
                  },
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
