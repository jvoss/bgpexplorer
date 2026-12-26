import { useSyncExternalStore } from "react";
import { recall, store } from "./stored";

const listeners = new Set<() => void>();
const key = (label: string) => `columns:${label}`;

/** The columns of a table that somebody does not want to see, remembered in this browser. */
export function useHidden(label: string): [hidden: string[], toggle: (head: string) => void] {
  const kept = useSyncExternalStore(
    (f) => {
      listeners.add(f);
      return () => listeners.delete(f);
    },
    () => recall(key(label)) ?? "",
  );
  const hidden = kept === "" ? [] : kept.split("|");
  return [
    hidden,
    (head) => {
      const next = hidden.includes(head) ? hidden.filter((h) => h !== head) : [...hidden, head];
      store(key(label), next.length === 0 ? undefined : next.join("|"));
      for (const f of listeners) f();
    },
  ];
}
