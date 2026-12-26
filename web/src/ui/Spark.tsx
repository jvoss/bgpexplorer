import { type KeyboardEvent, type PointerEvent, useState } from "react";
import { count, stamp } from "../lib/format";

interface SparkProps {
  label: string;
  values: number[];
  unit: string;
  kind?: "bars" | "line";
  /** The highest value the scale has at least. */
  floor?: number;
  /** How many values there can be. Fewer keep to the right. */
  slots?: number;
  /** When each value was taken. With them it can be read by pointer and keys. */
  points?: string[];
}

const STEP = 4;

/** A small chart of one measure. The numbers beside it say how much. */
export function Spark({ label, values, unit, kind = "bars", floor = 1, slots = values.length, points }: SparkProps) {
  const [at, setAt] = useState<number>();
  const n = values.length;
  // Bars stand on zero. A line shows a movement, so it uses the whole height.
  const low = kind === "bars" ? 0 : Math.min(...values);
  const span = Math.max(floor, Math.max(...values) - low);
  const width = Math.max(1, slots) * STEP;
  const from = (slots - n) * STEP;
  const height = (v: number) => (kind === "bars" ? Math.max(4, (v / span) * 100) : 8 + ((v - low) / span) * 84);
  const middle = (i: number) => from + (i + 0.5) * STEP;

  const move = (e: PointerEvent<SVGSVGElement>) => {
    const box = e.currentTarget.getBoundingClientRect();
    const i = Math.floor((((e.clientX - box.left) / box.width) * width - from) / STEP);
    setAt(i < 0 || i >= n ? undefined : i);
  };
  const key = (e: KeyboardEvent) => {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
    if (step === undefined) return;
    e.preventDefault();
    setAt((i) => Math.min(n - 1, Math.max(0, (i ?? n - 1) + step)));
  };
  const read = points !== undefined && n > 0;
  const time = at === undefined ? undefined : points?.[at];
  return (
    <div className={`spark ${kind}`}>
      {read && (
        <button
          type="button"
          className="plot-focus"
          aria-label={`Read ${label}`}
          onKeyDown={key}
          onBlur={() => setAt(undefined)}
        />
      )}
      <svg
        viewBox={`0 0 ${width} 100`}
        preserveAspectRatio="none"
        aria-hidden="true"
        {...(read && { onPointerMove: move, onPointerLeave: () => setAt(undefined) })}
      >
        {kind === "bars" &&
          values.map((v, i) => (
            <rect
              key={i}
              x={from + i * STEP + 0.5}
              y={100 - height(v)}
              width={STEP - 1}
              height={height(v)}
              className={at === i ? "on" : undefined}
            />
          ))}
        {kind === "line" && n > 0 && (
          <polyline points={values.map((v, i) => `${middle(i)},${100 - height(v)}`).join(" ")} />
        )}
        {kind === "line" && at !== undefined && <line x1={middle(at)} x2={middle(at)} y1="0" y2="100" />}
      </svg>
      {at !== undefined && time !== undefined && (
        <div className="tip" role="status">
          <p>{stamp(time)}</p>
          <p>
            <strong>{count(values[at] ?? 0)}</strong> {unit}
          </p>
        </div>
      )}
    </div>
  );
}
