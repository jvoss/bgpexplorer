import { queryOptions, useQuery } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { ApiError, call, client, type Me } from "./api";

export const meQuery = queryOptions({
  queryKey: ["me"],
  queryFn: () => call(client.GET("/api/v1/auth/me")),
  staleTime: 60_000,
  retry: false,
  // Signing in cannot be pushed, so an outage is waited for here.
  refetchInterval: (q) => (q.state.error instanceof ApiError && q.state.error.status !== 401 ? 5_000 : false),
});

const RANK: Record<Me["role"], number> = { guest: -1, limited: -1, viewer: 0, operator: 1, admin: 2 };

/** Tells whether the signed-in account may act as a role. The server decides in the end. */
export function useCan(role: Me["role"]): boolean {
  const { data } = useQuery(meQuery);
  return data !== undefined && RANK[data.role] >= RANK[role];
}

export interface Access {
  /** Sees every page. Others see only what an access rule opens. */
  full: boolean;
  guest: boolean;
  global: boolean;
  vrfs: string[];
  search: boolean;
  history: boolean;
  communities: boolean;
  /** Learns how many routes change in what is open. */
  rate: boolean;
  /** What of the API is open. Everything when left out. */
  operations?: string[] | undefined;
}

/** What to offer. The server decides in the end. */
export function useAccess(): Access {
  const { data } = useQuery(meQuery);
  const guest = data?.role === "guest";
  const limits = data?.limits;
  if (limits === undefined)
    return { full: true, guest, global: true, vrfs: [], search: true, history: true, communities: true, rate: true };
  return { full: false, guest, ...limits, operations: data?.operations ?? [] };
}

// Single sign-on that fails comes back with the reason in the address. It is
// taken out at once: an address that somebody reloads, bookmarks or completes
// has to open the site, not the sign-in page.
function returned(): string | null {
  const url = new URL(window.location.href);
  const reason = url.searchParams.get("signin");
  if (reason === null) return null;
  url.searchParams.delete("signin");
  window.history.replaceState(null, "", url);
  return reason === "now" ? null : reason;
}

let asked = returned();
const watchers = new Set<() => void>();

/** Opens sign-in on pages that guests can see, or with null goes back to them. */
export function askToSignIn(reason: string | null = "now"): void {
  asked = reason;
  for (const w of watchers) w();
}

/** Why sign-in shows, or null when nobody asked for it. */
export const useSignIn = (): string | null =>
  useSyncExternalStore(
    (w) => {
      watchers.add(w);
      return () => watchers.delete(w);
    },
    () => asked,
  );
