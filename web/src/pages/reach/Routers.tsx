import { useState } from "react";
import type { Fleet, Summary } from "../../lib/api";
import { useASLabels } from "../../lib/asnames";
import { exitHelp, exitName, neighbors } from "../../lib/bgp";
import { plural } from "../../lib/format";
import { Empty, Status, Table } from "../../ui/base";
import type { useExitColors } from "../../ui/exits";
import { Icon } from "../../ui/Icon";
import { PathCell } from "../../ui/PathCell";
import { Changed } from "../../ui/route";

interface RoutersProps {
  /** The exit that each router uses now, where it is another one. Only for the past. */
  now: Map<string, string> | undefined;
  of: Fleet;
  color: ReturnType<typeof useExitColors>;
  exit: number | undefined;
  onExit: (exit: number | undefined) => void;
  selected: string | undefined;
  onSelect: (router: string) => void;
}

export function Routers({ of, now, color, exit, onExit, selected, onSelect }: RoutersProps) {
  const [text, setText] = useState("");
  const [odd, setOdd] = useState(false);
  // The one that somebody asked for stands first. It stays there while they look at others.
  const [asked] = useState(selected);
  const rank = (r: Summary) => (r.router === asked ? 0 : r.path >= 0 ? 1 : 2);
  const having = of.routers.filter((r) => r.path >= 0).length;
  const route = (r: Summary) => of.paths[r.path]?.route;
  const list = of.routers.filter(
    (r) =>
      (!odd || r.trouble !== undefined) &&
      (exit === undefined || r.exit === exit) &&
      `${r.router} ${r.location}`.toLowerCase().includes(text.trim().toLowerCase()),
  );
  const rows = list.toSorted((a, b) => rank(a) - rank(b));
  const several = new Set(of.routers.map((r) => r.prefix ?? "").filter(Boolean)).size > 1;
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
    <section className="has-it">
      <div className="head">
        <h2>{`${having === of.routers.length ? "" : `${having} of `}${plural(of.routers.length, "router has", "routers have")} it`}</h2>
        <p>{rows.length === of.routers.length ? "" : `${rows.length} of ${of.routers.length}`}</p>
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
              if (e.key === "Enter" && rows[0] !== undefined) onSelect(rows[0].router);
            }}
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
          onPick={(r) => onSelect(r.router)}
          cards
          columns={[
            {
              head: "Router",
              sort: (r) => r.router,
              cell: (r) => (
                <>
                  <button type="button" className="link" onClick={() => onSelect(r.router)}>
                    {r.router}
                  </button>
                  {r.location !== "" && <div className="hint">{r.location}</div>}
                </>
              ),
            },
            ...(several
              ? [{ head: "Matching route", cell: (r: Summary) => <span className="addr">{r.prefix}</span> }]
              : []),
            {
              head: "AS path",
              sort: (r) => route(r)?.as_path ?? "",
              cell: (r) => {
                const has = route(r);
                if (has === undefined) return <span className="quiet">No route</span>;
                return (
                  <>
                    <PathCell path={has.as_path} />
                    {r.paths > 1 && <span className="hint">Shares traffic over {r.paths} paths</span>}
                    {(r.offers ?? 0) > 1 && <span className="hint">Likely one of {r.offers} it offers</span>}
                  </>
                );
              },
            },
            {
              head: "Next hop",
              sort: (r) => r.next_hop ?? "",
              cell: (r) => <span className="addr">{r.next_hop}</span>,
            },
            {
              head: "Local pref",
              num: true,
              sort: (r) => route(r)?.local_pref ?? -1,
              cell: (r) => route(r)?.local_pref,
            },
            { head: "Leaves through", cell: place },
            now === undefined
              ? { head: "Changed", cell: (r) => (r.path < 0 ? "" : <Changed at={r.changed_at} />) }
              : { head: "Now", cell: (r) => <Now exit={now.get(r.router)} /> },
            ...(of.routers.some((r) => r.trouble !== undefined || !r.up)
              ? [
                  {
                    head: "Note",
                    wide: true,
                    cell: (r: Summary) =>
                      r.trouble !== undefined ? (
                        <Status tone="warning">{r.trouble}</Status>
                      ) : r.up ? (
                        ""
                      ) : (
                        <Status tone="serious">Session down</Status>
                      ),
                  },
                ]
              : []),
          ]}
        />
      )}
    </section>
  );
}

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
