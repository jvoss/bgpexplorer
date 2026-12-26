import { useState } from "react";
import type { Fleet, Place, Summary } from "../lib/api";
import { type Label, useASLabels } from "../lib/asnames";
import { exitName, neighbors } from "../lib/bgp";
import { count, plural } from "../lib/format";
import { fields } from "../lib/versions";
import { PathCell } from "./PathCell";

type PathUse = Fleet["paths"][number];

/** How many routers have a route, and over how many paths. Without paths, nobody says what is in use. */
export const carried = (routers: number, paths: number): string =>
  plural(routers, "router") + (paths === 0 ? "" : `, ${plural(paths, "path")}`);

/** The router with a name, as the routers write it. */
export const named = (of: Fleet, name: string | undefined): string | undefined =>
  name === undefined ? undefined : of.routers.find((r) => r.router.toLowerCase() === name.toLowerCase())?.router;

/** So many names are shown at first, and so many more with each step. */
const FEW = 6;
const STEP = 100;
/** From this many routers on, one of them is worth searching for. */
const MANY = 8;

function wayOut(e: Place, as: Label): string {
  const router = e.router ?? "a router";
  switch (e.kind) {
    case "neighbor":
      return `Leaves to ${exitName(e, as)} at ${router}`;
    case "local":
      return `Ends at ${router}`;
    case "unresolved":
      return e.next_hop === undefined
        ? `Last seen at ${router}, which reports no next hop`
        : `Goes to ${e.next_hop}, which no peered router owns`;
    case "loop":
      return `Loops back to ${router}`;
    case "no-route":
      return `Stops at ${router}, which has no route`;
  }
}

/** The routers of a list by what they have in common, the largest group first. */
function groups(list: Summary[], by: (r: Summary) => number): [key: number, routers: Summary[]][] {
  const found = new Map<number, Summary[]>();
  for (const r of list) {
    const same = found.get(by(r));
    if (same === undefined) found.set(by(r), [r]);
    else same.push(r);
  }
  return [...found].toSorted((a, b) => b[1].length - a[1].length);
}

function Names({ of, onSelect }: { of: Summary[]; onSelect: (router: string) => void }) {
  const [shown, setShown] = useState(FEW);
  const rest = of.length - shown;
  return (
    <p className="way-routers">
      {of.slice(0, shown).map((r) => (
        <button key={r.router} type="button" className="link" onClick={() => onSelect(r.router)}>
          {r.router}
        </button>
      ))}
      {rest > 0 && (
        <button type="button" className="link more-names" onClick={() => setShown(shown + STEP)}>
          Show {Math.min(rest, STEP)} more
        </button>
      )}
    </p>
  );
}

function hops(all: (string | undefined)[]): string {
  const once = [...new Set(all.filter((h) => h !== undefined && h !== ""))];
  return `${once.slice(0, 3).join(", ")}${once.length > 3 ? ` and ${count(once.length - 3)} more` : ""}`;
}

/** The next hops over which a router uses a path, besides its first one. */
const besides = (r: Summary, path: number) => (r.also ?? []).filter((u) => u.path === path).map((u) => u.next_hop);

const Hop = ({ of }: { of: string }) =>
  of !== "" && (
    <p className="hint">
      Next hop <span className="addr">{of}</span>
    </p>
  );

/** What makes a path another one. The rest, such as the next hop, can differ between routers that share a path. */
const OF_A_PATH = new Set([
  "AS path",
  "Local preference",
  "MED",
  "Origin",
  "Communities",
  "Large communities",
  "Extended communities",
  "Labels",
]);

