import { keepPreviousData, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { Link, useLocation, useNavigate, useSearch } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { call, client, type Found as Destination, type ListedRoute, query } from "../lib/api";
import { routeName, viewName } from "../lib/bgp";
import { plural } from "../lib/format";
import { timed } from "../lib/live";
import { useAccess } from "../lib/session";
import { PHONE, useMedia } from "../lib/media";
import { type PageOf, type Pages, useServerPages } from "../lib/rows";
import { leading, routerOf } from "../lib/scope";
import { HELP } from "../lib/terms";
import { Filters } from "../ui/Filters";
import { PathCell } from "../ui/PathCell";
import { RoutePanel, WIDE } from "../ui/RoutePanel";
import { Changed, LastKnown, RouteLink } from "../ui/route";
import { Choice, type Column, ColumnMenu, Empty, Load, Table } from "../ui/base";
import { Icon } from "../ui/Icon";
import { TableTag } from "../ui/TableTag";
import { carried } from "../ui/Ways";
import { type Listed, MOST, Tray } from "../ui/Tray";

export function SearchHelp() {
  return (
    <details className="search-help">
      <summary>What can I search for?</summary>
      <dl>
        {HELP.map(([q, what]) => (
          <div key={q}>
            <dt>
              <code>{q}</code>
            </dt>
            <dd>{what}</dd>
          </div>
        ))}
      </dl>
      <p className="hint">
        Terms combine: every one of them must match. Only family: and location: can be repeated to mean any of them.
      </p>
    </details>
  );
}

export function Search() {
  const { q = "", by = "destination", at } = useSearch({ from: "/search" });
  const navigate = useNavigate({ from: "/search" });
  const { full } = useAccess();
  const paths = by === "path" && full;
  const totals = useQuery({
    queryKey: ["count", q, at],
    queryFn: () => call(client.GET("/api/v1/routes/count", { params: { query: query({ q, at }) } })),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  const found = totals.data === undefined ? undefined : plural(totals.data.destinations, "destination");
  const held = totals.data === undefined ? undefined : plural(totals.data.paths, "path");
  const [label, columns] = paths ? PATHS : DESTINATIONS;
  return (
    <>
      <div className="results">
        <div className="head">
          <h1>{q === "" ? "All routes" : (found ?? "Destinations")}</h1>
          <p>{q === "" && found !== undefined ? `${found}, ${held ?? ""}` : held}</p>
        </div>
        <div className="toolbar">
          <Filters
            q={q}
            onChange={(to) => void navigate({ search: query({ q: to, at, by: paths ? by : undefined }) })}
          />
          <div className="toolbar-end">
            {full && (
              <>
                <Link className="button" to="/changes" search={query({ q })}>
                  Watch changes
                </Link>
                <Choice
                  label="Show"
                  value={by}
                  options={[
                    ["destination", "Destinations"],
                    ["path", "Every path"],
                  ]}
                  onChange={(v) =>
                    void navigate({
                      search: (s) => query({ ...s, pick: undefined, by: v === "path" ? v : undefined }),
                    })
                  }
                />
              </>
            )}
            <ColumnMenu label={label} heads={columns().map((c) => c.head)} />
          </div>
        </div>
        {paths ? <ByPath key={q} q={q} at={at} /> : <ByDestination key={q} q={q} at={at} />}
        <SearchHelp />
      </div>
    </>
  );
}

interface ListProps {
  q: string;
  at: string | undefined;
}

/** What both lists share: what to say without any. */
function Found<T>({
  of,
  at,
  children,
}: {
  of: UseQueryResult<PageOf<T>>;
  at: string | undefined;
  children: (rows: T[]) => ReactNode;
}) {
  return (
    <Load of={of} rows={12}>
      {({ items }) =>
        items.length === 0 ? (
          <Empty title={at === undefined ? "No route matches" : "No route matched at that time"}>
            <p>Check the spelling, or take a term away.</p>
          </Empty>
        ) : (
          children(items)
        )
      }
    </Load>
  );
}

/** The list, and beside it the row that the address of the page names. Only the search compares rows. */
function List<T extends Listed>({
  label,
  rows,
  pages,
  id,
  at,
  router,
  columns,
}: {
  label: string;
  rows: T[];
  pages: Pages;
  id: (row: T) => string;
  at: string | undefined;
  router?: string | undefined;
  columns: (choose: (row: T) => void) => Column<T>[];
}) {
  const { pick } = useSearch({ strict: false });
  const navigate = useNavigate();
  const path = useLocation({ select: (l) => l.pathname });
  const here = path === "/search";
  const wide = useMedia(WIDE);
  const phone = useMedia(PHONE);
  // Rows of another moment are other rows.
  const [ticked, setTicked] = useState<{ at: string | undefined; rows: T[] }>({ at, rows: [] });
  const some = ticked.at === at ? ticked.rows : [];
  const ids = new Set(some.map(id));
  const keep = (rows: T[]) => setTicked({ at, rows });
  const drop = (gone: string) => keep(some.filter((r) => id(r) !== gone));
  const choose = (to: string | undefined) =>
    void navigate({
      to: ".",
      search: (s) => query({ ...s, pick: to }),
      // Over the page, the way back closes it.
      replace: wide || to === undefined,
      resetScroll: false,
    });
  const chosen = pick !== undefined ? rows.find((r) => id(r) === pick) : undefined;
  return (
    <>
      <Table<T>
        label={label}
        rows={rows}
        pages={pages}
        id={id}
        columns={columns((r) => choose(id(r)))}
        cards
        selected={(r) => r === chosen}
        onPick={(r) => choose(id(r))}
        tick={
          here && !phone
            ? {
                chosen: ids,
                max: MOST,
                name: (r) => `Compare ${routeName(r.nlri)}`,
                toggle: (r) => (ids.has(id(r)) ? drop(id(r)) : keep([...some, r])),
              }
            : undefined
        }
      />
      {!phone && <Tray rows={some} ids={some.map(id)} onDrop={drop} onClear={() => keep([])} />}
      {chosen !== undefined && <RoutePanel row={chosen} at={at} router={router} onClose={() => choose(undefined)} />}
    </>
  );
}

const destinationId = (d: Destination) => `${d.family}|${d.rd ?? ""}|${d.nlri}`;
const destinationColumns = (at?: string, router?: string, choose?: (d: Destination) => void): Column<Destination>[] => [
  {
    head: "Destination",
    cell: (d) => (
      <>
        <RouteLink route={d} at={at} />
        <LastKnown of={d} />
      </>
    ),
  },
  { head: "Routing table", cell: (d) => <TableTag of={d} /> },
  {
    head: "AS path",
    cell: (d) =>
      d.as_paths[0] !== undefined && (
        // Where nobody says what is in use, at least say that there are others.
        <PathCell path={d.as_paths[0]} more={d.used_paths === 0 ? d.as_path_count - 1 : 0} />
      ),
  },
  {
    head: "Routers",
    cell: (d) => (
      <button type="button" className="opens" title="Show the paths and attributes" onClick={() => choose?.(d)}>
        {router ?? carried(d.routers, d.used_paths)}
        <Icon name="right" />
      </button>
    ),
  },
  { head: "Changed", cell: (d) => <Changed at={d.changed_at} /> },
];
const DESTINATIONS = ["Destinations", destinationColumns] as const;

const pathColumns = (at?: string): Column<ListedRoute>[] => [
  {
    head: "Destination",
    cell: (r) => (
      <>
        <RouteLink route={r} at={at} />
        <LastKnown of={r} />
      </>
    ),
  },
  { head: "Routing table", cell: (r) => <TableTag of={r} /> },
  { head: "AS path", cell: (r) => <PathCell path={r.as_path} /> },
  { head: "Next hop", cell: (r) => <span className="addr">{r.next_hop}</span> },
  { head: "Router", cell: (r) => r.router_name },
  { head: "Seen in", cell: (r) => viewName(r) },
  { head: "Changed", cell: (r) => <Changed at={r.changed_at} /> },
];
const PATHS = ["Routes", pathColumns] as const;

export function ByDestination({ q, at }: ListProps) {
  const [of, pages] = useServerPages<Destination>(
    ["found", q, at],
    async (cursor, limit) => {
      const p = await call(
        client.GET("/api/v1/routes/destinations", { params: { query: query({ q, at, cursor, limit }) } }),
      );
      return { items: p.items.map(leading(q)), next: p.next_cursor };
    },
    timed(at),
  );
  return (
    <Found<Destination> of={of} at={at}>
      {(rows) => (
        <List
          label={DESTINATIONS[0]}
          rows={rows}
          pages={pages}
          id={destinationId}
          at={at}
          router={routerOf(q)}
          columns={(choose) => destinationColumns(at, routerOf(q), choose)}
        />
      )}
    </Found>
  );
}

function ByPath({ q, at }: ListProps) {
  const [of, pages] = useServerPages<ListedRoute>(
    ["routes", q, at],
    async (cursor, limit) => {
      const p = await call(client.GET("/api/v1/routes", { params: { query: query({ q, at, cursor, limit }) } }));
      return { items: p.items.map(leading(q)), next: p.next_cursor };
    },
    timed(at),
  );
  return (
    <Found<ListedRoute> of={of} at={at}>
      {(rows) => (
        <List label={PATHS[0]} rows={rows} pages={pages} id={(r) => r.id} at={at} columns={() => pathColumns(at)} />
      )}
    </Found>
  );
}
