import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { call, client } from "./api";
import { useAccess } from "./session";

/** What the server takes in one request. */
const MOST = 200;
const plain = (address: string): string => address.replace(/^::ffff:/, "");

/** Names what next hops belong to, as far as the sessions tell. */
export function useOwners(addresses: string[]): (address: string) => string | undefined {
  const { full } = useAccess();
  const wanted = [...new Set(addresses.map(plain))].filter((a) => a !== "").toSorted();
  const found = useQuery({
    queryKey: ["routers-of", wanted],
    queryFn: async () => {
      const parts = Array.from({ length: Math.ceil(wanted.length / MOST) }, (_, i) =>
        wanted.slice(i * MOST, (i + 1) * MOST),
      );
      const lists = await Promise.all(
        parts.map((address) => call(client.GET("/api/v1/routers/owners", { params: { query: { address } } }))),
      );
      return lists.flatMap((l) => l.items);
    },
    enabled: full && wanted.length > 0,
    placeholderData: keepPreviousData,
    staleTime: 60_000,
  });
  const names = new Map(
    (found.data ?? []).map((o) => [
      o.address,
      o.neighbor_as === undefined ? `Belongs to ${o.router}` : `AS${o.neighbor_as}, neighbor of ${o.router}`,
    ]),
  );
  return (address) => names.get(plain(address));
}
