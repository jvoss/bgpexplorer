import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useState } from "react";
import type { Peer } from "../lib/api";
import { term } from "../lib/scope";
import { Choice, Empty, Load, SelectField } from "../ui/base";
import { Drops, LeastStable, type Range, RANGES, RouteChanges, TableSizes } from "../ui/Trends";
import { Log, peersOf, Sessions, shows } from "./network/Sessions";

const key = (p: Peer) => `${p.collector}|${p.id}`;

/** Everything that is measured about one router. */
export function RouterDetail() {
  const { router } = useParams({ from: "/network/$router" });
  const peers = useQuery(peersOf(router));
  return (
    <>
      <div className="head">
        <h1>{router}</h1>
        <Link to="/network">All routers</Link>
        <Link to="/search" search={{ q: term("router", router) }}>
          Show its routes
        </Link>
      </div>
      <Load of={peers}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title="No router has this name">
              <p>It may have another name now, or its sessions were removed.</p>
            </Empty>
          ) : (
            <Statistics key={router} router={router} peers={items} />
          )
        }
      </Load>
    </>
  );
}

function Statistics({ router, peers }: { router: string; peers: Peer[] }) {
  const navigate = useNavigate();
  const [range, setRange] = useState<Range>("6");
  const [session, setSession] = useState("");
  const one = peers.find((p) => key(p) === session);
  const of = { range, router, ...(one !== undefined && { collector: one.collector, peer_id: one.id }) };
  const several = new Set(peers.map((p) => p.collector)).size > 1;
  return (
    <>
      <section>
        <h2>Sessions</h2>
        <Sessions of={router} onGone={() => void navigate({ to: "/network" })} />
      </section>
      <div className="filters">
        <Choice label="Time range" value={range} options={RANGES} onChange={setRange} />
        {peers.length > 1 && (
          <SelectField
            label="Session"
            value={one === undefined ? "" : session}
            options={[
              ["", "All sessions"],
              ...peers.map((p) => [key(p), several ? `${shows(p)}, at ${p.collector}` : shows(p)] as const),
            ]}
            onChange={setSession}
          />
        )}
      </div>
      <TableSizes of={of} />
      <RouteChanges of={of} />
      <Drops of={of} bmp={(one === undefined ? peers : [one]).some((p) => p.source === "bmp")} />
      <LeastStable of={{ range, router }} />
      <Log of={router} />
    </>
  );
}