function differs(first: PathUse, other: PathUse): string {
  const names = fields(first.route, other.route)
    .map((f) => f.name)
    .filter((n) => OF_A_PATH.has(n))
    .map((n) => (/^[A-Z][a-z]/.test(n) ? n.charAt(0).toLowerCase() + n.slice(1) : n));
  return names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1) ?? ""}`;
}

/** Every path that routers use for one destination, where each leads, and who uses it. */
export function Ways({ of, onSelect }: { of: Fleet; onSelect: (router: string) => void }) {
  const [text, setText] = useState("");
  const as = useASLabels(neighbors(of.exits));
  const wanted = text.trim().toLowerCase();
  const fits = (r: Summary) => r.router.toLowerCase().includes(wanted);
  const routed = of.routers.filter((r) => r.path >= 0);
  const without = of.routers.filter((r) => r.path < 0);
  const uses = (r: Summary, n: number) => r.path === n || besides(r, n).length > 0;
  const fitting = routed.filter(fits);
  const ways = of.paths.map((_, n) => n).filter((n) => fitting.some((r) => uses(r, n)));
  const lacking = without.filter(fits);
  const [first] = of.paths;
  return (
    <section aria-label="Paths in use" className="ways">
      <h3>{carried(routed.length, of.paths.length)}</h3>
      <p className="hint">Choose a router to see how it decided, with every attribute.</p>
      {of.routers.length > MANY && (
        <input
          type="search"
          aria-label="Find a router"
          placeholder="Find a router"
          spellCheck={false}
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
      )}
      {ways.length === 0 && lacking.length === 0 && <p className="hint">No router here has this in its name.</p>}
      <ol aria-label="Paths">
        {ways.map((n) => {
          const path = of.paths[n];
          if (path === undefined || first === undefined) return null;
          const { route } = path;
          const users = routed.filter((r) => uses(r, n));
          const shared = users.filter((r) => r.paths > 1).length;
          const offers = users.filter((r) => (r.offers ?? 0) > 1).length;
          const second = fitting.filter((r) => r.path !== n && uses(r, n));
          const other = n === 0 ? "" : differs(first, path);
          return (
            <li key={route.id} aria-label={`Path ${n + 1}`}>
              {of.paths.length > 1 && <h4>{`${count(users.length)} of ${plural(routed.length, "router")}`}</h4>}
              <PathCell path={route.as_path} />
              <p className="way-facts">
                {route.local_pref !== undefined && (
                  <span>
                    Local preference <b>{route.local_pref}</b>
                  </span>
                )}
                {route.med !== undefined && (
                  <span>
                    MED <b>{route.med}</b>
                  </span>
                )}
                {route.labels.length > 0 && (
                  <span>
                    {route.encapsulation === "vxlan" ? "VNI" : "Label"} <b>{route.labels.join(", ")}</b>
                  </span>
                )}
              </p>
              {other !== "" && <p className="hint">Differs from the first in {other}</p>}
              {groups(
                fitting.filter((r) => r.path === n),
                (r) => r.exit,
              ).map(([e, list]) => {
                const exit = of.exits[e];
                const hop = hops(list.flatMap((r) => [r.next_hop, ...besides(r, n)]));
                return (
                  <div key={e} className="way-out">
                    {exit !== undefined && <p>{wayOut(exit, as)}</p>}
                    <Hop of={hop} />
                    <Names key={wanted} of={list} onSelect={onSelect} />
                  </div>
                );
              })}
              {second.length > 0 && (
                <div className="way-out">
                  <p>Shares traffic with another path</p>
                  <Hop of={hops(second.flatMap((r) => besides(r, n)))} />
                  <Names key={wanted} of={second} onSelect={onSelect} />
                </div>
              )}
              {shared > 0 && (
                <p className="hint">
                  {count(shared)} of them {shared === 1 ? "shares" : "share"} traffic over several paths
                </p>
              )}
              {offers > 0 && (
                <p className="hint">
                  {count(offers)} of them {offers === 1 ? "offers" : "offer"} several paths and{" "}
                  {offers === 1 ? "does not say which it uses" : "do not say which they use"}. This is the likely one.
                </p>
              )}
            </li>
          );
        })}
      </ol>
      {lacking.length > 0 && (
        <details open={wanted !== ""}>
          <summary>
            {plural(without.length, "router")} {without.length === 1 ? "has" : "have"} no route
          </summary>
          <Names key={wanted} of={lacking} onSelect={onSelect} />
        </details>
      )}
    </section>
  );
}
