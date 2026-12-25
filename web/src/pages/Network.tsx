import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, type Peer } from "../lib/api";
import { familyName, RIBS } from "../lib/bgp";
import { ago, count, stamp } from "../lib/format";
import { useCan } from "../lib/session";
import { Confirm, Empty, Load, Status, Table } from "../ui/base";

const REFRESH = 10_000;

const natural = new Intl.Collator("en", { numeric: true });

/** Sorts by router, with a router's own view before those of its neighbors. */
export const byRouter = (peers: Peer[]): Peer[] =>
  peers.toSorted(
    (a, b) =>
      natural.compare(a.router_name, b.router_name) ||
      a.source.localeCompare(b.source) ||
      Number(b.rib === "loc-rib") - Number(a.rib === "loc-rib") ||
      natural.compare(a.address, b.address),
  );

function shows(p: Peer): string {
  if (p.source === "bgp") return "Best paths it advertises";
  if (p.rib === "loc-rib") return "Its own routing table";
  return `${RIBS[p.rib as keyof typeof RIBS].name} of AS${p.asn} ${p.address}`;
}

export function Network() {
  const admin = useCan("admin");
  const queries = useQueryClient();
  const [removing, setRemoving] = useState<string>();
  const collectors = useQuery({
    queryKey: ["collectors"],
    queryFn: () => call(client.GET("/api/v1/collectors")),
    refetchInterval: REFRESH,
  });
  const peers = useQuery({
    queryKey: ["peers"],
    queryFn: () => call(client.GET("/api/v1/peers")),
    refetchInterval: REFRESH,
  });
  const events = useQuery({
    queryKey: ["peer-events"],
    queryFn: () => call(client.GET("/api/v1/peers/events", { params: { query: { limit: 50 } } })),
    refetchInterval: REFRESH,
  });
  const remove = useMutation({
    mutationFn: (id: string) => call(client.DELETE("/api/v1/collectors/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries();
    },
  });
  return (
    <>
      <div className="head">
        <h1>Network</h1>
        <p>Routers that send their routes, and the collectors that receive them.</p>
      </div>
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
      <Load of={peers}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No router has connected yet">
              <p>
                Add a neighbor to a collector&apos;s configuration, then point the router&apos;s BGP or BMP session at
                it.
              </p>
            </Empty>
          ) : (
            <Table<Peer>
              label="Views of each router"
              rows={byRouter(l.items)}
              id={(p) => p.collector + p.id}
              group={(p) => p.router_name}
              columns={[
                {
                  head: "Router",
                  cell: (p, first) =>
                    first && (
                      <>
                        <Link to="/search" search={{ q: `router:${p.router_name}` }}>
                          {p.router_name}
                        </Link>{" "}
                        <span className="quiet">{p.router}</span>
                      </>
                    ),
                },
                {
                  head: "State",
                  cell: (p) =>
                    p.up ? (
                      <Status tone="good">Up</Status>
                    ) : (
                      <Status tone="critical" title={p.down_reason ?? ""}>
                        Down
                      </Status>
                    ),
                },
                { head: "Session", cell: (p) => (p.source === "bgp" ? "BGP" : "BMP") },
                { head: "Shows", cell: shows },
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
                { head: "Collector", cell: (p) => p.collector },
              ]}
            />
          )
        }
      </Load>
      <section>
        <h2>Collectors</h2>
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
      </section>
      <section>
        <h2>Session log</h2>
        <Load of={events}>
          {(l) => (
            <Table
              label="Session log"
              rows={l.items}
              id={(e) => e.id}
              columns={[
                { head: "Time", cell: (e) => stamp(e.time) },
                {
                  head: "Event",
                  cell: (e) => (e.up ? <Status tone="good">Up</Status> : <Status tone="critical">Down</Status>),
                },
                { head: "Router", cell: (e) => e.router_name },
                { head: "Neighbor", cell: (e) => <span className="addr">{e.address}</span> },
                { head: "Reason", wide: true, cell: (e) => e.reason },
              ]}
            />
          )}
        </Load>
      </section>
    </>
  );
}
