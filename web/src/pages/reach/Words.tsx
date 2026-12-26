import type { Fleet } from "../../lib/api";
import { count } from "../../lib/format";
import { Status } from "../../ui/base";
import { Points } from "../../ui/Points";

/** The whole answer in words, for people who do not read routes every day. */
export function InWords({ headline, points }: Fleet["answer"]) {
  return (
    <section className="answer" aria-label="In words">
      <p className="verdict">{headline}</p>
      <Points of={points} />
    </section>
  );
}

/** Which prefixes the routers matched, when that is not simply the one asked for. */
export function Matched({ of, asked }: { of: Fleet; asked: string | undefined }) {
  const groups = [...Map.groupBy(of.routers, (r) => r.prefix ?? "")]
    .filter(([p]) => p !== "")
    .toSorted((a, b) => b[1].length - a[1].length);
  const [first] = groups;
  if (asked === undefined || first === undefined || (groups.length === 1 && first[0] === asked)) return null;
  if (groups.length === 1) {
    const last = first[0].endsWith("/0");
    return (
      <p>
        {last ? (
          <Status tone="info">
            Nothing more specific is known than the default route <span className="addr">{first[0]}</span>
          </Status>
        ) : (
          <>
            Matched by <span className="addr">{first[0]}</span>
          </>
        )}
      </p>
    );
  }
  return (
    <p>
      <Status tone="warning">
        Routers match different prefixes:{" "}
        {groups
          .slice(0, 4)
          .map(([p, rs]) => `${p} on ${count(rs.length)}`)
          .join(", ")}
        {groups.length > 4 && ` and ${count(groups.length - 4)} more`}
      </Status>
    </p>
  );
}
