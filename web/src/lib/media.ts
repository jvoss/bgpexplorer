import { useSyncExternalStore } from "react";

/** Whether the window matches a media query, and follows when that changes. */
export const useMedia = (query: string): boolean =>
  useSyncExternalStore(
    (f) => {
      const m = window.matchMedia(query);
      m.addEventListener("change", f);
      return () => m.removeEventListener("change", f);
    },
    () => window.matchMedia(query).matches,
  );

/** The menu lies over the page. The stylesheet uses the same width. */
export const NARROW = "(max-width: 64rem)";
/** Too narrow for tables. The stylesheet uses the same width. */
export const PHONE = "(max-width: 48rem)";
