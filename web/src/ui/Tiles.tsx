import { keepPreviousData, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { call, client, type Mark, query } from "../lib/api";
import { routeName } from "../lib/bgp";
import { count } from "../lib/format";
import { exact } from "../lib/scope";
import { Load } from "./base";
import { Spark } from "./Spark";

export const HOURS = [
  ["1", "1 h"],
  ["24", "24 h"],
  ["168", "7 days"],
] as const;
export type Hours = (typeof HOURS)[number][0];
const LONG: Record<Hours, string> = { "1": "in 1 hour", "24": "in 24 hours", "168": "in 7 days" };

/** How many bars a chart has. */
const POINTS = 40;

interface ChurnPoint {
  time: string;
  announces: number;
  withdraws: number;
}
interface SizePoint {
  time: string;
  family: string;
  routes: number;
}

/** Routes of all families together, moment by moment. */
export function held(points: SizePoint[]): { now: number; difference: number; line: number[]; times: string[] } {
  const at = new Map<string, number>();
  for (const p of points) at.set(p.time, (at.get(p.time) ?? 0) + p.routes);
  const line = [...at.values()];
  const now = line.at(-1) ?? 0;
  return { now, difference: now - (line[0] ?? 0), line, times: [...at.keys()] };
}

/** The server leaves out intervals without a change. Here they are zero. */
export function filled(
  marks: Mark[],
  from: number,
  length: number,
  points: number,
): { time: string; changes: number }[] {
  const step = length / points;
  const out = Array.from({ length: points }, (_, i) => ({ time: new Date(from + i * step).toISOString(), changes: 0 }));
  for (const m of marks) {
    const slot = out[Math.min(points - 1, Math.max(0, Math.floor((Date.parse(m.time) - from) / step)))];
    if (slot !== undefined) slot.changes += m.changes;
  }
  return out;
}

const since = (hours: Hours) => new Date(Date.now() - Number(hours) * 3_600_000).toISOString();

function Tile<T>({ name, of, children }: { name: string; of: UseQueryResult<T>; children: (data: T) => ReactNode }) {
  return (
    <section className="tile" aria-label={name}>
      <h2>{name}</h2>
      <Load of={of}>{(d) => children(d)}</Load>
    </section>
  );
}

const Nothing = () => <p className="hint">Nothing recorded in this time.</p>;

interface NumberProps {
  value: number;
  about: string;
  children: ReactNode;
}
const Figure = ({ value, about, children }: NumberProps) => (
  <div className="figure">
    <p>
      <strong>{count(value)}</strong>
      <span className="hint">{about}</span>
    </p>
    {children}
  </div>
);

/** What happened in the whole network lately. These answers cannot follow a search. */
export function ChangeTiles({ hours }: { hours: Hours }) {
  const range = () => ({ query: { from: since(hours), points: POINTS } });
  const churn = useQuery({
    queryKey: ["churn", "tiles", hours],
    queryFn: () => call(client.GET("/api/v1/analytics/churn", { params: range() })),
    placeholderData: keepPreviousData,
  });
  const sizes = useQuery({
    queryKey: ["sizes", "tiles", hours],
    queryFn: () => call(client.GET("/api/v1/analytics/sizes", { params: range() })),
    placeholderData: keepPreviousData,
  });
  const flapping = useQuery({
    queryKey: ["flapping", "tiles", hours],
    queryFn: () =>
      call(client.GET("/api/v1/analytics/flapping", { params: { query: { hours: Number(hours), limit: 3 } } })),
    placeholderData: keepPreviousData,
  });
  const bars = (name: string, value: (p: ChurnPoint) => number, unit: string) => (
    <Tile name={name} of={churn}>
      {({ items }) =>
        items.length === 0 ? (
          <Nothing />
        ) : (
          <Figure value={items.reduce((n, p) => n + value(p), 0)} about={LONG[hours]}>
            <Spark label={name} values={items.map(value)} unit={unit} points={items.map((p) => p.time)} />
          </Figure>
        )
      }
    </Tile>
  );
  return (
    <div className="tiles">
      {bars("Announced", (p) => p.announces, "announced")}
      {bars("Withdrawn", (p) => p.withdraws, "withdrawn")}
      <Tile name="Routes held" of={sizes}>
        {({ items }) => {
          if (items.length === 0) return <Nothing />;
          const { now, difference, line, times } = held(items);
          const about =
            difference === 0
              ? `No difference ${LONG[hours]}`
              : `${difference > 0 ? "+" : "−"}${count(Math.abs(difference))} ${LONG[hours]}`;
          return (
            <Figure value={now} about={about}>
              <Spark label="Routes held" kind="line" values={line} unit="routes" points={times} />
            </Figure>
          );
        }}
      </Tile>
      <Tile name="Changing most" of={flapping}>
        {({ items }) =>
          items.length === 0 ? (
            <Nothing />
          ) : (
            <ol className="most">
              {items.slice(0, 3).map((d) => {
                const q = exact(d);
                return (
                  <li key={`${d.family} ${d.rd ?? ""} ${d.nlri}`}>
                    {q === undefined ? (
                      <Link className="addr" to="/history" search={query({ family: d.family, nlri: d.nlri, rd: d.rd })}>
                        {routeName(d.nlri)}
                      </Link>
                    ) : (
                      <Link className="addr" to="/changes" search={{ q }}>
                        {routeName(d.nlri)}
                      </Link>
                    )}
                    <span title="Changes">{count(d.changes)}</span>
                  </li>
                );
              })}
            </ol>
          )
        }
      </Tile>
    </div>
  );
}

/** The one chart that follows a search. */
export function MatchingTile({ q, hours }: { q: string; hours: Hours }) {
  const marks = useQuery({
    queryKey: ["history", "tile", q, hours],
    queryFn: async () => {
      const from = since(hours);
      const h = await call(
        client.GET("/api/v1/routes/history", { params: { query: { q, from, marks: POINTS, limit: 1 } } }),
      );
      return filled(h.marks, Date.parse(from), Number(hours) * 3_600_000, POINTS);
    },
    placeholderData: keepPreviousData,
  });
  return (
    <div className="tiles one">
      <Tile name="Changes that match" of={marks}>
        {(points) => (
          <Figure value={points.reduce((n, p) => n + p.changes, 0)} about={LONG[hours]}>
            <Spark
              label="Changes that match"
              values={points.map((p) => p.changes)}
              unit="changes"
              points={points.map((p) => p.time)}
            />
          </Figure>
        )}
      </Tile>
    </div>
  );
}
