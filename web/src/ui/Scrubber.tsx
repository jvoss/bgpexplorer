import { useEffect, useState } from "react";
import type { Route } from "../lib/api";
import { clock, day, plural, stamp } from "../lib/format";
import { Choice } from "./base";

const SPANS = [
  ["900000", "15 min"],
  ["3600000", "1 h"],
  ["86400000", "24 h"],
  ["604800000", "7 days"],
  ["2592000000", "30 days"],
] as const;
type Span = (typeof SPANS)[number][0];

const BINS = 120;

/** Counts events per bin, so that a busy route still draws few marks. */
export function bins(times: number[], from: number, to: number): number[] {
  const out = new Array<number>(BINS).fill(0);
  for (const t of times) {
    if (t < from || t > to) continue;
    const i = Math.min(BINS - 1, Math.floor(((t - from) / (to - from)) * BINS));
    out[i] = (out[i] ?? 0) + 1;
  }
  return out;
}

interface ScrubberProps {
  events: Route[];
  at: string | undefined;
  onChange: (at: string | undefined) => void;
}

/** A timeline of the route's changes. Dragging it moves the whole page in time. */
export function Scrubber({ events, at, onChange }: ScrubberProps) {
  const [now, setNow] = useState(() => Date.now());
  const [span, setSpan] = useState<Span>("3600000");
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
  const times = events.map((e) => new Date(e.time).getTime());
  const marks = bins(times, from, now);
  const peak = Math.max(1, ...marks);
  const earlier = events.find((e) => new Date(e.time).getTime() < current - 1);
  const later = events.findLast((e) => new Date(e.time).getTime() > current + 1);
  return (
    <div className={at === undefined && drag === undefined ? "scrubber" : "scrubber moved"}>
      <div className="scrub-controls">
        <Choice label="Time span" value={span} options={SPANS} onChange={setSpan} />
        <button type="button" disabled={earlier === undefined} onClick={() => earlier && onChange(earlier.time)}>
          Earlier change
        </button>
        <button type="button" disabled={at === undefined} onClick={() => onChange(later?.time)}>
          {later === undefined ? "Now" : "Later change"}
        </button>
        <span className="hint">
          {events.length === 0
            ? "No change on record."
            : `${plural(times.filter((t) => t >= from).length, "change")} in view${events.length >= 500 ? ", older ones are not loaded" : ""}`}
        </span>
      </div>
      <div className="scrub-track">
        <svg viewBox={`0 0 ${BINS} 32`} preserveAspectRatio="none" aria-hidden="true">
          {marks.map((n, i) =>
            n === 0 ? null : (
              <rect
                key={i}
                x={i + 0.15}
                width="0.7"
                y={32 - (8 + (24 * Math.log1p(n)) / Math.log1p(peak))}
                height="32"
              />
            ),
          )}
        </svg>
        <input
          type="range"
          aria-label="Point in time"
          aria-valuetext={at === undefined && drag === undefined ? "Now" : stamp(current)}
          min={from}
          max={now}
          step={1000}
          value={current}
          onChange={(e) => setDrag(Number(e.target.value))}
        />
      </div>
      <div className="scrub-scale" aria-hidden="true">
        <span>
          {day(from)} {clock(from)}
        </span>
        <span>Now</span>
      </div>
    </div>
  );
}
