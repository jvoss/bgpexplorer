import { useState } from "react";
import type { Fleet, Summary } from "../../lib/api";
import { useASLabels } from "../../lib/asnames";
import { exitHelp, exitName, neighbors } from "../../lib/bgp";
import { Empty, Status, Table } from "../../ui/base";
import type { useExitColors } from "../../ui/exits";
import { Icon } from "../../ui/Icon";
import { Changed } from "../../ui/route";

interface RoutersProps {
  /** The exit that each router uses now, where it is another one. Only for the past. */
  now: Map<string, string> | undefined;
  of: Fleet;
  color: ReturnType<typeof useExitColors>;
  exit: number | undefined;
  selected: string | undefined;
  onSelect: (router: string) => void;
}

export function Routers({ of, now, color, exit, selected, onSelect }: RoutersProps) {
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
