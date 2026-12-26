import { useSyncExternalStore } from "react";
import { recall, store } from "./stored";

export type Appearance = "system" | "light" | "dark";
const KEY = "appearance";
const DARK = "(prefers-color-scheme: dark)";
const listeners = new Set<() => void>();
let chosen: Appearance = "system";

function put(a: Appearance): void {
  chosen = a;
  document.documentElement.style.colorScheme = a === "system" ? "light dark" : a;
}

/** Call it before the first paint. */
export function startAppearance(): void {
  const a = recall(KEY);
  put(a === "light" || a === "dark" ? a : "system");
}

function choose(a: Appearance): void {
  put(a);
  store(KEY, a);
  for (const f of listeners) f();
}

const watch = (f: () => void) => {
  const system = window.matchMedia(DARK);
  listeners.add(f);
  system.addEventListener("change", f);
  return () => {
    listeners.delete(f);
    system.removeEventListener("change", f);
  };
};

/** What was chosen, how to choose, and whether the page is dark now. */
export function useAppearance(): [Appearance, (a: Appearance) => void, dark: boolean] {
  const a = useSyncExternalStore(watch, () => chosen);
  const system = useSyncExternalStore(watch, () => window.matchMedia(DARK).matches);
  return [a, choose, a === "system" ? system : a === "dark"];
}
