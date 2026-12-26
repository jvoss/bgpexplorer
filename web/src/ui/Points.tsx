import type { Fleet } from "../lib/api";
import { Status } from "./base";

type Point = Fleet["answer"]["points"][number];

/** What is wrong comes before the details of a route, and the rest after them. */
export function byWeight(points: Point[]): { urgent: Point[]; rest: Point[] } {
  const bad = (p: Point) => p.tone === "critical" || p.tone === "warning";
  return { urgent: points.filter(bad), rest: points.filter((p) => !bad(p)) };
}

export const Points = ({ of }: { of: Point[] }) =>
  of.length > 0 && (
    <ul>
      {of.map((p) => (
        <li key={p.text}>
          <Status tone={p.tone}>{p.text}</Status>
        </li>
      ))}
    </ul>
  );
