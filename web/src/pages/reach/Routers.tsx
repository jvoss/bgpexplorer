import { useState } from "react";
import type { Fleet, Summary } from "../../lib/api";
import { useASLabels } from "../../lib/asnames";
import { exitHelp, exitName, neighbors } from "../../lib/bgp";
import { count, plural } from "../../lib/format";
import { type Group, type Grouping, SHARED } from "../../lib/groups";
import { type Column, Empty, Status, Table } from "../../ui/base";
import type { useExitColors } from "../../ui/exits";
import { fold } from "../../ui/FleetMap";
import { Icon } from "../../ui/Icon";
import { PathCell } from "../../ui/PathCell";
import { Changed, Communities } from "../../ui/route";

/** A list shows this many of what a group holds. The details and the list of routers have the rest. */
const WAYS = 3;
const MEMBERS = 10;

interface RoutersProps {
  of: Fleet;
  by: Exclude<Grouping, "map">;
  /** What the list is grouped by. Empty for single routers. */
  groups: Group[];
  /** Every path starts inside the network. */
  inside: boolean;
  /** The exit that each router uses now, where it is another one. Only for the past. */
  now: Map<string, string> | undefined;
  color: ReturnType<typeof useExitColors>;
  exit: number | undefined;
  onExit: (exit: number | undefined) => void;
  router: string | undefined;
  group: string | undefined;
  onRouter: (router: string) => void;
  onGroup: (key: string) => void;
}

type Row = { is: "group"; of: Group } | { is: "router"; of: Summary; in?: Group } | { is: "rest"; of: Group };

