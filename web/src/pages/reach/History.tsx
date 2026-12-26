import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useCallback, useState } from "react";
import { call, client, type Fleet, type Moment, query, without } from "../../lib/api";
import { stamp } from "../../lib/format";
import { useTellMoments } from "../../lib/moments";
import { term } from "../../lib/scope";
import { useAccess } from "../../lib/session";
import { Status, Table } from "../../ui/base";
import { PathCell } from "../../ui/PathCell";
import { type Span, Timeline } from "../../ui/Timeline";

interface HistoryProps {
  route: Fleet["paths"][number]["route"] | undefined;
  /** Only what routers there saw. */
  location: string | undefined;
  at: string | undefined;
  /** Stands below the timeline. */
  children: ReactNode;
}

export function History({ route, location, at, children }: HistoryProps) {
  const navigate = useNavigate({ from: "/reach" });
  const [span, setSpan] = useState<Span>("3600000");
  // The past of a route that is gone right now is still worth moving through.
  const [last, setLast] = useState(route);
  if (route !== undefined && (last?.nlri !== route.nlri || last.rd !== route.rd || last.family !== route.family)) {
    setLast(route);
  }
  const key = last === undefined ? undefined : { family: last.family, nlri: last.nlri, rd: last.rd };
  // Without a search, nobody can name a place.
  const { search } = useAccess();
  const q = location === undefined || !search ? undefined : term("location", location);
  const history = useQuery({
    queryKey: ["history", key, span, q],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/history", {
          params: {
            query: { ...query({ ...key, q, marks: 180 }), from: new Date(Date.now() - Number(span)).toISOString() },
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
      {children}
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
        { head: "AS path", cell: (m) => (m.kind === "withdraw" ? "" : <PathCell path={m.as_path} />) },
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
