import { keepPreviousData, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { useState, useSyncExternalStore } from "react";

export const SIZES = [25, 50, 100, 250] as const;
const KEY = "rows";
const listeners = new Set<() => void>();

function stored(): number {
  const n = Number(localStorage.getItem(KEY));
  return SIZES.find((s) => s === n) ?? SIZES[0];
}

/** How many rows a table shows. One choice holds for every table, and is remembered. */
export function useRowSize(): [size: number, set: (n: number) => void] {
  const size = useSyncExternalStore((f) => {
    listeners.add(f);
    return () => listeners.delete(f);
  }, stored);
  return [
    size,
    (n) => {
      localStorage.setItem(KEY, String(n));
      for (const f of listeners) f();
    },
  ];
}

export interface PageOf<T> {
  items: T[];
  /** Where the next page starts. Missing on the last one. */
  next: string | undefined;
  total?: number;
}

export interface Pages {
  first: number;
  shown: number;
  total: number | undefined;
  back: (() => void) | undefined;
  next: (() => void) | undefined;
}

interface Options {
  enabled?: boolean | ((of: { state: { data: unknown } }) => boolean);
  staleTime?: number;
}

/** Fetches a table one page at a time. A change of the key starts again at the first page. */
export function useServerPages<T, P extends PageOf<T> = PageOf<T>>(
  key: readonly unknown[],
  fetch: (cursor: string, limit: number) => Promise<P>,
  options: Options = {},
): [of: UseQueryResult<P>, pages: Pages] {
  const [size] = useRowSize();
  const about = JSON.stringify([key, size]);
  const [at, setAt] = useState({ about, cursors: [""] });
  const cursors = at.about === about ? at.cursors : [""];
  const cursor = cursors.at(-1) ?? "";
  const of = useQuery({
    queryKey: [...key, size, cursor],
    queryFn: () => fetch(cursor, size),
    placeholderData: keepPreviousData,
    ...options,
  });
  // What was on this page is gone, for example because routers recovered. An
  // empty page after the first one would say that there is nothing at all.
  if (cursors.length > 1 && !of.isPlaceholderData && of.data?.items.length === 0) {
    setAt({ about, cursors: cursors.slice(0, -1) });
  }
  const next = of.isPlaceholderData ? undefined : of.data?.next;
  return [
    of,
    {
      first: (cursors.length - 1) * size + 1,
      shown: of.data?.items.length ?? 0,
      total: of.data?.total,
      back: cursors.length > 1 ? () => setAt({ about, cursors: cursors.slice(0, -1) }) : undefined,
      next: next === undefined ? undefined : () => setAt({ about, cursors: [...cursors, next] }),
    },
  ];
}
