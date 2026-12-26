import { hashKey, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, type Fleet, query } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { byEgress, neighbors } from "../lib/bgp";
import { ago } from "../lib/format";
import { timed } from "../lib/live";
import { useAccess } from "../lib/session";
import { Choice, Empty, Load, Table } from "../ui/base";
import { Compare } from "../ui/Compare";
import { useExitColors } from "../ui/exits";
import { FleetMap } from "../ui/FleetMap";
import { type Destination, Inspector } from "../ui/Inspector";
import { InNetBox } from "../ui/NetBox";
import { Outside } from "../ui/Outside";
import { Find, RouteLink } from "../ui/route";
import { Strands } from "../ui/Strands";
import { TableTag } from "../ui/TableTag";
import { Trace } from "../ui/Trace";
import { Head, Membership } from "./reach/Head";
import { History } from "./reach/History";
import { Paths } from "./reach/Paths";
import { Routers } from "./reach/Routers";
import { moved } from "./reach/Since";
import { InWords, Matched } from "./reach/Words";

/** Up to this many routers get a strand and a name each. */
const FEW = 12;

export function Reach() {
  const { address, vrf: asked, family, nlri, rd, location, router, at } = useSearch({ from: "/reach" });
  const access = useAccess();
  // Whoever sees a single VRF does not have to name it.
  const vrf = asked ?? (access.global || address === undefined || access.vrfs.length > 1 ? undefined : access.vrfs[0]);
  const target: Destination = address === undefined ? { family, nlri, rd } : { address, vrf };
  const known = address !== undefined || nlri !== undefined;
  const reach = useQuery({
    queryKey: ["reach", target, location, at],
    queryFn: () =>
      call(client.GET("/api/v1/routes/routers", { params: { query: query({ ...target, location, at }) } })),
    // Another moment may take a while to load. The answer for another destination must not stay on the page.
    placeholderData: (before, from) => (hashKey([from?.queryKey[1]]) === hashKey([target]) ? before : undefined),
    enabled: known && (address === undefined || access.global || vrf !== undefined),
    ...timed(at),
  });
  if (!known) return <Empty title="Search for an address or a prefix to start" />;
  return (
    <>
      <Head
        target={target}
        of={reach.isPlaceholderData ? undefined : reach.data}
        location={location}
        router={router}
        at={at}
      />
      {(address === undefined || access.global || vrf !== undefined) && (
        <Load of={reach}>
          {(f) => <Answer key={address ?? nlri} of={f} target={target} location={location} router={router} at={at} />}
        </Load>
      )}
      {address !== undefined && !access.global && vrf === undefined && (
        <section>
          <h2>Look it up in a VRF</h2>
          <ul className="tags">
            {access.vrfs.map((v) => (
              <li key={v}>
                <Link to="/reach" search={query({ address, vrf: v, at })}>
                  {v}
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
      {/^[0-9a-f:.]+(\/\d+)?$/i.test(address ?? nlri ?? "") && <InNetBox resource={address ?? nlri ?? ""} />}
      {access.full &&
        vrf === undefined &&
        rd === undefined &&
        (family === undefined || family.endsWith("-unicast")) && (
          <Outside
            resource={address ?? nlri ?? ""}
            origins={
              at === undefined ? [...new Set((reach.data?.paths ?? []).flatMap((p) => p.route.origin_as ?? []))] : []
            }
          />
        )}
      {address !== undefined && vrf === undefined && access.search && (access.full || access.vrfs.length > 0) && (
        <InVPNs address={address} at={at} />
      )}
    </>
  );
}

function Answer({
  of,
  target,
  location,
  router,
  at,
}: {
  of: Fleet;
  target: Destination;
  location: string | undefined;
  router: string | undefined;
  at: string | undefined;
}) {
  const navigate = useNavigate({ from: "/reach" });
  const { history } = useAccess();
  const [group, setGroup] = useState<"exit" | "egress">("exit");
  const shownAs = group === "egress" ? byEgress(of) : of;
  const color = useExitColors(shownAs.exits);
  const [exit, setExit] = useState<number>();
  const routed = of.exits.some((e) => e.kind !== "no-route");
  const origin = of.paths[0]?.route;
  const shown =
    of.routers.find((r) => r.router === router) ??
    of.routers.find((r) => r.trouble !== undefined && r.basis !== "none") ??
    of.routers.find((r) => r.basis === "loc-rib") ??
    of.routers.find((r) => r.basis !== "none");
  const select = (r: string) =>
    void navigate({ search: (s) => ({ ...s, router: r }), replace: true, resetScroll: false });
  const map = { of: shownAs, color, selected: shown?.router, onSelect: select };
  // Asked once, and not under a key that changes refresh: the page is about the past.
  const now = useQuery({
    queryKey: ["now", target, location],
    queryFn: () => call(client.GET("/api/v1/routes/routers", { params: { query: query({ ...target, location }) } })),
    enabled: at !== undefined,
    staleTime: 60_000,
    retry: false,
  });
  const as = useASLabels(neighbors([...of.exits, ...(now.data?.exits ?? [])]));
  const since = at === undefined || now.data === undefined ? undefined : moved(of, now.data, as);
  const many = routed && shown !== undefined && of.routers.length > 1;
  return (
    <>
      <InWords of={of} />
      <Matched of={of} asked={target.address} />
      {history && (
        <History route={origin} at={at}>
          {since !== undefined && (
            <p className="since">
              <strong>Since then</strong> <span>{since.text}</span>
            </p>
          )}
        </History>
      )}
      <Membership target={target} of={of} at={at} />
      {routed && shown !== undefined && <Trace target={target} router={shown.router} at={at} onSelect={select} />}
      {routed && (
        <section aria-label="Where traffic leaves">
          <div className="head">
            <h2>Where traffic leaves</h2>
            {of.exits.some((e) => e.kind === "neighbor") && (
              <Choice
                label="Group the routers"
                value={group}
                options={[
                  ["exit", "By neighbor network"],
                  ["egress", "By egress router"],
                ]}
                onChange={(g) => {
                  setGroup(g);
                  setExit(undefined);
                }}
              />
            )}
          </div>
          {of.routers.length <= FEW ? <Strands {...map} /> : <FleetMap {...map} exit={exit} onExit={setExit} />}
        </section>
      )}
      {!routed && at !== undefined && <p>Move the timeline to a moment when it was reachable.</p>}
      {routed && (
        <div className="split">
          <Routers
            of={shownAs}
            now={since?.exits}
            color={color}
            exit={exit}
            selected={shown?.router}
            onSelect={select}
          />
          {shown !== undefined && <Inspector target={target} router={shown.router} at={at} />}
        </div>
      )}
      {routed && origin !== undefined && <Paths of={shownAs} color={color} at={at} />}
      {many && (
        <Compare
          key={shown.router}
          target={target}
          router={shown.router}
          others={of.routers.map((r) => r.router)}
          at={at}
        />
      )}
    </>
  );
}

/** The same address inside customer networks, where it can mean something else. */
function InVPNs({ address, at }: { address: string; at: string | undefined }) {
  const q = `table:vpn ${address}`;
  const found = useQuery({
    queryKey: ["vpns", q, at],
    queryFn: () => call(client.GET("/api/v1/routes/destinations", { params: { query: query({ q, at, limit: 8 }) } })),
    ...timed(at),
  });
  const items = found.data?.items ?? [];
  if (items.length === 0) return null;
  return (
    <section>
      <div className="head">
        <h2>The same address inside VPNs</h2>
        <Link to="/search" search={query({ q, at })}>
          Show all
        </Link>
      </div>
      <Table
        label="Inside VPNs"
        rows={items}
        id={(d) => `${d.family}${d.rd ?? ""}${d.nlri}`}
        columns={[
          { head: "Destination", cell: (d) => <RouteLink route={d} at={at} /> },
          { head: "Routing table", cell: (d) => <TableTag of={d} /> },
          {
            head: "Route targets",
            wide: true,
            cell: (d) => d.route_targets.map((t) => <Find key={t} q={`rt:${t}`}>{`${t} `}</Find>),
          },
          { head: "Routers", num: true, cell: (d) => d.routers },
          { head: "Changed", cell: (d) => ago(d.changed_at) },
        ]}
      />
    </section>
  );
}
