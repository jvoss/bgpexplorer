import createClient from "openapi-fetch";
import type { components, paths } from "../gen/api";

type Schemas = components["schemas"];
export type Route = Schemas["Route"];
export type View = Schemas["View"];
export type Exit = Schemas["Exit"] & {
  /** Set when exits are grouped by the router they are on: where each of them goes. */
  leaves?: Schemas["Exit"][];
};
export type Fleet = Omit<Schemas["FleetOut"], "exits"> & { exits: Place[] };
export type Summary = Schemas["Summary"];
export type Place = Schemas["Place"] & Pick<Exit, "leaves">;
export type Mark = Schemas["Mark"];
export type Moment = Schemas["Moment"];
export type Difference = Schemas["Change"];
export type Found = Schemas["ListedDestination"];
export type ListedRoute = Schemas["ListedRoute"];
export type Destination = Schemas["Destination"];
export type Anomaly = Schemas["Anomaly"];
export type Peer = Schemas["PeerInfo"];
export type VRF = Schemas["VRF"];
export type ReportedVRF = Schemas["OpenVRF"];
export type VRFInput = Schemas["VRFInput"];
export type Suggestion = Schemas["Suggestion"];
export type Neighbor = Schemas["NeighborInfo"];
export type NeighborInput = Schemas["NeighborInput"];
export type Location = Schemas["Location"];
export type Collector = Schemas["CollectorInfo"];
export type RouterInfo = Schemas["RouterInfo"];
export type EgressShare = Schemas["EgressShare"];
export type VersionInfo = Schemas["VersionInfo"];
export type PeerEvent = Schemas["PeerEvent"];
export type CollectorInput = Schemas["CollectorInput"];
export type Joining = Schemas["JoiningOut"];
export type CollectorKey = Schemas["CollectorKey"];
export type Monitor = Schemas["Monitor"];
export type MonitorInput = Schemas["MonitorInput"];
export type MonitorConfig = Schemas["MonitorConfig"];
export type SourceAnswer = Schemas["SourceAnswer"];
export type Sources = Schemas["SourcesOut"];
export type AlertLogEntry = Schemas["AlertLogEntry"];
export type ASName = Schemas["ASName"];
export type CommunityName = Schemas["CommunityName"];
export type Maintenance = Schemas["Maintenance"];
export type OwnPrefix = Schemas["OwnPrefix"];
export type Neighborhood = Schemas["NeighborUse"];
export type PeeringCandidate = Schemas["PeeringCandidate"];
export type ASRange = Schemas["ASRange"];
export type KindInfo = Schemas["KindInfo"];
export type AnomalyScope = Schemas["ScopeInfo"];
export type Me = Schemas["Me"];
export type Person = Schemas["Person"];
export type Group = Schemas["Group"];
export type APIKey = Schemas["APIKey"];
export type AuditEntry = Schemas["AuditEntry"];
export type NetBoxSettings = Schemas["NetBoxOut"];
export type RouterLocation = Schemas["RouterLocation"];
export type NetBoxInput = Schemas["NetBoxInput"];
export type NetBoxAddress = Schemas["NetBoxAddress"];
export type NetBoxPrefix = Schemas["NetBoxPrefix"];
export type AccessRule = Schemas["AccessRule"];
export type AccessRuleInput = Schemas["AccessRuleInput"];
export type Rule = Schemas["AlertRule"];
export type RuleInput = Schemas["RuleInput"];
export type AlertDestination = Schemas["AlertDestination"];
export type Topology = Schemas["TopologyOut"];

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

// The base is absolute because Request rejects relative URLs outside browsers.
export const client = createClient<paths>({
  baseUrl: window.location.origin,
  fetch: (request: Request) => globalThis.fetch(request),
  // The server reads lists separated by commas. Of one that repeats its name, it would see the first value only.
  querySerializer: { array: { style: "form", explode: false } },
});

type Reply<T> = Promise<{ data?: T; error?: unknown; response: Response }>;

function explain(error: unknown, status: number): string {
  const e = error as { detail?: string; errors?: { message?: string; location?: string }[] } | undefined;
  const first = e?.errors?.[0]?.message;
  if (first !== undefined) return first;
  if (e?.detail !== undefined) return e.detail;
  return status >= 500 ? "The server could not answer. Try again in a moment." : `The request failed (${status}).`;
}

/** Returns the body of a reply, or throws an ApiError that can be shown. */
export async function call<T>(reply: Reply<T>): Promise<T> {
  let r: Awaited<Reply<T>>;
  try {
    r = await reply;
  } catch {
    throw new ApiError(0, "The server cannot be reached. Check your connection.");
  }
  if (!r.response.ok) throw new ApiError(r.response.status, explain(r.error, r.response.status));
  return r.data as T;
}

/** Copies an object without some of its keys. */
export function without<T extends object, K extends keyof T>(o: T, ...keys: K[]): Omit<T, K> {
  return Object.fromEntries(Object.entries(o).filter(([k]) => !keys.includes(k as K))) as Omit<T, K>;
}

/** Drops undefined and empty values, which the API would reject or misread. */
export function query<T extends Record<string, unknown>>(q: T): { [K in keyof T]?: NonNullable<T[K]> } {
  return Object.fromEntries(Object.entries(q).filter(([, v]) => v !== undefined && v !== "")) as {
    [K in keyof T]?: NonNullable<T[K]>;
  };
}
