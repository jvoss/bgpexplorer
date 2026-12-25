import { useQuery } from "@tanstack/react-query";
import { call, client, type Me } from "./api";

export const meQuery = {
  queryKey: ["me"],
  queryFn: () => call(client.GET("/api/v1/auth/me")),
  staleTime: 60_000,
  retry: false,
} as const;

const RANK: Record<Me["role"], number> = { viewer: 0, operator: 1, admin: 2 };

/** Tells whether the signed-in account may act as a role. The server decides in the end. */
export function useCan(role: Me["role"]): boolean {
  const { data } = useQuery(meQuery);
  return data !== undefined && RANK[data.role] >= RANK[role];
}
