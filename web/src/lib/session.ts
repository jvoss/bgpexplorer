import { queryOptions, useQuery } from "@tanstack/react-query";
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
}

/** What to offer. The server decides in the end. */
export function useAccess(): Access {
  const { data } = useQuery(meQuery);
  const guest = data?.role === "guest";
  const limits = data?.limits;
  if (limits === undefined) return { full: true, guest, global: true, vrfs: [], search: true, history: true };
  return { full: false, guest, ...limits };
}

/** Leads to sign-in from pages that are open to guests. */
export const SIGN_IN = "/?signin=now";

export const signInReason = (): string | null => new URLSearchParams(window.location.search).get("signin");
