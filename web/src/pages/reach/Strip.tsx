import type { ReactNode } from "react";
import type { Fleet } from "../../lib/api";
import { plural } from "../../lib/format";
import { Status } from "../../ui/base";
import { Matched } from "./Words";

/** The answer at a glance: where traffic goes, whether it is calm, and who announces it. */
export function Strip({
  of,
  asked,
  location,
  timeline,
  children,
}: {
  of: Fleet;
  asked: string | undefined;
  location: string | undefined;
  /** Stands above what it moves, so that nothing shifts under the hand that drags it. */
  timeline: ReactNode;
  /** How the internet sees it. */
  children: ReactNode;
}) {
  const places = new Set(of.routers.map((r) => r.location).filter(Boolean)).size;
  const about = (topic: "stability" | "origin") => of.answer.points.filter((p) => p.topic === topic);
  return (
    <div className="strip">
      {timeline}
      <div className="strip-cells">
        <section aria-label="In words" className="wide">
          <p className="hint">
            {plural(of.routers.length, "router")}
            {location !== undefined ? ` in ${location}` : places > 0 && ` in ${plural(places, "location")}`}
          </p>
          <p className="verdict">{of.answer.headline}</p>
          <Matched of={of} asked={asked} />
        </section>
        <Cell name={location === undefined ? "Stability" : `Stability in ${location}`} of={about("stability")} />
        <Cell name="Origin" of={about("origin")} />
        {children}
      </div>
    </div>
  );
}

function Cell({ name, of }: { name: string; of: Fleet["answer"]["points"] }) {
  const [first] = of;
  if (first === undefined) return null;
  return (
    <section aria-label={name}>
      <p className="hint">{name}</p>
      <p>
        <Status tone={first.tone} title={first.text}>
          {first.brief}
        </Status>
      </p>
      <p className="hint">
        {first.detail}
        {of.length > 1 && ` and ${plural(of.length - 1, "more origin")}`}
      </p>
    </section>
  );
}
