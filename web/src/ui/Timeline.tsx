import { useEffect, useState } from "react";
import type { Mark, Moment } from "../lib/api";
import { clock, day, plural, stamp } from "../lib/format";
import { Choice } from "./base";
import { Icon } from "./Icon";

export const SPANS = [
  ["3600000", "1 h"],
  ["86400000", "24 h"],
  ["604800000", "7 days"],
  ["2592000000", "30 days"],
] as const;
export type Span = (typeof SPANS)[number][0];

interface TimelineProps {
  marks: Mark[];
  moments: Moment[];
  span: Span;
  onSpan: (s: Span) => void;
  at: string | undefined;
  onChange: (at: string | undefined) => void;
}

/** The changes of a destination over time. Dragging the handle moves the whole page. */
export function Timeline({ marks, moments, span, onSpan, at, onChange }: TimelineProps) {
  const [now, setNow] = useState(() => Date.now());
  const [drag, setDrag] = useState<number>();
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 5_000);
    return () => clearInterval(id);
  }, []);
  // Moves the page while dragging, but not for every pixel.
  useEffect(() => {
    if (drag === undefined) return;
    const id = setTimeout(() => {
      onChange(drag >= now - 1000 ? undefined : new Date(drag).toISOString());
      setDrag(undefined);
    }, 120);
    return () => clearTimeout(id);
  }, [drag, now, onChange]);

  const current = drag ?? (at === undefined ? now : new Date(at).getTime());
  const from = Math.min(now - Number(span), current);
  const place = (t: string) => (100 * (new Date(t).getTime() - from)) / (now - from);
  const visible = marks.filter((m) => place(m.time) >= 0);
  const peak = Math.max(1, ...visible.map((m) => m.changes));
  const time = (m: Moment) => new Date(m.time).getTime();
  const earlier = moments.find((m) => time(m) < current - 1);
  const later = moments.findLast((m) => time(m) > current + 1);
  const total = visible.reduce((n, m) => n + m.changes, 0);
  const past = at !== undefined || drag !== undefined;
  return (
    <div className={past ? "timeline moved" : "timeline"}>
      <div className="timeline-bar">
        <button
          type="button"
          aria-label="Earlier change"
          title="Earlier change"
          disabled={earlier === undefined}
          onClick={() => earlier !== undefined && onChange(earlier.time)}
        >
          <Icon name="down" />
        </button>
        <div className="track">
          <svg viewBox="0 0 100 28" preserveAspectRatio="none" aria-hidden="true">
            {visible.map((m) => {
              const h = 6 + (22 * Math.log1p(m.changes)) / Math.log1p(peak);
              return <rect key={m.time} x={place(m.time)} width="0.5" y={28 - h} height={h} />;
            })}
          </svg>
          <input
            type="range"
            aria-label="Point in time"
            aria-valuetext={past ? stamp(current) : "Now"}
            min={from}
            max={now}
            step={1000}
            value={current}
            onChange={(e) => setDrag(Number(e.target.value))}
          />
        </div>
        <button
          type="button"
          aria-label={later === undefined ? "Back to now" : "Later change"}
          title={later === undefined ? "Back to now" : "Later change"}
          disabled={!past}
          onClick={() => onChange(later?.time)}
        >
          <Icon name="down" />
        </button>
        <Choice label="Time span" value={span} options={SPANS} onChange={onSpan} />
      </div>
      <div className="timeline-scale">
        <span>
          {day(from)} {clock(from).slice(0, 5)} UTC
        </span>
        <span>{total === 0 ? "No change in this time" : `${plural(total, "change")} in this time`}</span>
        <span>{past ? stamp(current) : "Now"}</span>
      </div>
    </div>
  );
}
