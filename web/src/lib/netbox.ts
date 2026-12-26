import { queryOptions, useQuery } from "@tanstack/react-query";
import { call, client, type NetBoxAddress } from "./api";
import { useAccess } from "./session";

export const netboxQuery = queryOptions({
  queryKey: ["netbox"],
  queryFn: () => call(client.GET("/api/v1/netbox")),
  staleTime: 60_000,
});

type Waiting = { done: (a: NetBoxAddress[]) => void; fail: (e: unknown) => void }[];
let waiting = new Map<string, Waiting>();

/** A page asks for many addresses one by one. They travel in one request. */
async function flush(): Promise<void> {
  const batch = [...waiting];
  waiting = new Map();
  for (let i = 0; i < batch.length; i += 100) {
    const part = batch.slice(i, i + 100);
    try {
      const r = await call(
        client.GET("/api/v1/netbox/addresses", {
          params: { query: { address: part.map(([a]) => a) } },
          // The one list that repeats its name.
          querySerializer: { array: { style: "form", explode: true } },
        }),
      );
      const found = Map.groupBy(r.items, (x) => x.address);
      for (const [a, ws] of part) for (const w of ws) w.done(found.get(a) ?? []);
    } catch (e) {
      for (const [, ws] of part) for (const w of ws) w.fail(e);
    }
  }
}

const load = (address: string): Promise<NetBoxAddress[]> =>
  new Promise((done, fail) => {
    if (waiting.size === 0) setTimeout(() => void flush(), 5);
    waiting.set(address, [...(waiting.get(address) ?? []), { done, fail }]);
  });

/** Whether NetBox is in use, for people who may see what it says. */
export function useNetBox(): boolean {
  const { full } = useAccess();
  return useQuery({ ...netboxQuery, enabled: full }).data?.enabled === true;
}

/** What NetBox knows about an address. Routers use the global table, so an entry without a VRF comes first. */
export function useNetBoxAddress(address: string | undefined): NetBoxAddress | undefined {
  const on = useNetBox();
  const found = useQuery({
    queryKey: ["netbox-address", address],
    queryFn: () => load(address ?? ""),
    enabled: on && address !== undefined && address !== "",
    staleTime: 600_000,
    retry: false,
  });
  return found.data?.find((a) => a.vrf === undefined) ?? found.data?.[0];
}

/** Names the owner of an address in a few words. */
export const owner = (a: NetBoxAddress): string =>
  a.device !== undefined ? [a.device, a.interface].filter(Boolean).join(" ") : (a.dns_name ?? a.description ?? "");
