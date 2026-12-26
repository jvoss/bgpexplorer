import { useState } from "react";
import { brief, useASNames } from "../lib/asnames";
import { runs } from "../lib/terms";
import { Step } from "./route";

/** Up to this many networks of a path are shown whole. Of more, the ones at both ends stay. */
const WHOLE = 5;
const ENDS = 2;

/**
 * An AS path in a table. However long it is, it keeps to its column: the rest
 * opens in place. A page about one route shows the whole path instead.
 */
export function PathCell({
  path,
  more = 0,
  plain = false,
}: {
  path: string;
  more?: number;
  /** Inside something that is pressed itself: no links, nothing to open. */
  plain?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const all = runs(path);
  const folds = all.length > WHOLE;
  const rest = all.length - 2 * ENDS;
  const one = (from: number, to?: number) =>
    all.slice(from, to).map((r, i) => (
      <span key={from + i} className="hop">
        {r.text
          .split(/(\d+)/)
          .map((part, n) => (/^\d+$/.test(part) && !plain ? <Step key={n} n={Number(part)} /> : part))}
        {r.times > 1 && <span className="times">×{r.times}</span>}
      </span>
    ));
  return (
    <div className="path-cell">
      {path === "" ? (
        <span className="quiet">Inside your AS</span>
      ) : (
        <>
          <span className="path hops">
            {folds && !open ? (
              <>
                {one(0, ENDS)}
                {plain ? (
                  <span className="hop quiet" title={path}>
                    +{rest}
                  </span>
                ) : (
                  <span className="hop">
                    <button
                      type="button"
                      className="link"
                      aria-label={`Show ${rest} more networks`}
                      title={path}
                      onClick={() => setOpen(true)}
                    >
                      +{rest}
                    </button>
                  </span>
                )}
                {one(all.length - ENDS)}
              </>
            ) : (
              one(0)
            )}
          </span>
          {folds && open && (
            <button type="button" className="link less" onClick={() => setOpen(false)}>
              Show less
            </button>
          )}
          <Names asns={all.flatMap((r) => (/^\d+$/.test(r.text) ? [Number(r.text)] : []))} />
        </>
      )}
      {more > 0 && (
        <span className="hint">
          and {more} more {more === 1 ? "path" : "paths"}
        </span>
      )}
    </div>
  );
}

/** Who the networks are, on one line. */
function Names({ asns }: { asns: number[] }) {
  const names = useASNames(asns);
  if (names.every((n) => brief(n) === "")) return null;
  const text = asns.map((n, i) => brief(names[i]) || `AS${n}`).join(", ");
  return (
    <span className="hint names-line" title={text}>
      {text}
    </span>
  );
}
