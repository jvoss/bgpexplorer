import { useQueries, useQuery } from "@tanstack/react-query";
import { type ASName, call, client } from "./api";

type Waiting = { done: (n: ASName) => void; fail: (e: unknown) => void }[];
let waiting = new Map<number, Waiting>();

/** A page asks for many names one by one. They travel in one request. */
async function flush(): Promise<void> {
  const batch = [...waiting];
  waiting = new Map();
  for (let i = 0; i < batch.length; i += 200) {
    const part = batch.slice(i, i + 200);
    try {
      const r = await call(client.GET("/api/v1/as-names", { params: { query: { asn: part.map(([n]) => n) } } }));
      const found = new Map(r.items.map((x) => [x.asn, x]));
      for (const [n, ws] of part) for (const w of ws) w.done(found.get(n) ?? { asn: n, name: "", source: "none" });
    } catch (e) {
      for (const [, ws] of part) for (const w of ws) w.fail(e);
    }
  }
}

function load(asn: number): Promise<ASName> {
  return new Promise((done, fail) => {
    if (waiting.size === 0) setTimeout(() => void flush(), 5);
    waiting.set(asn, [...(waiting.get(asn) ?? []), { done, fail }]);
  });
}

const nameQuery = (asn: number) => ({
  queryKey: ["as-name", asn],
  queryFn: () => load(asn),
  staleTime: Infinity,
  enabled: asn > 0,
});

/** Public names read like "CLOUDFLARENET - Cloudflare, Inc., US". The first part is enough in passing. */
export const brief = (n: ASName | undefined): string =>
  n === undefined ? "" : n.source === "public" ? n.name.replace(/, [A-Z]{2}$/, "").replace(/ - .*$/, "") : n.name;

export function useASName(asn: number): ASName | undefined {
  return useQuery(nameQuery(asn)).data;
}

export const useASNames = (asns: number[]): (ASName | undefined)[] =>
  useQueries({ queries: asns.map(nameQuery) }).map((q) => q.data);

export type Label = (asn: number) => string;
export const plainLabel: Label = (asn) => `AS${asn}`;

/** Returns a function that writes AS numbers with their names, for use inside sentences. */
export function useASLabels(asns: number[]): Label {
  const wanted = [...new Set(asns)].filter((n) => n > 0);
  const found = useQueries({ queries: wanted.map(nameQuery) });
  const names = new Map(wanted.map((n, i) => [n, brief(found[i]?.data)]));
  return (asn) => {
    const name = names.get(asn) ?? "";
    return name === "" ? `AS${asn}` : `${name} (AS${asn})`;
  };
}
