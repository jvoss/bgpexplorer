import { useState } from "react";
import type { Exit } from "../lib/api";
import { exitKey } from "../lib/bgp";

const SLOTS = 6;

/** Keeps each exit's color while routes move, so that a change is seen as one. */
export function useExitColors(exits: Exit[]): (e: Exit) => string {
  const [slots, setSlots] = useState<ReadonlyMap<string, number>>(new Map());
  const wanted = exits.filter((e) => e.kind !== "no-route").map(exitKey);
  const missing = wanted.filter((k) => !slots.has(k));
  if (missing.length > 0) {
    const next = new Map([...slots].filter(([k]) => slots.size < SLOTS || wanted.includes(k)));
    const used = new Set(next.values());
    for (const k of missing) {
      let slot = 1;
      while (used.has(slot)) slot++;
      used.add(slot);
      next.set(k, slot);
    }
    setSlots(next);
  }
  return (e) => {
    if (e.kind === "no-route") return "var(--line)";
    const slot = slots.get(exitKey(e));
    return slot === undefined || slot > SLOTS ? "var(--strand-other)" : `var(--strand-${slot})`;
  };
}
