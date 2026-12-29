import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { call, client, type Peer, type PeerEvent, query } from "../../lib/api";
import { familyName, RIBS } from "../../lib/bgp";
import { count, plural, since, stamp } from "../../lib/format";
import { useServerPages } from "../../lib/rows";
import { useCan } from "../../lib/session";
import { useSettled } from "../../lib/settled";
import { Confirm, Load, Status, Table } from "../../ui/base";
import { Addr } from "../../ui/NetBox";
import { RouterCounts } from "../../ui/RouterCounts";
import { Changed } from "../../ui/route";

/** Says what a session tells about. */
export function shows(p: Peer): string {
  if (p.source === "bgp") return "BGP, the best paths it advertises";
  const vrf = p.vrf_name ?? p.vrf_rd;
  const where = vrf === undefined ? "" : ` in VRF ${vrf}`;
  if (p.rib === "loc-rib") return `BMP, its own routing table${where}`;
  return `BMP, ${RIBS[p.rib as keyof typeof RIBS].name} of AS${p.asn} ${p.address}${where}`;
}

export const peersOf = (router: string) => ({
  queryKey: ["peers", router],
  queryFn: () => call(client.GET("/api/v1/peers", { params: { query: { router } } })),
});

/** The sessions with one router. */
export function Sessions({ of, onGone }: { of: string; onGone: () => void }) {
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
                {p.held_since !== undefined && p.held_until !== undefined && (
                  <div className="hint">
                    Down since {since(p.held_since)}. Its routes stay until {since(p.held_until)}, in case it comes
                    back.
                  </div>
                )}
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
              {p.up && !p.synced && <div className="hint">Still arriving</div>}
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

/** When sessions went up and down, of all routers or of one. */
export function Log({ of }: { of?: string }) {
  const [text, setText] = useState("");
  const q = useSettled(text.trim(), 200);
  const [events, pages] = useServerPages<PeerEvent>(["peer-events", q, of], async (cursor, limit) => {
    const { items } = await call(
      client.GET("/api/v1/peers/events", {
        params: { query: { ...query({ q, router: of ?? "" }), before: Number(cursor), limit } },
      }),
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
            placeholder={of === undefined ? "Router or reason" : "Neighbor or reason"}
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
              ...(of === undefined ? [{ head: "Router", cell: (e: PeerEvent) => e.router_name }] : []),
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