export function Routers(props: RoutersProps) {
  const { of, by, groups, now, color, exit, onExit, router, group, onRouter, onGroup } = props;
  const [text, setText] = useState("");
  const [odd, setOdd] = useState(false);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  // The one that somebody asked for stands first. It stays there while they look at others.
  const [asked] = useState(router);
  const as = useASLabels(neighbors(of.exits));
  const wanted = text.trim().toLowerCase();
  // The map adds up the exits that few use.
  const { at: onMap } = fold(of);
  const fits = (r: Summary) =>
    (!odd || r.trouble !== undefined || !r.up) &&
    (exit === undefined || onMap(r.exit) === exit) &&
    `${r.router} ${r.location}`.toLowerCase().includes(wanted);
  const having = of.routers.filter((r) => r.path >= 0).length;
  const fitting = of.routers.filter(fits);
  const route = (path: number) => of.paths[path]?.route;

  const toggle = (key: string) => {
    const next = new Set(open);
    if (!next.delete(key)) next.add(key);
    setOpen(next);
  };
  const rank = (r: Summary) => (r.router === asked ? 0 : r.path >= 0 ? 1 : 2);
  const holds = (g: Group) => asked !== undefined && g.routers.some((r) => r.router === asked);
  const rows: Row[] =
    by === "router"
      ? fitting.toSorted((a, b) => rank(a) - rank(b)).map((r) => ({ is: "router", of: r }))
      : groups
          .toSorted((a, b) => Number(holds(b)) - Number(holds(a)))
          .flatMap((g): Row[] => {
            const named = by === "location" && g.name.toLowerCase().includes(wanted);
            const own = g.routers.filter((r) => (named && exit === undefined && !odd) || fits(r));
            if (own.length === 0) return [];
            const unfolded = open.has(g.key) || g.routers.some((r) => r.router === router);
            // The chosen one is there, however many others are.
            const shown = own.toSorted((a, b) => Number(b.router === router) - Number(a.router === router));
            return [
              { is: "group", of: g },
              ...(unfolded && g.routers.length > 1
                ? shown.slice(0, MEMBERS).map((r): Row => ({ is: "router", of: r, in: g }))
                : []),
              ...(unfolded && own.length > MEMBERS ? [{ is: "rest", of: { ...g, routers: own } } as const] : []),
            ];
          });

  /** A router stands under each path that it uses, but its exit belongs to the first. */
  const exitIn = (g: Group | undefined, r: Summary) =>
    by === "path" && g?.ways.some((w) => w.exit === SHARED && w.routers.includes(r)) ? SHARED : r.exit;
  const place = (n: number) => {
    const e = of.exits[n];
    return n === SHARED ? (
      <span className="quiet">Shared with another path</span>
    ) : e === undefined ? (
      ""
    ) : (
      <span title={exitHelp(e, as)}>
        <span className="swatch" style={{ background: color(e) }} />
        {exitName(e, as)}
        {e.kind === "neighbor" && e.router !== undefined && <span className="hint"> at {e.router}</span>}
      </span>
    );
  };
  const path = (n: number, rs: Summary[]) => {
    const r = route(n);
    if (r === undefined) return <span className="quiet">No route</span>;
    if (!props.inside) return <PathCell path={r.as_path} />;
    const clusters = [...new Set(rs.map((x) => (x.clusters ?? []).join(", ")))].filter(Boolean);
    if (clusters.length === 0) return "";
    return (
      <span className="addr">
        Cluster {clusters[0]}
        {clusters.length > 1 && ` and ${clusters.length - 1} more`}
      </span>
    );
  };
  const ways = (g: Group, show: (w: Group["ways"][number]) => React.ReactNode, tail = false) => (
    <div className={g.ways.length > 1 ? "ways-of" : undefined}>
      {g.ways.slice(0, WAYS).map((w) => (
        <div key={`${w.path} ${w.exit}`}>{show(w)}</div>
      ))}
      {tail && g.ways.length > WAYS && <div className="hint">and {plural(g.ways.length - WAYS, "more way")}</div>}
    </div>
  );
  const hops = (rs: Summary[]) => {
    const all = [...new Set(rs.map((r) => r.next_hop ?? "").filter(Boolean))];
    return (
      <>
        {all.slice(0, 2).map((h) => (
          <div key={h} className="addr">
            {h}
          </div>
        ))}
        {all.length > 2 && <div className="hint">and {all.length - 2} more</div>}
      </>
    );
  };
  const latest = (rs: Summary[]) =>
    rs.reduce<string | undefined>(
      (a, r) => (r.path >= 0 && (a === undefined || r.changed_at > a) ? r.changed_at : a),
      undefined,
    );
  const changed: Column<Row> =
    now === undefined
      ? {
          head: "Changed",
          cell: (r) => {
            const at = r.is === "router" ? latest([r.of]) : latest(r.of.routers);
            return r.is === "rest" || at === undefined ? "" : <Changed at={at} />;
          },
        }
      : {
          head: "Now",
          cell: (r) => {
            if (r.is === "rest") return "";
            if (r.is === "router") return <Now exit={now.get(r.of.router)} />;
            const n = r.of.routers.filter((x) => now.has(x.router)).length;
            return <Now exit={n === 0 ? undefined : `${n} of ${r.of.routers.length} elsewhere`} />;
          },
        };
  const name = (g: Group) =>
    by === "location" ? (
      g.name
    ) : g.key === "none" ? (
      "No route"
    ) : g.name === "" ? (
      "Inside your AS"
    ) : (
      <PathCell path={g.name} plain />
    );
  const first: Column<Row> = {
    head: by === "location" ? "Location" : by === "path" ? "AS path" : "Router",
    // Several columns would order routers inside their groups, which nobody could follow.
    ...(by === "router" && { sort: (r: Row) => (r.is === "router" ? r.of.router : "") }),
    cell: (r) => {
      if (r.is === "router")
        return (
          <div className={r.in !== undefined ? "member-of" : undefined}>
            <button type="button" className="link" onClick={() => onRouter(r.of.router)}>
              {r.of.router}
            </button>
            {r.of.location !== "" && !(r.in !== undefined && by === "location") && (
              <div className="hint">{r.of.location}</div>
            )}
            <Trouble of={r.of} />
          </div>
        );
      if (r.is === "rest")
        return (
          <div className="member-of hint">
            and {count(r.of.routers.length - MEMBERS)} more. The details list them all.
          </div>
        );
      const g = r.of;
      const unfolded = open.has(g.key) || g.routers.some((x) => x.router === router);
      const bad = g.routers.filter((x) => x.trouble !== undefined || !x.up).length;
      return (
        <div className="group-of">
          {g.routers.length > 1 ? (
            <button
              type="button"
              className="fold"
              aria-expanded={unfolded}
              aria-label={`Routers of ${by === "path" ? g.name || "this path" : g.name}`}
              onClick={() => toggle(g.key)}
            >
              <Icon name="right" />
            </button>
          ) : (
            <span className="fold" />
          )}
          <div>
            <button type="button" className="link" onClick={() => onGroup(g.key)}>
              {name(g)}
            </button>{" "}
            {by === "path" && g.key !== "none" && <Rank of={route(g.ways[0]?.path ?? -1)} />}
            {by === "location" && g.routers.length > 1 && (
              <div className="hint">{plural(g.routers.length, "router")}</div>
            )}
            {by === "location" && g.routers.length === 1 && <div className="hint">{g.routers[0]?.router}</div>}
            {by === "location" && g.ways.length > 1 && (
              <div>
                <Status tone="info">Routers differ</Status>
              </div>
            )}
            {bad > 0 && (
              <div>
                <Status tone="warning">{plural(bad, "router")} with a problem</Status>
              </div>
            )}
          </div>
        </div>
      );
    },
  };
  const leaves: Column<Row> = {
    head: props.inside ? "Announced by" : "Leaves through",
    cell: (r) =>
      r.is === "router" ? place(exitIn(r.in, r.of)) : r.is === "group" ? ways(r.of, (w) => place(w.exit), true) : "",
  };
  const travels: Column<Row> = {
    head: props.inside ? "Learned through" : "AS path",
    cell: (r) =>
      r.is === "group" ? (
        ways(r.of, (w) => path(w.path, w.routers))
      ) : r.is === "rest" ? (
        ""
      ) : (
        <>
          {path(r.of.path, [r.of])}
          {r.of.paths > 1 && <span className="hint">Shares traffic over {r.of.paths} paths</span>}
          {(r.of.offers ?? 0) > 1 && <span className="hint">Likely one of {r.of.offers} it offers</span>}
        </>
      ),
  };
  const hop: Column<Row> = {
    head: "Next hop",
    cell: (r) => (r.is === "rest" ? "" : hops(r.is === "router" ? [r.of] : r.of.routers)),
  };
  const several = new Set(of.routers.map((r) => r.prefix ?? "").filter(Boolean)).size > 1;
  const matching: Column<Row>[] = several
    ? [
        {
          head: "Matching route",
          cell: (r) => {
            if (r.is === "rest") return "";
            const all = [...new Set((r.is === "router" ? [r.of] : r.of.routers).map((x) => x.prefix ?? ""))];
            return (
              <span className="addr">
                {all.slice(0, 2).join(", ")}
                {all.length > 2 && ` and ${all.length - 2} more`}
              </span>
            );
          },
        },
      ]
    : [];
  const pref: Column<Row> = {
    head: "Local pref",
    num: true,
    cell: (r) => (r.is === "rest" ? "" : route(r.is === "router" ? r.of.path : (r.of.ways[0]?.path ?? -1))?.local_pref),
  };
  const columns: Column<Row>[] =
    by === "path"
      ? [
          first,
          leaves,
          {
            head: "Routers",
            num: true,
            cell: (r) =>
              r.is === "group" ? (
                <>
                  {count(r.of.routers.length)}{" "}
                  <span className="hint">{Math.round((100 * r.of.routers.length) / of.routers.length)}%</span>
                </>
              ) : (
                ""
              ),
          },
          {
            head: "Communities",
            cell: (r) => {
              const known = r.is === "group" ? of.paths[r.of.ways[0]?.path ?? -1] : undefined;
              return known === undefined ? "" : <Communities of={known.route} most={3} />;
            },
          },
          ...matching,
          changed,
        ]
      : by === "location"
        ? [first, leaves, travels, hop, ...matching, changed]
        : [first, ...matching, leaves, travels, hop, pref, changed];
  const id = (r: Row) => (r.is === "router" ? `router ${r.in?.key ?? ""} ${r.of.router}` : `${r.is} ${r.of.key}`);
  return (
    <section className="has-it">
      <div className="head">
        <h2>{`${having === of.routers.length ? "" : `${having} of `}${plural(of.routers.length, "router has", "routers have")} it`}</h2>
        <p>{fitting.length === of.routers.length ? "" : `${fitting.length} of ${of.routers.length}`}</p>
        <div className="actions">
          {exit !== undefined && (
            <button type="button" onClick={() => onExit(undefined)}>
              Show all exits
            </button>
          )}
          <label className="check">
            <input type="checkbox" checked={odd} onChange={(e) => setOdd(e.target.checked)} />
            Only problems
          </label>
          <input
            type="search"
            aria-label="Find a router"
            placeholder="Find a router or location"
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && fitting[0] !== undefined) onRouter(fitting[0].router);
            }}
          />
        </div>
      </div>
      {rows.length === 0 ? (
        <Empty title={odd ? "No router has a problem" : "No router has that name"} />
      ) : (
        <Table<Row>
          key={`${by} ${wanted}`}
          label={{ location: "Locations", path: "Paths", router: "Routers" }[by]}
          rows={rows}
          id={id}
          selected={(r) => (r.is === "router" ? r.of.router === router : r.is === "group" && r.of.key === group)}
          onPick={(r) => (r.is === "router" ? onRouter(r.of.router) : r.is === "group" && onGroup(r.of.key))}
          cards
          columns={columns}
        />
      )}
    </section>
  );
}

/** What decides between paths, besides their length. */
const Rank = ({ of: r }: { of: Fleet["paths"][number]["route"] | undefined }) => (
  <div className="hint">
    {[r?.local_pref !== undefined && `Local pref ${r.local_pref}`, r?.med !== undefined && `MED ${r.med}`]
      .filter(Boolean)
      .join(", ")}
  </div>
);

const Trouble = ({ of: r }: { of: Summary }) =>
  r.trouble !== undefined ? (
    <Status tone="warning">{r.trouble}</Status>
  ) : (
    !r.up && <Status tone="serious">Session down</Status>
  );

/** Where a router sends the traffic today, seen from a page that shows the past. */
const Now = ({ exit }: { exit: string | undefined }) =>
  exit === undefined ? (
    <span className="quiet">Same</span>
  ) : (
    <span className="recent">
      <Icon name="changes" />
      <span>{exit}</span>
    </span>
  );
