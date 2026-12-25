import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext, useEffect, useState } from "react";
import { type FeedState, follow } from "./feed";

type Topic =
  | "routes"
  | "watched"
  | "network"
  | "anomalies"
  | "vrfs"
  | "alerts"
  | "collectors"
  | "joining"
  | "names"
  | "lookups"
  | "public"
  | "health";

/**
 * What each query depends on, and how often it may reload at most, in
 * milliseconds. The key is the first part of the query key.
 */
const USES: Record<string, Partial<Record<Topic, number>>> = {
  reach: { watched: 1_000, network: 2_000, health: 0 },
  router: { watched: 1_000, network: 2_000, health: 0 },
  compare: { watched: 1_000, network: 2_000, health: 0 },
  detail: { watched: 1_000, health: 0 },
  history: { watched: 1_000, health: 0 },
  vpns: { watched: 3_000, vrfs: 0, health: 0 },
  routes: { routes: 3_000, health: 0 },
  found: { routes: 3_000, health: 0 },
  count: { routes: 5_000, health: 0 },
  events: { routes: 1_000, health: 0 },
  overview: { routes: 5_000, network: 1_000, anomalies: 500, vrfs: 1_000, health: 0 },
  peers: { network: 1_000, routes: 20_000, health: 0 },
  collectors: { network: 1_000, collectors: 0 },
  joining: { joining: 0 },
  neighbors: { collectors: 0, network: 2_000 },
  locations: { collectors: 0 },
  "peer-events": { network: 1_000 },
  anomalies: { anomalies: 500 },
  vrf: { routes: 10_000, vrfs: 0, health: 0 },
  vrfs: { vrfs: 0 },
  topology: { vrfs: 0 },
  targets: { routes: 30_000, vrfs: 0, health: 0 },
  target: { vrfs: 0, health: 0 },
  churn: { routes: 15_000, health: 0 },
  sizes: { routes: 30_000, health: 0 },
  flapping: { routes: 30_000, health: 0 },
  egress: { routes: 60_000, network: 5_000, health: 0 },
  "as-name": { names: 0 },
  "own-names": { names: 0 },
  community: { names: 0 },
  "own-communities": { names: 0 },
  "own-prefixes": { routes: 60_000, names: 0, health: 0 },
  neighborhood: { routes: 60_000, names: 0, health: 0 },
  "what-if": { routes: 60_000, network: 10_000, health: 0 },
  candidates: { lookups: 0, names: 0 },
  maintenance: { alerts: 500 },
  "anomaly-kinds": { anomalies: 1_000 },
  distribution: { routes: 30_000, health: 0 },
  rules: { alerts: 500 },
  "alert-log": { alerts: 500 },
  monitors: { anomalies: 1_000 },
  "monitor-values": { anomalies: 60_000 },
  "monitor-updates": { public: 2_000 },
  sources: { lookups: 0 },
  outside: { lookups: 0 },
  netbox: { lookups: 0 },
  "netbox-places": { lookups: 0, network: 5000 },
  "netbox-address": { lookups: 0 },
  "netbox-prefixes": { lookups: 0 },
  destinations: { alerts: 500 },
};

/** Reloads the queries on the page when what they show has changed. */
export class Refresher {
  private last = new Map<string, number>();
  private due = new Map<string, { at: number; timer: number }>();
  constructor(private readonly client: QueryClient) {}

  changed(topics: readonly string[]): void {
    for (const [root, uses] of Object.entries(USES)) {
      const waits = topics.flatMap((t) => uses[t as Topic] ?? []);
      if (waits.length > 0) this.plan(root, Math.min(...waits));
    }
  }

  all(): void {
    for (const root of Object.keys(USES)) this.plan(root, 0);
  }

  stop(): void {
    for (const { timer } of this.due.values()) window.clearTimeout(timer);
    this.due.clear();
  }

  private plan(root: string, every: number): void {
    const now = Date.now();
    const at = Math.max(now, (this.last.get(root) ?? 0) + every);
    const planned = this.due.get(root);
    if (planned !== undefined && planned.at <= at) return;
    if (planned !== undefined) window.clearTimeout(planned.timer);
    const timer = window.setTimeout(() => {
      this.due.delete(root);
      this.last.set(root, Date.now());
      // The past does not change.
      void this.client.invalidateQueries({ predicate: (q) => q.queryKey[0] === root && q.meta?.["past"] !== true });
    }, at - now);
    this.due.set(root, { at, timer });
  }
}

interface Live {
  state: FeedState;
  /** Route changes per second in the whole network, over the last ten seconds. */
  rate: number;
}

const Context = createContext<Live>({ state: "live", rate: 0 });
export const useLive = (): Live => useContext(Context);

const WINDOW = 10_000;

/** Keeps everything below it current. `watch` is the destination on the page. */
export function LiveProvider({ watch, children }: { watch: string; children: ReactNode }) {
  const client = useQueryClient();
  const [state, setState] = useState<FeedState>("live");
  const [rate, setRate] = useState(0);
  useEffect(() => {
    const refresh = new Refresher(client);
    let seen: { at: number; routes: number }[] = [];
    const measure = () => {
      const from = Date.now() - WINDOW;
      seen = seen.filter((s) => s.at > from);
      setRate(seen.reduce((n, s) => n + s.routes, 0) / (WINDOW / 1000));
    };
    const timer = window.setInterval(measure, 2_000);
    const stop = follow(watch, {
      state: setState,
      open: (again) => (again ? refresh.all() : refresh.changed(["watched"])),
      refused: () => void client.invalidateQueries({ queryKey: ["me"] }),
      change: (c) => {
        if (c.routes > 0) seen.push({ at: Date.now(), routes: c.routes });
        if (c.topics.includes("resync")) refresh.all();
        else refresh.changed(c.watched ? [...c.topics, "watched"] : c.topics);
      },
    });
    return () => {
      window.clearInterval(timer);
      stop();
      refresh.stop();
    };
  }, [client, watch]);
  return <Context value={{ state, rate }}>{children}</Context>;
}

/** Options for a query that can show the past: it stays as it was, and is not reloaded. */
export const timed = (at: string | undefined) =>
  at === undefined ? {} : ({ meta: { past: true }, staleTime: Infinity } as const);
