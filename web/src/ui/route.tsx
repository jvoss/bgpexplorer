import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { type ASName, call, client, type Peer, type Route } from "../lib/api";
import { brief, useASLabels, useASName } from "../lib/asnames";
import { communityHelp, evpnType, familyName, ORIGINS, RIBS, routeName, viewName } from "../lib/bgp";
import { stamp } from "../lib/format";
import { peersQuery } from "../lib/queries";

/** Links to the view of how every router reaches a route. */
export function RouteLink({ route, at }: { route: Pick<Route, "family" | "nlri" | "rd">; at?: string | undefined }) {
  return (
    <Link
      className="addr"
      to="/reach"
      search={{
        family: route.family,
        nlri: route.nlri,
        ...(route.rd === undefined ? {} : { rd: route.rd }),
        ...(at === undefined ? {} : { at }),
      }}
    >
      {routeName(route.nlri)}
    </Link>
  );
}

export function Find({ q, children }: { q: string; children: ReactNode }) {
  return (
    <Link to="/search" search={{ q }}>
      {children}
    </Link>
  );
}

/** An AS number that leads to its routes, with its name beside it. */
export function AS({ n, q = `AS${n}` }: { n: number; q?: string }) {
  const name = useASName(n);
  return (
    <span className="as" title={asTitle(name)}>
      <Find q={q}>AS{n}</Find>
      {brief(name) !== "" && <span className="hint">{brief(name)}</span>}
    </span>
  );
}

function asTitle(n: ASName | undefined): string | undefined {
  if (n === undefined || n.name === "") return undefined;
  return [n.name, n.description, n.public === undefined ? "" : `public name ${n.public}`].filter(Boolean).join(", ");
}

/** One number of a path. The name appears on hover, because paths are long. */
function Step({ n }: { n: number }) {
  const title = asTitle(useASName(n));
  return (
    <span title={title}>
      <Find q={`AS${n}`}>{n}</Find>
    </span>
  );
}

/** The networks of a path by name, repeated numbers once. */
function Networks({ asns }: { asns: number[] }) {
  const once = asns.filter((n, i) => n !== asns[i - 1]);
  const label = useASLabels(once);
  const named = once.map(label);
  return named.every((x) => x.startsWith("AS")) ? null : <>{named.join(", then ")}</>;
}

export function ASPath({ route }: { route: Pick<Route, "as_path" | "as_path_asns"> }) {
  if (route.as_path === "") return <span className="quiet">Empty, from inside the AS</span>;
  return (
    <span className="path">
      {route.as_path.split(/(\d+)/).map((part, i) => (/^\d+$/.test(part) ? <Step key={i} n={Number(part)} /> : part))}
    </span>
  );
}

function Fact({ name, children, help }: { name: string; children: ReactNode; help?: ReactNode }) {
  return (
    <div className="fact">
      <dt>{name}</dt>
      <dd>
        <div className="value">{children}</div>
        {help !== undefined && <p className="hint">{help}</p>}
      </dd>
    </div>
  );
}

/** Names what a next hop belongs to, as far as the sessions tell. */
export function nextHopOwner(hop: string, peers: Peer[]): string | undefined {
  const addr = hop.replace(/^::ffff:/, "");
  const own = peers.find(
    (p) =>
      [p.router, ...p.addresses].includes(addr) || ((p.source === "bgp" || p.rib === "loc-rib") && p.bgp_id === addr),
  );
  if (own !== undefined) return `Belongs to ${own.router_name}`;
  const neighbor = peers.find((p) => p.source === "bmp" && p.address === addr);
  return neighbor === undefined ? undefined : `AS${neighbor.asn}, neighbor of ${neighbor.router_name}`;
}

/** A route target and the VRFs that use it. */
function Target({ rt }: { rt: string }) {
  const found = useQuery({
    queryKey: ["target", rt],
    queryFn: () => call(client.GET("/api/v1/route-targets", { params: { query: { q: rt, limit: 5 } } })),
  });
  const t = found.data?.items.find((x) => x.route_target === rt);
  const names = (verb: string, list: { name: string }[]) =>
    list.length === 0
      ? ""
      : `${verb} by ${list
          .slice(0, 4)
          .map((v) => v.name)
          .join(", ")}${list.length > 4 ? ` and ${list.length - 4} more` : ""}`;
  const used = [names("exported", t?.exported_by ?? []), names("imported", t?.imported_by ?? [])].filter(Boolean);
  return (
    <li>
      <Find q={`rt:${rt}`}>{rt}</Find>{" "}
      {t !== undefined && <span className="hint">{used.join(", ") || "not in the VRF catalog"}</span>}
    </li>
  );
}

