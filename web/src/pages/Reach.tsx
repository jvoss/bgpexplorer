import { hashKey, keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useCallback, useState } from "react";
import { call, client, type Fleet, type Moment, query, type Summary, without } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { kindsQuery } from "../lib/queries";
import { exitHelp, exitName, familyName, RPKI, routeName, byEgress, neighbors } from "../lib/bgp";
import { ago, count, plural, stamp } from "../lib/format";
import { timed } from "../lib/live";
import { useTellMoments } from "../lib/moments";
import { useAccess } from "../lib/session";
import { Choice, Copy, Empty, Load, Status, Table } from "../ui/base";
import { useExitColors } from "../ui/exits";
import { FleetMap } from "../ui/FleetMap";
import { type Destination, Inspector } from "../ui/Inspector";
import { AS, Community, Find, RouteLink, ASPath } from "../ui/route";
import { Compare } from "../ui/Compare";
import { InNetBox } from "../ui/NetBox";
import { Outside } from "../ui/Outside";
import { Trace } from "../ui/Trace";
import { Strands } from "../ui/Strands";
import { type Span, Timeline } from "../ui/Timeline";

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
  const table = vrf !== undefined ? `in VRF ${vrf}` : family !== undefined ? familyName(family) : "in the global table";
  return (
    <>
      <div className="head">
        <h1 className="addr destination">{address ?? routeName(nlri ?? "")}</h1>
        <p>
          {table}
          {rd !== undefined && `, distinguisher ${rd}`}
          {location !== undefined && `, from ${location}`}
        </p>
      </div>
      {(address === undefined || access.global || vrf !== undefined) && (
        <Load of={reach}>
          {(f, stale) => <Answer key={address ?? nlri} of={f} target={target} router={router} at={at} stale={stale} />}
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
  router,
  at,
  stale,
}: {
  of: Fleet;
  target: Destination;
  router: string | undefined;
  at: string | undefined;
  stale: boolean;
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
  return (
    <>
      <InWords of={of} target={target} router={router} at={at} stale={stale} />
      <Matched of={of} asked={target.address} />
      {history && <History route={origin} at={at} />}
      {routed && (
        <div className="split">
          <div>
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
            {of.routers.length <= FEW ? <Strands {...map} /> : <FleetMap {...map} exit={exit} onExit={setExit} />}
          </div>
          {shown !== undefined && <Inspector target={target} router={shown.router} at={at} />}
        </div>
      )}
      {routed && shown !== undefined && of.routers.length > 1 && (
        <Compare
          key={shown.router}
          target={target}
          router={shown.router}
          others={of.routers.map((r) => r.router)}
          at={at}
        />
      )}
      {routed && shown !== undefined && <Trace target={target} router={shown.router} at={at} onSelect={select} />}
      {!routed && at !== undefined && <p>Move the timeline to a moment when it was reachable.</p>}
      {routed && <Routers of={shownAs} color={color} exit={exit} selected={shown?.router} onSelect={select} />}
      {routed && origin !== undefined && <Paths of={shownAs} color={color} at={at} />}
    </>
  );
}

/** The whole answer in words, for people who do not read routes every day, and for their tickets. */
function InWords({
  of,
  target,
  router,
  at,
  stale,
}: {
  of: Fleet;
  target: Destination;
  router: string | undefined;
  at: string | undefined;
  stale: boolean;
}) {
  const { headline, points } = of.answer;
  const text = () => {
    // The link shows this moment, also when somebody opens it next week.
    const then = at ?? new Date().toISOString();
    const link = new URL(`/reach?${new URLSearchParams(query({ ...target, router, at: then }))}`, location.href);
    const where = target.vrf === undefined ? "" : ` in VRF ${target.vrf}`;
    return [
      `${target.address ?? target.nlri ?? ""}${where}, ${stamp(then)}`,
      headline,
      ...points.map((p) => `- ${p.text}`),
      link.href,
    ].join("\n");
  };
  return (
    <section className="answer" aria-label="In words">
      <p className="verdict">{headline}</p>
      {points.length > 0 && (
        <ul>
          {points.map((p) => (
            <li key={p.text}>
              <Status tone={p.tone}>{p.text}</Status>
            </li>
          ))}
        </ul>
      )}
      {!stale && <Copy text={text}>Copy for a ticket</Copy>}
    </section>
  );
}

/** Which prefixes the routers matched, when that is not simply the one asked for. */
export function Matched({ of, asked }: { of: Fleet; asked: string | undefined }) {
  const groups = [...Map.groupBy(of.routers, (r) => r.prefix ?? "")]
    .filter(([p]) => p !== "")
    .toSorted((a, b) => b[1].length - a[1].length);
  const [first] = groups;
  if (asked === undefined || first === undefined || (groups.length === 1 && first[0] === asked)) return null;
  if (groups.length === 1) {
    const last = first[0].endsWith("/0");
    return (
      <p>
        {last ? (
          <Status tone="info">
            Nothing more specific is known than the default route <span className="addr">{first[0]}</span>
          </Status>
        ) : (
          <>
            Matched by <span className="addr">{first[0]}</span>
          </>
        )}
      </p>
    );
  }
  return (
    <p>
      <Status tone="warning">
        Routers match different prefixes:{" "}
        {groups
          .slice(0, 4)
          .map(([p, rs]) => `${p} on ${count(rs.length)}`)
          .join(", ")}
        {groups.length > 4 && ` and ${count(groups.length - 4)} more`}
      </Status>
    </p>
  );
}

interface RoutersProps {
  of: Fleet;
  color: ReturnType<typeof useExitColors>;
  exit: number | undefined;
  selected: string | undefined;
  onSelect: (router: string) => void;
}

function Routers({ of, color, exit, selected, onSelect }: RoutersProps) {
  const [text, setText] = useState("");
  const [odd, setOdd] = useState(false);
  const rows = of.routers.filter(
    (r) =>
      (!odd || r.trouble !== undefined) &&
      (exit === undefined || r.exit === exit) &&
      `${r.router} ${r.location}`.toLowerCase().includes(text.trim().toLowerCase()),
  );
  const as = useASLabels(neighbors(of.exits));
  const place = (r: Summary) => {
    const e = of.exits[r.exit];
    return e === undefined ? (
      ""
    ) : (
      <span title={exitHelp(e, as)}>
        <span className="swatch" style={{ background: color(e) }} />
        {exitName(e, as)}
      </span>
    );
  };
  return (
    <section>
      <div className="head">
        <h2>Routers</h2>
        <p>{rows.length === of.routers.length ? "" : `${rows.length} of ${of.routers.length}`}</p>
        <div className="actions">
          <label className="check">
            <input type="checkbox" checked={odd} onChange={(e) => setOdd(e.target.checked)} />
            Only problems
          </label>
          <input
            type="search"
            aria-label="Filter routers"
            placeholder="Router or location"
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
        </div>
      </div>
      {rows.length === 0 ? (
        <Empty title={odd ? "No router has a problem" : "No router has that name"} />
      ) : (
        <Table<Summary>
          label="Routers"
          rows={rows}
          id={(r) => r.router}
          selected={(r) => r.router === selected}
          columns={[
            {
              head: "Router",
              cell: (r) => (
                <button type="button" className="link" onClick={() => onSelect(r.router)}>
                  {r.router}
                </button>
              ),
            },
            { head: "Location", sort: (r) => r.location, cell: (r) => r.location },
            { head: "Leaves through", cell: place },
            { head: "By way of", cell: (r) => r.via.join(", ") },
            { head: "Matching route", cell: (r) => r.prefix },
            {
              head: "Note",
              wide: true,
              cell: (r) =>
                r.trouble !== undefined ? (
                  <Status tone="warning">{r.trouble}</Status>
                ) : r.up ? (
                  ""
                ) : (
                  <Status tone="serious">Session down</Status>
                ),
            },
            { head: "Changed", cell: (r) => (r.path < 0 ? "" : ago(r.changed_at)) },
          ]}
        />
      )}
    </section>
  );
}

function Paths({ of, color, at }: { of: Fleet; color: RoutersProps["color"]; at: string | undefined }) {
  const as = useASLabels(neighbors(of.exits));
  const { full } = useAccess();
  const kinds = useQuery({ ...kindsQuery, enabled: full });
  const rpki = kinds.data?.items.find((k) => k.kind === "rpki-invalid")?.enabled !== false;
  const route = of.paths[0]?.route;
  const key = { family: route?.family ?? "", nlri: route?.nlri ?? "", rd: route?.rd, at };
  const detail = useQuery({
    enabled: full,
    queryKey: ["detail", key],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/detail", {
          params: { query: { ...query(key), family: key.family, nlri: key.nlri } },
        }),
      ),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  return (
    <section>
      <div className="head">
        <h2>Paths in use</h2>
        <p>{plural(of.paths.length, "different path")}</p>
      </div>
      {(detail.data?.origins ?? []).map((o) => {
        const state = RPKI[o.state] ?? { name: o.state, tone: "neutral" as const };
        return (
          <p key={o.asn}>
            Originated by <AS n={o.asn} q={`origin:${o.asn}`} />{" "}
            {rpki && o.state !== "unknown" && <Status tone={state.tone}>{state.name}</Status>}
            {(rpki ? o.roas : []).map((r) => (
              <span key={`${r.prefix}-${r.asn}-${r.max_length}`} className="hint">
                {" "}
                AS{r.asn} may announce {r.prefix} up to /{r.max_length}
              </span>
            ))}
          </p>
        );
      })}
      <Table
        label="Paths in use"
        rows={of.paths}
        id={(p) => p.route.id}
        columns={[
          { head: "Routers", num: true, cell: (p) => p.routers },
          {
            head: "Leaves through",
            cell: (p) =>
              p.exits.map((i) => {
                const e = of.exits[i];
                return e === undefined ? null : (
                  <span key={i} className="exit-tag">
                    <span className="swatch" style={{ background: color(e) }} />
                    {exitName(e, as)}
                  </span>
                );
              }),
          },
          { head: "Destination", cell: (p) => routeName(p.route.nlri) },
          { head: "AS path", wide: true, cell: (p) => <ASPath route={p.route} /> },
          {
            head: "Reflected by",
            cell: (p) =>
              p.route.cluster_list.length === 0 ? "" : <span className="addr">{p.route.cluster_list.join(" ")}</span>,
          },
          { head: "Local pref", num: true, cell: (p) => p.route.local_pref ?? "" },
          { head: "MED", num: true, cell: (p) => p.route.med ?? "" },
          {
            head: "Communities",
            wide: true,
            cell: (p) => (
              <ul className="plain">
                {[...p.route.communities, ...p.route.large_communities].map((c) => (
                  <li key={c}>
                    <Community of={c} />
                  </li>
                ))}
              </ul>
            ),
          },
        ]}
      />
    </section>
  );
}

function History({ route, at }: { route: Fleet["paths"][number]["route"] | undefined; at: string | undefined }) {
  const navigate = useNavigate({ from: "/reach" });
  const [span, setSpan] = useState<Span>("3600000");
  // The past of a route that is gone right now is still worth moving through.
  const [last, setLast] = useState(route);
  if (route !== undefined && (last?.nlri !== route.nlri || last.rd !== route.rd || last.family !== route.family)) {
    setLast(route);
  }
  const key = last === undefined ? undefined : { family: last.family, nlri: last.nlri, rd: last.rd };
  const history = useQuery({
    queryKey: ["history", key, span],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/history", {
          params: {
            query: { ...query({ ...key, marks: 180 }), from: new Date(Date.now() - Number(span)).toISOString() },
          },
        }),
      ),
    enabled: key !== undefined,
    placeholderData: keepPreviousData,
  });
  const go = useCallback(
    (t: string | undefined) =>
      void navigate({
        search: (s) => (t === undefined ? without(s, "at") : { ...s, at: t }),
        replace: true,
        resetScroll: false,
      }),
    [navigate],
  );
  useTellMoments(history.data?.moments);
  if (key === undefined) return null;
  const moments = history.data?.moments ?? [];
  return (
    <section aria-label="History">
      <Timeline marks={history.data?.marks ?? []} span={span} onSpan={setSpan} at={at} onChange={go} />
      {moments.length > 0 && (
        <details>
          <summary>List the changes</summary>
          <Changes of={moments} go={go} />
        </details>
      )}
    </section>
  );
}

function Changes({ of, go }: { of: Moment[]; go: (t: string) => void }) {
  return (
    <Table<Moment>
      label="Changes"
      rows={of}
      id={(m) => `${m.time}${m.kind}${m.as_path}${m.next_hops.join()}`}
      columns={[
        {
          head: "Time",
          cell: (m) => (
            <button type="button" className="link" onClick={() => go(m.time)}>
              {stamp(m.time)}
            </button>
          ),
        },
        {
          head: "Change",
          cell: (m) =>
            m.kind === "withdraw" ? <Status tone="serious">Withdrawn</Status> : <Status tone="info">Announced</Status>,
        },
        { head: "Routers", cell: (m) => named(m) },
        { head: "AS path", wide: true, cell: (m) => m.as_path },
        { head: "Next hop", wide: true, cell: (m) => m.next_hops.join(", ") },
      ]}
    />
  );
}

const named = (m: Moment): string => {
  const rest = m.routers - m.router_names.length;
  return (
    m.router_names.slice(0, 3).join(", ") +
    (m.router_names.length > 3 || rest > 0 ? ` and ${m.routers - Math.min(3, m.router_names.length)} more` : "")
  );
};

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
          { head: "Distinguisher", cell: (d) => d.rd },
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
