import { type KeyboardEvent, type PointerEvent, useEffect, useRef, useState } from "react";
import { clock, count, day, short, stamp } from "../lib/format";

export interface Series {
  name: string;
  color: string;
  values: number[];
}

interface LinesProps {
  label: string;
  times: string[];
  series: Series[];
  unit: string;
}

const START = 720;
const H = 200;
const PAD = { left: 48, right: 12, top: 10, bottom: 24 };

/** Rounds up to a tick that reads well. */
export function ceiling(v: number): number {
  if (v <= 4) return 4;
  const p = 10 ** Math.floor(Math.log10(v));
  return ([1, 2, 4, 5, 8, 10].find((m) => m * p >= v) ?? 10) * p;
}

/** Follows the width of an element, so that text keeps its size in any chart. */
function useWidth() {
  const ref = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(START);
  useEffect(() => {
    const el = ref.current;
    if (el === null) return;
    const watch = new ResizeObserver(([e]) => setWidth(Math.max(200, e?.contentRect.width ?? START)));
    watch.observe(el);
    return () => watch.disconnect();
  }, []);
  return [ref, width] as const;
}

/** Lines over time on one axis, with a crosshair and a table of the same data. */
export function Lines({ label, times, series, unit }: LinesProps) {
  const [at, setAt] = useState<number>();
  const [ref, W] = useWidth();
  const n = times.length;
  const top = ceiling(Math.max(0, ...series.flatMap((s) => s.values)));
  const x = (i: number) => PAD.left + (n < 2 ? 1 : i / (n - 1)) * (W - PAD.left - PAD.right);
  const y = (v: number) => H - PAD.bottom - (v / top) * (H - PAD.top - PAD.bottom);
  const move = (e: PointerEvent<SVGSVGElement>) => {
    const box = e.currentTarget.getBoundingClientRect();
    const px = ((e.clientX - box.left) / box.width) * W;
    setAt(Math.min(n - 1, Math.max(0, Math.round(((px - PAD.left) / (W - PAD.left - PAD.right)) * (n - 1)))));
  };
  const key = (e: KeyboardEvent) => {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (step === 0) return;
    e.preventDefault();
    setAt((i) => Math.min(n - 1, Math.max(0, (i ?? n - 1) + step)));
  };
  const span = n < 2 ? 0 : new Date(times[n - 1] ?? 0).getTime() - new Date(times[0] ?? 0).getTime();
  const tick = (t: string) => (span > 2 * 86_400_000 ? day(t) : clock(t).slice(0, 5));
  const time = at === undefined ? undefined : times[at];
  return (
    <figure className="chart">
      {series.length > 1 && (
        <ul className="legend">
          {series.map((s) => (
            <li key={s.name}>
              <span className="key" style={{ background: s.color }} />
              {s.name}
            </li>
          ))}
        </ul>
      )}
      <div className="plot" ref={ref} role="group" aria-label={`${label}. Use the arrow keys to read values.`}>
        <button
          type="button"
          className="plot-focus"
          aria-label={`Read ${label}`}
          onKeyDown={key}
          onBlur={() => setAt(undefined)}
        />
        <svg viewBox={`0 0 ${W} ${H}`} onPointerMove={move} onPointerLeave={() => setAt(undefined)} aria-hidden="true">
          {[0, 0.5, 1].map((f) => (
            <g key={f}>
              <line className="grid" x1={PAD.left} x2={W - PAD.right} y1={y(top * f)} y2={y(top * f)} />
              <text x={PAD.left - 8} y={y(top * f) + 4} textAnchor="end">
                {short(top * f)}
              </text>
            </g>
          ))}
          {n > 1 &&
            (W < 480 || n < 9 ? [0, 1] : [0, 0.25, 0.5, 0.75, 1]).map((f) => {
              const i = Math.round(f * (n - 1));
              return (
                <text key={f} x={x(i)} y={H - 6} textAnchor={f === 0 ? "start" : f === 1 ? "end" : "middle"}>
                  {tick(times[i] ?? "")}
                </text>
              );
            })}
          {n === 1 &&
            series.map((s) => (
              <circle key={s.name} cx={x(0)} cy={y(s.values[0] ?? 0)} r="4" style={{ fill: s.color }} />
            ))}
          {series.map((s) => (
            <polyline
              key={s.name}
              points={s.values.map((v, i) => `${x(i)},${y(v)}`).join(" ")}
              style={{ stroke: s.color }}
            />
          ))}
          {at !== undefined && (
            <>
              <line className="cross" x1={x(at)} x2={x(at)} y1={PAD.top} y2={H - PAD.bottom} />
              {series.map((s) => (
                <circle key={s.name} cx={x(at)} cy={y(s.values[at] ?? 0)} r="4" style={{ fill: s.color }} />
              ))}
            </>
          )}
        </svg>
        {at !== undefined && time !== undefined && (
          <div
            className="tip"
            role="status"
            style={{ left: `${(x(at) / W) * 100}%`, translate: at > n / 2 ? "calc(-100% - 12px)" : "12px" }}
          >
            <p>{stamp(time)}</p>
            {series.map((s) => (
              <p key={s.name}>
                <span className="key" style={{ background: s.color }} />
                <strong>{count(s.values[at] ?? 0)}</strong> {s.name.toLowerCase()}
              </p>
            ))}
          </div>
        )}
      </div>
      <details>
        <summary>Show as table</summary>
        <div className="table short" role="region" aria-label={`${label}, table`} tabIndex={0}>
          <table>
            <thead>
              <tr>
                <th scope="col">Time</th>
                {series.map((s) => (
                  <th key={s.name} scope="col" className="num">
                    {s.name}, {unit}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {times.map((t, i) => (
                <tr key={t}>
                  <td>{stamp(t)}</td>
                  {series.map((s) => (
                    <td key={s.name} className="num">
                      {count(s.values[i] ?? 0)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </figure>
  );
}

export interface Bar {
  key: string;
  label: React.ReactNode;
  value: number;
}

/** Ranked bars. Every value is printed, so nothing depends on hovering. */
export function Bars({ rows, unit }: { rows: Bar[]; unit: string }) {
  const top = Math.max(1, ...rows.map((r) => r.value));
  return (
    <ol className="bars">
      {rows.map((r) => (
        <li key={r.key}>
          <span className="bar-label">{r.label}</span>
          <span className="bar-track">
            <span className="bar" style={{ width: `${(r.value / top) * 100}%` }} />
          </span>
          <span className="bar-value" title={`${count(r.value)} ${unit}`}>
            {short(r.value)}
          </span>
        </li>
      ))}
    </ol>
  );
}
