import { hashKey, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type ReactNode, useRef, useState } from "react";
import { call, client, type Fleet, query } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { byEgress, neighbors, routeName } from "../lib/bgp";
import { ago } from "../lib/format";
import { byLocation, byPath, type Group, type Grouping, guess, inside, located } from "../lib/groups";
import { timed } from "../lib/live";
import { useMedia } from "../lib/media";
import { ours } from "../lib/outside";
import { useAccess } from "../lib/session";
import { Choice, Dialog, Empty, Load, Notice, Table } from "../ui/base";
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
import { LocationDetails, PathDetails } from "./reach/Details";
import { Head, Membership } from "./reach/Head";
import { History } from "./reach/History";
import { Routers } from "./reach/Routers";
import { moved } from "./reach/Since";
import { Strip } from "./reach/Strip";

/** Too narrow for the details beside the list. The stylesheet uses the same width. */
const STACKED = "(max-width: 74.99rem)";
const groupings: Grouping[] = ["location", "path", "router", "map"];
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
      {address !== undefined && reach.data !== undefined && !reach.isPlaceholderData && (
        <InTables of={reach.data} address={address} at={at} />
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

interface AnswerProps {
  of: Fleet;
  target: Destination;
  location: string | undefined;
  router: string | undefined;
  at: string | undefined;
  /** How the internet sees it. */
  children: ReactNode;
}

function Answer({ of, target, location, router, at, children }: AnswerProps) {
  const navigate = useNavigate({ from: "/reach" });
  const { by: asked, pick, with: other } = useSearch({ from: "/reach" });
  const { history } = useAccess();
  const by = groupings.find((g) => g === asked) ?? (located(of) ? "location" : "path");
  const [ends, setEnds] = useState<"exit" | "egress">("exit");
  const [exit, setExit] = useState<number>();
  // Names are only a guess at places, so nobody sees it before they ask for it.
  const [guessed, setGuessed] = useState(false);
  // The list says which router an exit is on. Only its way from the map keeps the groups of the map.
  const listed = ends === "egress" && (by === "map" || exit !== undefined) ? byEgress(of) : of;
  const color = useExitColors(listed.exits);
  const routed = of.exits.some((e) => e.kind !== "no-route");
  const chosen = named(of, router);
  const guesses = located(of) ? undefined : guess(listed);
  const groups =
    by === "path" ? byPath(listed) : by !== "location" ? [] : guessed && guesses ? guesses : byLocation(listed);
  // Until somebody chooses, the details are about the first of the list.
  const group = chosen === undefined ? (groups.find((g) => g.key === pick) ?? groups[0]) : undefined;
  const lone = by === "location" && group?.routers.length === 1 ? group.routers[0]?.router : undefined;
  const shown =
    chosen ??
    lone ??
    (
      of.routers.find((r) => r.trouble !== undefined && r.basis !== "none") ??
      of.routers.find((r) => r.basis === "loc-rib") ??
      of.routers.find((r) => r.basis !== "none")
    )?.router;
  const narrow = useMedia(STACKED);
  const top = useRef<HTMLDivElement>(null);
  const go = (to: { router?: string | undefined; pick?: string | undefined; with?: string | undefined }) =>
    void navigate({
      search: (s) => query({ ...s, router: undefined, pick: undefined, with: undefined, ...to }),
      // Over the page, the way back closes it.
      replace: !narrow || (to.router === undefined && to.pick === undefined),
      resetScroll: false,
    });
  const select = (r: string) => go({ router: r });
  const view = (to: Grouping) =>
    void navigate({
      search: (s) => query({ ...s, by: to, pick: undefined }),
      replace: true,
      resetScroll: false,
    });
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
  // The strip has said the rest.
  const { urgent, rest } = byWeight(of.answer.points.filter((p) => p.topic === undefined));
  const name = target.address ?? routeName(target.nlri ?? "");
  const isInside = inside(of);
  const details =
    group !== undefined && lone === undefined ? (
      by === "path" ? (
        <PathDetails key={group.key} target={target} of={listed} group={group} at={at} onRouter={select} />
      ) : (
        <LocationDetails key={group.key} target={target} of={listed} group={group} at={at} onRouter={select} />
      )
    ) : (
      shown !== undefined && (
        <Inspector
          key={shown}
          target={target}
          router={shown}
          at={at}
          whole
          routers={of.routers}
          other={other}
          onOther={(w) => go({ router: shown, with: w })}
          onSelect={select}
        />
      )
    );
  const open = chosen !== undefined || (pick !== undefined && group?.key === pick);
  const close = () => go({});
  return (
    <>
      <Strip
        of={of}
        asked={target.address}
        location={location}
        timeline={
          history && (
            <History route={of.paths[0]?.route} location={location} at={at}>
              {since !== undefined && (
                <p className="since">
                  <strong>Since then</strong> <span>{since.text}</span>
                </p>
              )}
            </History>
          )
        }
      >
        {children}
      </Strip>
      {urgent.length > 0 && (
        <section className="answer" aria-label="Needs attention">
          <Points of={urgent} />
        </section>
      )}
      {router !== undefined && chosen === undefined && (
        <Notice tone="warning">No router called {router} reports this kind of route.</Notice>
      )}
      <Membership target={target} of={of} at={at} />
      {routed && (
        <>
          <div className="views">
            <Choice
              label="List by"
              value={by}
              options={[
                ["location", "Locations"],
                ["path", isInside ? "Origins" : "Paths"],
                ["router", "Routers"],
                ["map", "Map"],
              ]}
              onChange={view}
            />
            {isInside && (
              <p className="hint">
                It starts inside your network, so there is no AS path. Routers in between are not in BGP.
              </p>
            )}
            {by === "map" && of.exits.some((e) => e.kind === "neighbor") && (
              <Choice
                label="Group the exits"
                value={ends}
                options={[
                  ["exit", "By neighbor network"],
                  ["egress", "By egress router"],
                ]}
                onChange={(g) => {
                  setEnds(g);
                  setExit(undefined);
                }}
              />
            )}
            {by === "map" && exit !== undefined && (
              <button type="button" onClick={() => view("router")}>
                List these routers
              </button>
            )}
            {by === "map" && chosen !== undefined && of.routers.length > FEW && (
              <span className="hint">The ring marks {chosen}.</span>
            )}
          </div>
          {by === "location" && !located(of) && !(guessed && guesses !== undefined) && (
            <Nowhere of={guesses} onGuess={() => setGuessed(true)} />
          )}
          <div className="split routers" ref={top}>
            {by !== "map" ? (
              <Routers
                key={by}
                of={listed}
                by={by}
                groups={groups}
                inside={isInside}
                now={since?.exits}
                color={color}
                exit={exit}
                onExit={setExit}
                router={narrow ? chosen : (chosen ?? lone ?? (by === "router" ? shown : undefined))}
                group={narrow && pick === undefined ? undefined : group?.key}
                onRouter={select}
                onGroup={(key) => {
                  const only = by === "location" ? groups.find((g) => g.key === key)?.routers : undefined;
                  if (only?.length === 1 && only[0] !== undefined) select(only[0].router);
                  else go({ pick: key });
                }}
              />
            ) : (
              <section aria-label="Where traffic leaves">
                {of.routers.length <= FEW ? (
                  <Strands of={listed} color={color} selected={chosen} onSelect={select} />
                ) : (
                  <FleetMap
                    of={listed}
                    color={color}
                    selected={chosen}
                    onSelect={select}
                    exit={exit}
                    onExit={setExit}
                  />
                )}
              </section>
            )}
            {!narrow && details}
          </div>
        </>
      )}
      {narrow && open && details !== false && (
        <Dialog title={chosen === undefined ? name : `${name} on ${chosen}`} className="sheet" onClose={close}>
          <button type="button" className="square" aria-label="Close" onClick={close}>
            <Icon name="close" />
          </button>
          {details}
        </Dialog>
      )}
      {!routed && at !== undefined && <p>Move the timeline to a moment when it was reachable.</p>}
      {rest.length > 0 && (
        <section className="answer" aria-label="Also worth knowing">
          <Points of={rest} />
        </section>
      )}
    </>
  );
}

/** What to do as long as nobody has said where routers stand. */
function Nowhere({ of, onGuess }: { of: Group[] | undefined; onGuess: () => void }) {
  return (
    <Notice tone="info">
      <p>
        No router has a location yet. Collectors can set them by router or by address range, and NetBox can fill them
        in.
      </p>
      {of !== undefined && (
        <p>
          The names of your routers begin with{" "}
          {of
            .slice(0, 4)
            .map((g) => g.name)
            .join(", ")}
          {of.length > 4 && ` and ${of.length - 4} more`}.{" "}
          <button type="button" className="link" onClick={onGuess}>
            Group them by that for now
          </button>
        </p>
      )}
    </Notice>
  );
}

/** VRFs that routers report over BMP and that have the address too. */
function InTables({ of, address, at }: { of: Fleet; address: string; at: string | undefined }) {
  const others = of.tables.filter((t) => t.name !== of.table);
  if (others.length === 0) return null;
  const choose = of.exits.every((e) => e.kind === "no-route");
  return (
    <section>
      <h2>{choose ? "Choose a VRF" : "The same address in other VRFs"}</h2>
      {choose && <p>The global table has no route to it, but these VRFs do.</p>}
      <Table
        label="In other VRFs"
        rows={others}
        id={(t) => t.name}
        columns={[
          {
            head: "VRF",
            cell: (t) => (
              <Link to="/reach" search={query({ address, vrf: t.name, at })}>
                {t.name}
              </Link>
            ),
          },
          { head: "Longest match", cell: (t) => <span className="addr">{t.prefix}</span> },
          { head: "Routers", num: true, cell: (t) => t.routers },
        ]}
      />
    </section>
  );
}

/** The same address inside customer networks, where it can mean something else. */
function InVPNs({ address, at }: { address: string; at: string | undefined }) {
  // Not table:vpn, which has the VRFs that routers report as well.
  const q = `family:vpnv4 family:vpnv6 family:l2vpn-evpn ${address}`;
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