/** Explains every attribute of one route, and how it reached the collector. */
export function Anatomy({ route: r }: { route: Route }) {
  const peers = useQuery(peersQuery);
  const owner = nextHopOwner(r.next_hop, peers.data?.items ?? []);
  const direct = r.source === "bgp";
  const extended = r.ext_communities.filter((c) => !c.startsWith("rt:"));
  return (
    <div className="anatomy">
      <section aria-label="Where it came from">
        <h3>Where it came from</h3>
        <ol className="origin-chain">
          {!direct && r.rib !== "loc-rib" && (
            <li>
              <strong>
                <AS n={r.peer_as} />
              </strong>{" "}
              <span className="addr">{r.peer_address}</span>
              <p className="hint">Neighbor that sent the route</p>
            </li>
          )}
          <li>
            <strong>{r.router_name}</strong> <span className="addr">{r.router}</span>
            <p className="hint">{direct ? "Chose this path and advertised it" : RIBS[r.rib].help}</p>
          </li>
          <li>
            <strong>{r.collector}</strong>
            <p className="hint">
              Collector that recorded it, over {viewName(r).replace("BGP session", "a BGP session")}
            </p>
          </li>
          <li>
            <strong>{stamp(r.changed_at)}</strong>
            <p className="hint">Last time the route changed</p>
          </li>
        </ol>
      </section>
      <section aria-label="Attributes">
        <h3>Attributes</h3>
        <dl className="facts">
          <Fact
            name="Family"
            help={r.evpn_type === undefined ? undefined : `Type ${r.evpn_type}, ${evpnType(r.evpn_type)}`}
          >
            {familyName(r.family)}
          </Fact>
          {r.rd !== undefined && (
            <Fact name="Route distinguisher" help="Keeps equal prefixes of different VRFs apart">
              <Find q={`rd:${r.rd}`}>{r.rd}</Find>
            </Fact>
          )}
          <Fact name="Next hop" help={owner}>
            <Find q={`nh:${r.next_hop}`}>{r.next_hop}</Find>
          </Fact>
          <Fact
            name="AS path"
            help={
              r.as_path_length > 0 ? (
                <>
                  Length {r.as_path_length}. <Networks asns={r.as_path_asns} />
                </>
              ) : undefined
            }
          >
            <ASPath route={r} />
          </Fact>
          {r.origin_as !== undefined && (
            <Fact name="Origin AS">
              <AS n={r.origin_as} q={`origin:${r.origin_as}`} />
            </Fact>
          )}
          <Fact name="Origin" help={ORIGINS[r.origin]}>
            {r.origin}
          </Fact>
          {r.local_pref !== undefined && (
            <Fact name="Local preference" help="Higher wins, before anything else">
              {r.local_pref}
            </Fact>
          )}
          {r.med !== undefined && (
            <Fact name="MED" help="Lower wins, between paths from the same neighbor AS">
              {r.med}
            </Fact>
          )}
          {r.communities.length > 0 && (
            <Fact name="Communities">
              <ul>
                {r.communities.map((c) => (
                  <li key={c}>
                    <Find q={`community:${c}`}>{c}</Find> <span className="hint">{communityHelp(c)}</span>
                  </li>
                ))}
              </ul>
            </Fact>
          )}
          {r.large_communities.length > 0 && (
            <Fact name="Large communities">
              <ul>
                {r.large_communities.map((c) => (
                  <li key={c}>
                    <Find q={`community:${c}`}>{c}</Find>
                  </li>
                ))}
              </ul>
            </Fact>
          )}
          {r.route_targets.length > 0 && (
            <Fact name="Route targets">
              <ul>
                {r.route_targets.map((t) => (
                  <Target key={t} rt={t} />
                ))}
              </ul>
            </Fact>
          )}
          {extended.length > 0 && <Fact name="Extended communities">{extended.join(", ")}</Fact>}
          {r.labels.length > 0 && (
            <Fact name={r.encapsulation === "vxlan" ? "VNI" : "Label"}>
              {r.labels.join(", ")}
              {r.encapsulation !== undefined && <span className="hint"> {r.encapsulation}</span>}
            </Fact>
          )}
          {optional(r).map(([name, value, help]) => (
            <Fact key={name} name={name} help={help}>
              {value}
            </Fact>
          ))}
        </dl>
      </section>
    </div>
  );
}

function optional(r: Route): [string, string, string?][] {
  const all: [string, string | number | undefined, string?][] = [
    ["MAC address", r.mac],
    ["Ethernet segment", r.esi, "Links that lead to the same multihomed device"],
    ["Ethernet tag", r.ethernet_tag],
    ["Gateway", r.gateway],
    ["MAC mobility", r.mac_mobility, "Counts how often the MAC address has moved"],
    ["Sticky MAC", r.mac_sticky === undefined ? undefined : "Yes", "The address may not move"],
    ["Router MAC", r.router_mac, "Inner destination for routed VXLAN traffic"],
    ["Multicast tunnel", r.pmsi_tunnel],
    ["Prefix SID", r.prefix_sid],
    ["Originator", r.originator_id, "Router that injected the route before reflection"],
    ["Cluster list", r.cluster_list.join(", ") || undefined, "Route reflectors passed on the way"],
    ["Aggregator", r.aggregator],
    ["Atomic aggregate", r.atomic_aggregate === undefined ? undefined : "Yes", "Part of the AS path was dropped"],
    ["AIGP", r.aigp],
    ["Path ID", r.path_id, "Tells ADD-PATH paths apart"],
    ["Other attributes", r.other_attributes.join(", ") || undefined, "Not decoded"],
  ];
  return all.flatMap(([n, v, h]) =>
    v === undefined || v === "" ? [] : [h === undefined ? [n, String(v)] : [n, String(v), h]],
  );
}
