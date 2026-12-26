import { vi } from "vitest";

/** Stands in for matchMedia, which jsdom lacks. Nothing matches until a test says so. */
let matching = new Set<string>();
let watchers = new Set<() => void>();

export function media(query: string, matches = true): void {
  if (matches) matching.add(query);
  else matching.delete(query);
  for (const w of watchers) w();
}

export function resetMedia(): void {
  matching = new Set();
  watchers = new Set();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() {
      return matching.has(query);
    },
    addEventListener: (_: string, w: () => void) => watchers.add(w),
    removeEventListener: (_: string, w: () => void) => watchers.delete(w),
  }));
}
