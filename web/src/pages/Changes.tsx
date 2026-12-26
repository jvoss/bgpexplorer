import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, type Difference, type ListedRoute, query, without } from "../lib/api";
import { viewName } from "../lib/bgp";
import { clock, fromInput, plural, stamp, toInput } from "../lib/format";
import { useServerPages } from "../lib/rows";
import { Choice, Empty, Load, Status, Table } from "../ui/base";
import { Icon } from "../ui/Icon";
import { PathCell } from "../ui/PathCell";
import { RoutePanel } from "../ui/RoutePanel";
import { RouteLink } from "../ui/route";
import { TableTag } from "../ui/TableTag";
import { Between, Changed } from "../ui/WhatChanged";
import { ChangeTiles, HOURS, type Hours, MatchingTile } from "../ui/Tiles";

export function Changes() {
  const { q = "", from, to } = useSearch({ from: "/changes" });
  const navigate = useNavigate({ from: "/changes" });
  const [text, setText] = useState(q);
  const [last, setLast] = useState(q);
  const [hours, setHours] = useState<Hours>("1");
  // A link on the page can change the filter as well.
  if (last !== q) {
    setLast(q);
    setText(q);
  }
  const compare = from !== undefined;
  const filter = (e: SubmitEvent) => {
    e.preventDefault();
    void navigate({ search: (s) => query({ ...s, q: text.trim() }) });
  };
  return (
    <>
      <div className="head">
        <h1>Changes</h1>
        <Choice
          label="Mode"
          value={compare ? "compare" : "live"}
          options={[
            ["live", "Live"],
            ["compare", "Compare two times"],
          ]}
          onChange={(m) =>
            void navigate({
              search: (s) =>
                m === "live"
                  ? without(s, "from", "to")
                  : { ...s, from: new Date(Date.now() - 3_600_000).toISOString() },
            })
          }
        />
        {!compare && (
          <div className="actions">
            {q === "" && <span className="hint">Whole network</span>}
            <Link to="/analytics">Analytics</Link>
            <Choice label="Time span of the charts" value={hours} options={HOURS} onChange={setHours} />
          </div>
        )}
      </div>
      {!compare && (q === "" ? <ChangeTiles hours={hours} /> : <MatchingTile q={q} hours={hours} />)}
      <form className="toolbar" onSubmit={filter}>
        <div className="grow">
          <input
            aria-label="Only routes that match"
            type="search"
            value={text}
            onChange={(e) => setText(e.target.value)}
            placeholder="Only routes that match, such as vrf:RED within:10.0.0.0/8"
            spellCheck={false}
          />
        </div>
        <button type="submit">Filter</button>
        {q !== "" && (
          <button type="button" onClick={() => void navigate({ search: (s) => without(s, "q") })}>
            Show all
          </button>
        )}
      </form>
      {compare ? <Compare q={q} from={from} to={to} /> : <Live q={q} />}
    </>
  );
}

function Live({ q }: { q: string }) {
  const [paused, setPaused] = useState(false);
  const [events, pages] = useServerPages<ListedRoute>(
    ["events", q],
    async (before, limit) => {
      const { items } = await call(client.GET("/api/v1/events", { params: { query: query({ q, before, limit }) } }));
      return { items, next: items.length === limit ? items.at(-1)?.id : undefined };
    },
    // While paused, a page that was not looked at yet still loads.
    { enabled: (of) => !paused || of.state.data === undefined },
  );
  // The row itself, because new changes push it off the page.
  const [chosen, setChosen] = useState<ListedRoute>();
  const older = pages.back !== undefined;
  return (
    <>
      <div className="actions start">
        <button type="button" aria-pressed={paused} onClick={() => setPaused(!paused)}>
          <Icon name={paused ? "play" : "pause"} />
          {paused ? "Resume" : "Pause"}
        </button>
        <span className="hint">{older ? "Older changes" : paused ? "Paused" : "New changes appear at the top"}</span>
      </div>
      <Load of={events} rows={12}>
        {(e) =>
          e.items.length === 0 ? (
            <Empty title="No change matches yet">
              <p>This page updates by itself.</p>
            </Empty>
          ) : (
            <Table
              label="Changes"
              rows={e.items}
              pages={pages}
              id={(r) => r.id}
              cards
              selected={(r) => r.id === chosen?.id}
              onPick={setChosen}
              columns={[
                {
                  head: "Time, UTC",
                  cell: (r) => (
                    <button type="button" className="link" title={stamp(r.time)} onClick={() => setChosen(r)}>
                      {clock(r.time)}
                    </button>
                  ),
                },
                {
                  head: "Change",
                  cell: (r) =>
                    r.kind === "withdraw" ? (
                      <Status tone="critical">Withdrawn</Status>
                    ) : (
                      <Status tone="info">Announced</Status>
                    ),
                },
                { head: "Destination", cell: (r) => <RouteLink route={r} /> },
                { head: "Routing table", cell: (r) => <TableTag of={r} /> },
                { head: "Router", cell: (r) => r.router_name },
                { head: "Seen in", cell: (r) => viewName(r) },
                { head: "Next hop", cell: (r) => <span className="addr">{r.next_hop}</span> },
                { head: "AS path", cell: (r) => (r.kind === "withdraw" ? "" : <PathCell path={r.as_path} />) },
              ]}
            />
          )
        }
      </Load>
      {chosen !== undefined && (
        <RoutePanel
          row={chosen}
          at={undefined}
          change={<Changed key={chosen.id} of={chosen} />}
          onClose={() => setChosen(undefined)}
        />
      )}
    </>
  );
}

