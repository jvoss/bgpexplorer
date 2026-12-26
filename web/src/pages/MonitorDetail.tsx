import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, type Monitor } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { count, stamp } from "../lib/format";
import { monitorsQuery } from "../lib/queries";
import { Lines } from "../ui/Chart";
import { Choice, Empty, Load, Notice, Status, Table } from "../ui/base";
import { describe, MonitorState } from "./Monitors";

const RANGES = [
  ["1", "1 h"],
  ["24", "24 h"],
  ["168", "7 days"],
  ["720", "30 days"],
] as const;
type Range = (typeof RANGES)[number][0];

/** What a monitor measured. For public prefixes that is how much of the world sees them. */
function Course({ of: m, hours }: { of: Monitor; hours: Range }) {
  const values = useQuery({
    queryKey: ["monitor-values", m.id, hours],
    queryFn: () =>
      call(
        client.GET("/api/v1/monitors/{id}/values", { params: { path: { id: m.id }, query: { hours: Number(hours) } } }),
      ),
    placeholderData: keepPreviousData,
  });
  const visible = m.kind === "public";
  return (
    <section>
      <h2>{visible ? "Visibility in the world" : "Measured"}</h2>
      <Load of={values}>
        {(v) => {
          if (v.items.length === 0)
            return (
              <Empty title="Nothing measured yet">
                <p>
                  {visible
                    ? "RIPEstat has to be on. It is asked every five minutes."
                    : "The first value comes within a minute."}
                </p>
              </Empty>
            );
          const times = [...new Set(v.items.map((p) => p.time))];
          const at = new Map(v.items.map((p) => [`${p.subject}|${p.time}`, p.value]));
          const subjects = [...new Set(v.items.map((p) => p.subject))];
          return (
            <Lines
              label={visible ? "Vantage points that see the prefix, in percent" : m.name}
              unit={visible ? "% of vantage points" : ""}
              times={times}
              series={subjects.map((s, i) => ({
                name: s === "" ? "All together" : s,
                color: `var(--strand-${i + 1}, var(--strand-other))`,
                values: times.map((t) => Math.round(at.get(`${s}|${t}`) ?? 0)),
              }))}
            />
          );
        }}
      </Load>
    </section>
  );
}

function World({ of: m, hours }: { of: Monitor; hours: Range }) {
  const updates = useQuery({
    queryKey: ["monitor-updates", m.id, hours],
    queryFn: () =>
      call(
        client.GET("/api/v1/monitors/{id}/updates", {
          params: { path: { id: m.id }, query: { hours: Number(hours), limit: 500 } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  const marks = updates.data?.marks ?? [];
  const as = useASLabels(marks.flatMap((x) => x.origins));
  const origins = [...new Set(marks.flatMap((x) => x.origins))];
  const allowed = m.config.origins ?? [];
  return (
    <section>
      <div className="head">
        <h2>Changes in the world</h2>
        <p>As vantage points of the RIPE NCC report them, live</p>
      </div>
      <Load of={updates}>
        {(u) =>
          u.items.length === 0 ? (
            <Empty title="No change in this time">
              <p>Quiet is good. With RIS Live on, changes appear here within seconds.</p>
            </Empty>
          ) : (
            <>
              <p>
                Announced by{" "}
                {origins.map((n, i) => (
                  <span key={n}>
                    {i > 0 && ", "}
                    {allowed.length > 0 && !allowed.includes(n) ? <Status tone="critical">{as(n)}</Status> : as(n)}
                  </span>
                ))}
                .
              </p>
              <Lines
                label="Public route changes"
                unit="changes"
                times={u.marks.map((x) => x.time)}
                series={[
                  { name: "Announced", color: "var(--series-1)", values: u.marks.map((x) => x.announced) },
                  { name: "Withdrawn", color: "var(--series-2)", values: u.marks.map((x) => x.withdrawn) },
                ]}
              />
              <Table
                label="Public route changes"
                rows={u.items}
                id={(x) => `${x.time} ${x.prefix} ${x.collector} ${x.peer} ${String(x.withdrawn)}`}
                find={(x) => `${x.prefix} ${x.path.join(" ")} ${x.collector} ${x.peer}`}
                columns={[
                  { head: "Time", sort: (x) => x.time, cell: (x) => stamp(x.time) },
                  { head: "Prefix", sort: (x) => x.prefix, cell: (x) => <span className="addr">{x.prefix}</span> },
                  {
                    head: "Change",
                    sort: (x) => (x.withdrawn ? 1 : 0),
                    cell: (x) => (x.withdrawn ? "Withdrawn" : "Announced"),
                  },
                  { head: "AS path", wide: true, cell: (x) => <span className="addr">{x.path.join(" ")}</span> },
                  { head: "Seen by", cell: (x) => `AS${x.peer_as}` },
                  { head: "Collector", sort: (x) => x.collector, cell: (x) => x.collector.replace(".ripe.net", "") },
                ]}
              />
              {u.items.length === 500 && <p className="hint">The newest {count(500)} are listed.</p>}
            </>
          )
        }
      </Load>
    </section>
  );
}

export function MonitorDetail() {
  const { id } = useParams({ from: "/monitors/$id" });
  const [hours, setHours] = useState<Range>("24");
  const list = useQuery(monitorsQuery);
  return (
    <Load of={list}>
      {(l) => {
        const m = l.items.find((x) => x.id === Number(id));
        if (m === undefined) return <Empty title="This monitor does not exist" />;
        return (
          <>
            <div className="head">
              <h1>{m.name}</h1>
              <p>{describe(m)}</p>
            </div>
            <p>
              <MonitorState of={m} />
            </p>
            {m.last_error !== undefined && <Notice tone="warning">{m.last_error}</Notice>}
            <Findings of={m} />
            {(m.kind === "threshold" || m.kind === "public") && (
              <>
                <div className="filters">
                  <Choice label="Time range" value={hours} options={RANGES} onChange={setHours} />
                </div>
                <Course of={m} hours={hours} />
              </>
            )}
            {m.kind === "public" && <World of={m} hours={hours} />}
          </>
        );
      }}
    </Load>
  );
}

function Findings({ of: m }: { of: Monitor }) {
  const found = useQuery({
    queryKey: ["anomalies", "monitor", m.id],
    queryFn: () => call(client.GET("/api/v1/anomalies", { params: { query: { kind: "monitor", limit: 500 } } })),
  });
  const mine = (found.data?.items ?? []).filter(
    (a) => (a.details as { monitor_id?: number } | undefined)?.monitor_id === m.id,
  );
  if (mine.length === 0) return null;
  return (
    <section>
      <h2>Findings</h2>
      <Table
        label="Findings"
        rows={mine}
        id={(a) => a.id}
        find={(a) => a.title}
        columns={[
          {
            head: "State",
            sort: (a) => a.status,
            cell: (a) =>
              a.status === "resolved" ? (
                <Status tone="good">Over</Status>
              ) : (
                <Status tone={a.severity === "critical" ? "critical" : "warning"}>
                  {a.status === "open" ? "Open" : "Acknowledged"}
                </Status>
              ),
          },
          { head: "What", wide: true, cell: (a) => a.title.replace(`${m.name}: `, "") },
          { head: "Started", sort: (a) => a.first_seen, cell: (a) => stamp(a.first_seen) },
        ]}
      />
    </section>
  );
}
