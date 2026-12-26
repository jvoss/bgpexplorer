import { hashKey, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type ReactNode, useRef, useState } from "react";
import { call, client, type Fleet, query } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { byEgress, neighbors, routeName } from "../lib/bgp";
import { ago } from "../lib/format";
import { timed } from "../lib/live";
import { useMedia } from "../lib/media";
import { ours } from "../lib/outside";
import { useAccess } from "../lib/session";
import { Choice, Dialog, Empty, Load, Notice, Table } from "../ui/base";
import { Compare } from "../ui/Compare";
import { useExitColors } from "../ui/exits";
import { Icon } from "../ui/Icon";
import { byWeight, Points } from "../ui/Points";
import { FleetMap } from "../ui/FleetMap";
import { type Destination, Inspector } from "../ui/Inspector";
import { InNetBox } from "../ui/NetBox";
import { Outside, OutsideLine } from "../ui/Outside";
import { Find, RouteLink } from "../ui/route";
import { Strands } from "../ui/Strands";
import { TableTag } from "../ui/TableTag";
import { named } from "../ui/Ways";
import { Head, Membership } from "./reach/Head";
import { History } from "./reach/History";
import { Paths } from "./reach/Paths";
import { Routers } from "./reach/Routers";
import { moved } from "./reach/Since";
import { InWords, Matched } from "./reach/Words";

/** Too narrow for the details beside the list. The stylesheet uses the same width. */
const STACKED = "(max-width: 74.99rem)";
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
  const outside =
    access.full && vrf === undefined && rd === undefined && (family === undefined || family.endsWith("-unicast"))
      ? (address ?? nlri ?? "")
      : undefined;
  // Sources outside know only the present, so the past is not compared with them.
  const mine = at === undefined && reach.data !== undefined ? ours(reach.data) : undefined;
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
          {(f) => (
            <Answer key={address ?? nlri} of={f} target={target} location={location} router={router} at={at}>
              {outside !== undefined && at === undefined && <OutsideLine resource={outside} ours={mine} />}
            </Answer>
          )}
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
      {outside !== undefined && <Outside resource={outside} ours={mine} past={at !== undefined} />}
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
  children,
}: {
  of: Fleet;
  target: Destination;
  location: string | undefined;
  router: string | undefined;
  at: string | undefined;
  /** Stands with the answer in words. */
  children: ReactNode;
}) {
  const navigate = useNavigate({ from: "/reach" });
  const { history } = useAccess();
  const [group, setGroup] = useState<"exit" | "egress">("exit");
  const shownAs = group === "egress" ? byEgress(of) : of;
  const color = useExitColors(shownAs.exits);
  const [exit, setExit] = useState<number>();
  const routed = of.exits.some((e) => e.kind !== "no-route");
  const origin = of.paths[0]?.route;
  const chosen = named(of, router);
  const shown =
    of.routers.find((r) => r.router === chosen) ??
    of.routers.find((r) => r.trouble !== undefined && r.basis !== "none") ??
    of.routers.find((r) => r.basis === "loc-rib") ??
    of.routers.find((r) => r.basis !== "none");
  const narrow = useMedia(STACKED);
  const top = useRef<HTMLDivElement>(null);
  const select = (r: string | undefined) =>
    void navigate({
      search: (s) => query({ ...s, router: r }),
      // Over the page, the way back closes it.
      replace: !narrow || r === undefined,
      resetScroll: false,
    });
  /** From farther down the page, back to the list and the details beside it. */
  const show = () => top.current?.scrollIntoView({ block: "start" });
  const goTo = (r: string) => {
    select(r);
    show();
  };
  const map = { of: shownAs, color, selected: chosen, onSelect: goTo };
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
  const { urgent, rest } = byWeight(of.answer.points);
  const name = target.address ?? routeName(target.nlri ?? "");
  return (
    <>
      {/* Above all that it moves, so that nothing shifts under the hand that drags it. */}
      {history && (
        <History route={origin} at={at}>
          {since !== undefined && (
            <p className="since">
              <strong>Since then</strong> <span>{since.text}</span>
            </p>
          )}
        </History>
      )}
      <InWords headline={of.answer.headline} points={urgent} />
      <Matched of={of} asked={target.address} />
      {children}
      {router !== undefined && chosen === undefined && (
        <Notice tone="warning">No router called {router} reports this kind of route.</Notice>
      )}
      <Membership target={target} of={of} at={at} />
      {routed && (
        <div className="split routers" ref={top}>
          <Routers
            of={shownAs}
            now={since?.exits}
            color={color}
            exit={exit}
            onExit={setExit}
            selected={narrow ? chosen : shown?.router}
            onSelect={select}
          />
          {!narrow && shown !== undefined && (
            <Inspector
              target={target}
              router={shown.router}
              at={at}
              whole
              unasked={chosen === undefined}
              onSelect={select}
            />
          )}
        </div>
      )}
      {narrow && chosen !== undefined && (
        <Dialog title={`${name} on ${chosen}`} className="sheet" onClose={() => select(undefined)}>
          <button type="button" className="square" aria-label="Close" onClick={() => select(undefined)}>
            <Icon name="close" />
          </button>
          <Inspector target={target} router={chosen} at={at} whole onSelect={select} />
        </Dialog>
      )}
      {!routed && at !== undefined && <p>Move the timeline to a moment when it was reachable.</p>}
      {rest.length > 0 && (
        <section className="answer" aria-label="Also worth knowing">
          <Points of={rest} />
        </section>
      )}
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
            {chosen !== undefined && of.routers.length > FEW && <span className="hint">The ring marks {chosen}.</span>}
          </div>
          {of.routers.length <= FEW ? (
            <Strands {...map} />
          ) : (
            <FleetMap
              {...map}
              exit={exit}
              onExit={(e) => {
                setExit(e);
                if (e !== undefined) show();
              }}
            />
          )}
        </section>
      )}
      {routed && origin !== undefined && <Paths of={shownAs} color={color} at={at} />}
      {routed && shown !== undefined && of.routers.length > 1 && (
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
