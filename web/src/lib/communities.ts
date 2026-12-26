import { useQuery } from "@tanstack/react-query";
import { call, client } from "./api";
import { communityHelp } from "./bgp";
import { useAccess } from "./session";

type Waiting = { done: (text: string) => void; fail: (e: unknown) => void }[];
let waiting = new Map<string, Waiting>();

/** A page asks for many communities one by one. They travel in one request. */
async function flush(): Promise<void> {
  const batch = [...waiting];
  waiting = new Map();
  for (let i = 0; i < batch.length; i += 200) {
    const part = batch.slice(i, i + 200);
    try {
      const r = await call(
        client.GET("/api/v1/communities", { params: { query: { community: part.map(([c]) => c) } } }),
      );
      const found = new Map(r.items.map((x) => [x.community, x.text]));
      for (const [c, ws] of part) for (const w of ws) w.done(found.get(c) ?? "");
    } catch (e) {
      for (const [, ws] of part) for (const w of ws) w.fail(e);
    }
  }
}

function load(community: string): Promise<string> {
  return new Promise((done, fail) => {
    if (waiting.size === 0) setTimeout(() => void flush(), 5);
    waiting.set(community, [...(waiting.get(community) ?? []), { done, fail }]);
  });
}

/** Says what a community means: what you wrote, else what the standards or the public list say. */
export function useCommunity(community: string): string {
  const { communities } = useAccess();
  const { data } = useQuery({
    queryKey: ["community", community],
    queryFn: () => load(community),
    staleTime: Infinity,
    enabled: communities && /^\d+(:\d+){1,2}$/.test(community),
  });
  return (data === "" ? undefined : data) ?? communityHelp(community) ?? "";
}