const CHANGE = {
  added: { name: "Added", tone: "good" },
  removed: { name: "Removed", tone: "critical" },
  changed: { name: "Changed", tone: "warning" },
} as const;

const changeId = (c: Difference) => `${c.peer_id}${c.family}${c.rd ?? ""}${c.nlri}${c.path_id ?? ""}`;

function Compare({ q, from, to }: { q: string; from: string; to: string | undefined }) {
  const navigate = useNavigate({ from: "/changes" });
  const diff = useQuery({
    queryKey: ["diff", q, from, to],
    queryFn: () => call(client.GET("/api/v1/diff", { params: { query: { ...query({ q, to, limit: 500 }), from } } })),
    placeholderData: keepPreviousData,
  });
  const [pick, setPick] = useState<string>();
  const chosen = diff.data?.items.find((c) => changeId(c) === pick);
  const submit = (e: SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    const read = (k: string) => {
      const v = data.get(k);
      return typeof v === "string" ? fromInput(v) : undefined;
    };
    void navigate({ search: (s) => query({ ...s, from: read("from") ?? from, to: read("to") }) });
  };
  return (
    <>
      <form className="filters" onSubmit={submit} key={`${from}${to ?? ""}`}>
        <div className="field">
          <label htmlFor="diff-from">Before, UTC</label>
          <input id="diff-from" name="from" type="datetime-local" step="1" required defaultValue={toInput(from)} />
        </div>
        <div className="field">
          <label htmlFor="diff-to">After, UTC (empty for now)</label>
          <input
            id="diff-to"
            name="to"
            type="datetime-local"
            step="1"
            defaultValue={to === undefined ? "" : toInput(to)}
          />
        </div>
        <button type="submit" className="primary">
          Compare
        </button>
      </form>
      <Load of={diff} rows={12}>
        {(d) =>
          d.items.length === 0 ? (
            <Empty title="Nothing differs between these times" />
          ) : (
            <>
              <p>
                {d.items.length >= 500
                  ? "The first 500 differences. Narrow the search to see the rest."
                  : plural(d.items.length, "difference")}
              </p>
              <Table
                label="Differences"
                rows={d.items}
                id={changeId}
                cards
                selected={(c) => c === chosen}
                onPick={(c) => setPick(changeId(c))}
                columns={[
                  {
                    head: "Change",
                    cell: (c) => (
                      <button type="button" className="link" onClick={() => setPick(changeId(c))}>
                        <Status tone={CHANGE[c.change].tone}>{CHANGE[c.change].name}</Status>
                      </button>
                    ),
                  },
                  { head: "Destination", cell: (c) => <RouteLink route={c} at={c.change === "removed" ? from : to} /> },
                  { head: "Routing table", cell: (c) => <TableTag of={c} /> },
                  { head: "Router", cell: (c) => c.router_name },
                  { head: "Next hop before", cell: (c) => <span className="addr">{c.old_next_hop}</span> },
                  { head: "Next hop after", cell: (c) => <span className="addr">{c.new_next_hop}</span> },
                  {
                    head: "AS path before",
                    cell: (c) => (c.change === "added" ? "" : <PathCell path={c.old_as_path} />),
                  },
                  {
                    head: "AS path after",
                    cell: (c) => (c.change === "removed" ? "" : <PathCell path={c.new_as_path} />),
                  },
                ]}
              />
            </>
          )
        }
      </Load>
      {chosen !== undefined && (
        <RoutePanel
          row={chosen}
          at={chosen.change === "removed" ? from : to}
          change={
            <Between
              key={changeId(chosen)}
              target={query({ family: chosen.family, nlri: chosen.nlri, rd: chosen.rd })}
              router={chosen.router_name}
              from={from}
              to={to}
            />
          }
          onClose={() => setPick(undefined)}
        />
      )}
    </>
  );
}
