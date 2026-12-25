import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, query, without } from "../lib/api";
import { FAMILIES, familyName, viewName } from "../lib/bgp";
import { clock, fromInput, plural, stamp, toInput } from "../lib/format";
import { Choice, Empty, Load, SelectField, Status, Table } from "../ui/base";
import { ASPath, RouteLink } from "../ui/route";

export function Changes() {
  const { q = "", family = "", from, to } = useSearch({ from: "/changes" });
  const navigate = useNavigate({ from: "/changes" });
  const [text, setText] = useState(q);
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
      </div>
      <form className="filters" onSubmit={filter}>
        <div className="field grow">
          <label htmlFor="changes-q">Only routes that match</label>
          <input
            id="changes-q"
            type="search"
            value={text}
            onChange={(e) => setText(e.target.value)}
            placeholder="within:10.0.0.0/8, AS65000, router:pe1"
            spellCheck={false}
          />
        </div>
        <SelectField
          label="Family"
          value={family}
          options={[["", "All families"], ...Object.entries(FAMILIES)]}
          onChange={(v) => void navigate({ search: (s) => query({ ...s, family: v }) })}
        />
        <button type="submit">Filter</button>
      </form>
      {compare ? <Compare q={q} family={family} from={from} to={to} /> : <Live q={q} family={family} />}
    </>
  );
}

function Live({ q, family }: { q: string; family: string }) {
  const [paused, setPaused] = useState(false);
  const events = useQuery({
    queryKey: ["events", q, family],
    queryFn: () => call(client.GET("/api/v1/events", { params: { query: query({ q, family, limit: 200 }) } })),
    refetchInterval: paused ? false : 2_000,
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <div className="actions start">
        <button type="button" aria-pressed={paused} onClick={() => setPaused(!paused)}>
          {paused ? "Resume" : "Pause"}
        </button>
        <span className="hint">{paused ? "Paused" : "New changes appear at the top"}</span>
      </div>
      <Load of={events}>
        {(e) =>
          e.items.length === 0 ? (
            <Empty title="No change matches yet">
              <p>This page updates by itself.</p>
            </Empty>
          ) : (
            <Table
              label="Changes"
              rows={e.items}
              id={(r) => r.id}
              columns={[
                { head: "Time, UTC", cell: (r) => <span title={stamp(r.time)}>{clock(r.time)}</span> },
                {
                  head: "Change",
                  cell: (r) =>
                    r.kind === "withdraw" ? (
                      <Status tone="serious">Withdrawn</Status>
                    ) : (
                      <Status tone="info">Announced</Status>
                    ),
                },
                { head: "Destination", cell: (r) => <RouteLink route={r} /> },
                { head: "Family", cell: (r) => familyName(r.family) },
                { head: "Router", cell: (r) => r.router_name },
                { head: "Seen in", cell: (r) => viewName(r) },
                { head: "Next hop", cell: (r) => <span className="addr">{r.next_hop}</span> },
                { head: "AS path", wide: true, cell: (r) => (r.kind === "withdraw" ? "" : <ASPath route={r} />) },
              ]}
            />
          )
        }
      </Load>
    </>
  );
}

const CHANGE = {
  added: { name: "Added", tone: "good" },
  removed: { name: "Removed", tone: "critical" },
  changed: { name: "Changed", tone: "warning" },
} as const;

function Compare({ q, family, from, to }: { q: string; family: string; from: string; to: string | undefined }) {
  const navigate = useNavigate({ from: "/changes" });
  const diff = useQuery({
    queryKey: ["diff", q, family, from, to],
    queryFn: () =>
      call(client.GET("/api/v1/diff", { params: { query: { ...query({ q, family, to, limit: 500 }), from } } })),
    placeholderData: keepPreviousData,
  });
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
      <Load of={diff}>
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
                id={(c) => `${c.peer_id}${c.family}${c.rd ?? ""}${c.nlri}${c.path_id ?? ""}`}
                columns={[
                  {
                    head: "Change",
                    cell: (c) => <Status tone={CHANGE[c.change].tone}>{CHANGE[c.change].name}</Status>,
                  },
                  { head: "Destination", cell: (c) => <RouteLink route={c} at={c.change === "removed" ? from : to} /> },
                  { head: "Router", cell: (c) => c.router_name },
                  { head: "Next hop before", cell: (c) => <span className="addr">{c.old_next_hop}</span> },
                  { head: "Next hop after", cell: (c) => <span className="addr">{c.new_next_hop}</span> },
                  { head: "AS path before", wide: true, cell: (c) => c.old_as_path },
                  { head: "AS path after", wide: true, cell: (c) => c.new_as_path },
                ]}
              />
            </>
          )
        }
      </Load>
    </>
  );
}
