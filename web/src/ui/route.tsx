import { Link } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { type ASName, call, client, type Route } from "../lib/api";
import { brief, useASLabels, useASName } from "../lib/asnames";
import { evpnType, familyName, ORIGINS, RIBS, routeName, viewName } from "../lib/bgp";
import { useCommunity } from "../lib/communities";
import { ago, isRecent, plural, since, stamp } from "../lib/format";
import { useOwners } from "../lib/owners";
import { term } from "../lib/scope";
import { useAccess } from "../lib/session";
import { Status, Table } from "./base";
import { Icon } from "./Icon";
import { Addr, Owner } from "./NetBox";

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

/** For a route of a session that is down. */
export function LastKnown({ of }: { of: { last_known_since?: string } }) {
  const at = of.last_known_since;
  if (at === undefined) return null;
  return (
    <div className="hint">
      <Status tone="warning" title={stamp(at)}>
        Last known, session down since {since(at)}
      </Status>
    </div>
  );
}

export function Find({ q, children }: { q: string; children: ReactNode }) {
  const { search } = useAccess();
  if (!search) return <>{children}</>;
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

/** A community that leads to its routes, with its meaning beside it. */
export function Community({ of }: { of: string }) {
  const text = useCommunity(of);
  return (
    <>
      <Find q={`community:${of}`}>{of}</Find> {text !== "" && <span className="hint">{text}</span>}
    </>
  );
}

/** What the communities of a route say, those with a known meaning first. The rest is one click away. */
export function Communities({ of: r, most = 4 }: { of: Route; most?: number }) {
  const [all, setAll] = useState(false);
  const known = (c: string) => Number((r.community_meanings?.[c] ?? "") === "");
  const list = [...r.communities, ...r.large_communities].toSorted((a, b) => known(a) - known(b));
  const rest = list.length - most;
  if (list.length === 0) return null;
  return (
    <ul className="bare meanings">
      {(all || rest === 1 ? list : list.slice(0, most)).map((c) => (
        <li key={c}>
          <Meaning of={c} />
        </li>
      ))}
      {!all && rest > 1 && (
        <li>
          <button type="button" className="link" onClick={() => setAll(true)}>
            {rest} more
          </button>
        </li>
      )}
    </ul>
  );
}

/** The meaning before the number, for places where people skim. */
function Meaning({ of }: { of: string }) {
  const text = useCommunity(of);
  if (text === "")
    return (
      <span className="addr">
        <Find q={`community:${of}`}>{of}</Find>
      </span>
    );
  return (
    <>
      {text}{" "}
      <span className="hint addr">
        <Find q={`community:${of}`}>{of}</Find>
      </span>
    </>
  );
}

function asTitle(n: ASName | undefined): string | undefined {
  if (n === undefined || n.name === "") return undefined;
  return [n.name, n.description, n.public === undefined ? "" : `public name ${n.public}`].filter(Boolean).join(", ");
}

/** One number of a path. The name appears on hover, because paths are long. */
export function Step({ n }: { n: number }) {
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

/** How long a path is, and how much of that is only repetition. */
function lengthOf(r: Route): string {
  const networks = r.as_path_asns.filter((n, i) => n !== r.as_path_asns[i - 1]).length;
  const repeats = r.as_path_asns.length - networks;
  return repeats === 0
    ? `Length ${r.as_path_length}`
    : `Length ${r.as_path_length}: ${plural(networks, "network")}, and ${plural(repeats, "repeat")} to look farther away`;
}

export function ASPath({ route }: { route: Pick<Route, "as_path" | "as_path_asns"> }) {
  if (route.as_path === "") return <span className="quiet">Empty, from inside the AS</span>;
  return (
    <span className="path">
      {route.as_path.split(/(\d+)/).map((part, i) => (/^\d+$/.test(part) ? <Step key={i} n={Number(part)} /> : part))}
    </span>
  );
}

/** When a route changed. What moved in the last minutes stands out, with a sign and not only in color. */
export function Changed({ at }: { at: string }) {
  if (!isRecent(at))
    return (
      <span className="when" title={stamp(at)}>
        {ago(at)}
      </span>
    );
  return (
    <span className="recent when" title={stamp(at)}>
      <Icon name="changes" />
      <span>{ago(at)}</span>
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

/** A route target and the VRFs that use it. */
function Target({ rt }: { rt: string }) {
  const { full } = useAccess();
  const found = useQuery({
    enabled: full,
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
export function Anatomy({ route: r, whole = false }: { route: Route; whole?: boolean }) {
  const owner = useOwners([r.next_hop])(r.next_hop);
  const direct = r.source === "bgp";
  const extended = r.ext_communities.filter((c) => !c.startsWith("rt:"));
  const communities = [...r.communities, ...r.large_communities];
  const more = [
    <Fact
      key="family"
      name="Family"
      help={r.evpn_type === undefined ? undefined : `Type ${r.evpn_type}, ${evpnType(r.evpn_type)}`}
    >
      {familyName(r.family)}
    </Fact>,
    r.rd !== undefined && (
      <Fact key="rd" name="Route distinguisher" help="Keeps equal prefixes of different VRFs apart">
        <Find q={`rd:${r.rd}`}>{r.rd}</Find>
      </Fact>
    ),
    r.origin_as !== undefined && (
      <Fact key="origin-as" name="Origin AS">
        <AS n={r.origin_as} q={`origin:${r.origin_as}`} />
      </Fact>
    ),
    r.route_targets.length > 0 && (
      <Fact key="targets" name="Route targets">
        <ul>
          {r.route_targets.map((t) => (
            <Target key={t} rt={t} />
          ))}
        </ul>
      </Fact>
    ),
    extended.length > 0 && (
      <Fact key="extended" name="Extended communities">
        {extended.join(", ")}
      </Fact>
    ),
    r.labels.length > 0 && (
      <Fact key="labels" name={r.encapsulation === "vxlan" ? "VNI" : "Label"}>
        {r.labels.join(", ")}
        {r.encapsulation !== undefined && <span className="hint"> {r.encapsulation}</span>}
      </Fact>
    ),
    ...optional(r).map(({ name, value, help }) => (
      <Fact key={name} name={name} help={help}>
        {value}
      </Fact>
    )),
  ].filter((x) => x !== false);
  return (
    <div className="anatomy">
      <section aria-label="Attributes">
        <h3>Attributes</h3>
        <dl className="facts">
          <Fact name="Next hop" help={owner}>
            <Find q={`nh:${r.next_hop}`}>{r.next_hop}</Find> <Owner ip={r.next_hop} />
          </Fact>
          <Fact
            name="AS path"
            help={
              r.as_path_length > 0 ? (
                <>
                  {lengthOf(r)}. <Networks asns={r.as_path_asns} />
                </>
              ) : undefined
            }
          >
            <ASPath route={r} />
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
          <Fact name="Origin" help={ORIGINS[r.origin]}>
            {r.origin}
          </Fact>
          {communities.length > 0 && (
            <Fact name="Communities">
              <ul>
                {communities.map((c) => (
                  <li key={c}>
                    <Community of={c} />
                  </li>
                ))}
              </ul>
            </Fact>
          )}
        </dl>
        <details className="more" open={whole}>
          <summary>{whole ? "More attributes" : `Show ${plural(more.length, "more attribute")}`}</summary>
          <dl className="facts">{more}</dl>
        </details>
      </section>
      <section aria-label="Where it came from">
        <h3>Where it came from</h3>
        <ol className="origin-chain">
          {!direct && r.rib !== "loc-rib" && (
            <li>
              <strong>
                <AS n={r.peer_as} />
              </strong>{" "}
              <Addr ip={r.peer_address} />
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
      <Others list={r.other_attributes} />
    </div>
  );
}

interface More {
  name: string;
  value: ReactNode;
  help?: string;
}

function optional(r: Route): More[] {
  /** Links to the routes with the same value. */
  const same = (key: string, value: string | number | undefined, show = String(value)) =>
    value === undefined || value === "" ? undefined : <Find q={term(key, String(value))}>{show}</Find>;
  const all: { name: string; value: ReactNode; help?: string }[] = [
    { name: "MAC address", value: same("mac", r.mac) },
    { name: "Ethernet segment", value: same("esi", r.esi), help: "Links that lead to the same multihomed device" },
    { name: "Ethernet tag", value: r.ethernet_tag },
    { name: "Gateway", value: same("gw", r.gateway) },
    {
      name: "MAC mobility",
      value: same("mobility", r.mac_mobility),
      help: "Counts how often the MAC address has moved",
    },
    {
      name: "Sticky MAC",
      value: r.mac_sticky === undefined ? undefined : "Yes",
      help: "The address may not move",
    },
    { name: "Router MAC", value: same("rmac", r.router_mac), help: "Inner destination for routed VXLAN traffic" },
    { name: "Multicast tunnel", value: r.pmsi_tunnel },
    { name: "Prefix SID", value: r.prefix_sid === undefined ? undefined : <Decoded text={r.prefix_sid} /> },
    {
      name: "Originator",
      value: same("originator", r.originator_id),
      help: "Router that injected the route before reflection",
    },
    {
      name: "Cluster list",
      value: r.cluster_list.join(", "),
      help: "Route reflectors passed on the way",
    },
    {
      name: "Aggregator",
      value: same("aggregator", r.aggregator?.split(" ")[0], r.aggregator),
      help: "AS and router that combined several routes into this one",
    },
    {
      name: "Atomic aggregate",
      value: r.atomic_aggregate === undefined ? undefined : <Find q="attr:atomic">Yes</Find>,
      help: "Part of the AS path was dropped",
    },
    { name: "AIGP", value: same("aigp", r.aigp), help: "Metric added up across several networks" },
    { name: "Path ID", value: r.path_id, help: "Tells ADD-PATH paths apart" },
  ];
  return all.filter((m) => m.value !== undefined && m.value !== "");
}

/** Shows what a decoder wrote as JSON as a plain list, and any other text as it is. */
function Decoded({ text }: { text: string }) {
  let value: unknown = text;
  try {
    value = JSON.parse(text);
  } catch {
    // Plain words.
  }
  return <Tree of={value} />;
}

function Tree({ of }: { of: unknown }): ReactNode {
  if (Array.isArray(of))
    return of.map((v: unknown, i) => (
      <div key={i}>
        <Tree of={v} />
      </div>
    ));
  if (typeof of === "object" && of !== null)
    return (
      <ul className="tree">
        {Object.entries(of as Record<string, unknown>).map(([k, v]) => (
          <li key={k}>
            <span className="hint">{k.replaceAll("_", " ")}</span> <Tree of={v} />
          </li>
        ))}
      </ul>
    );
  return typeof of === "string" ? of : JSON.stringify(of);
}

/** Attributes without a field of their own: explained when possible, and always as they came. */
function Others({ list }: { list: Route["other_attributes"] }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>Other attributes</h2>
      <Table
        label="Other attributes"
        rows={list}
        id={(o) => `${o.type} ${o.raw}`}
        columns={[
          { head: "Type", cell: (o) => <Find q={`attr:${o.type}`}>{o.type}</Find> },
          { head: "Name", cell: (o) => o.name ?? <span className="quiet">Not known</span> },
          {
            head: "Meaning",
            wide: true,
            cell: (o) =>
              o.value === undefined ? <span className="quiet">Not decoded</span> : <Decoded text={o.value} />,
          },
          { head: "Flags", cell: (o) => o.flags.join(", ") },
          {
            head: "Raw value",
            wide: true,
            cell: (o) => (
              <span className="addr raw">
                {o.raw === "" ? "Empty" : (o.raw.match(/.{1,2}/g) ?? []).join(" ")}
                {o.raw !== "" && <span className="hint"> {o.raw.length / 2} bytes</span>}
              </span>
            ),
          },
        ]}
      />
    </section>
  );
}
