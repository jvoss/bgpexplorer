import type { Exit, Fleet } from "../../lib/api";
import { type Label, plainLabel } from "../../lib/asnames";
import { exitKey, exitName } from "../../lib/bgp";
import { count } from "../../lib/format";

const NONE: Exit = { kind: "no-route" };

/** Compares where routers sent the traffic with where they send it now. */
export function moved(then: Fleet, now: Fleet, as: Label = plainLabel): { text: string; exits: Map<string, string> } {
  const today = new Map(now.routers.map((r) => [r.router, now.exits[r.exit] ?? NONE]));
  const exits = new Map<string, string>();
  if (then.routers.length === 0) {
    const n = [...today.values()].filter((e) => e.kind !== "no-route").length;
    const text =
      n === 0 ? "Still no router has a route." : `${count(n)} of ${count(today.size)} routers have a route now.`;
    return { text, exits };
  }
  const ways = new Map<string, string>();
  for (const r of then.routers) {
    const from = then.exits[r.exit] ?? NONE;
    const to = today.get(r.router) ?? NONE;
    if (exitKey(from) === exitKey(to)) continue;
    exits.set(r.router, exitName(to, as));
    ways.set(
      `${exitKey(from)} ${exitKey(to)}`,
      to.kind === "no-route"
        ? "have no route now"
        : from.kind === "no-route"
          ? "have a route again"
          : exitName(from, as) === exitName(to, as)
            ? `reach ${exitName(to, as)} another way now`
            : `moved from ${exitName(from, as)} to ${exitName(to, as)}`,
    );
  }
  if (exits.size === 0) return { text: "Every router uses the same exit now.", exits };
  const what = new Set(ways.values());
  const [only] = what;
  return {
    text: `${count(exits.size)} of ${count(then.routers.length)} routers ${what.size === 1 && only !== undefined ? only : "use another exit now"}.`,
    exits,
  };
}
