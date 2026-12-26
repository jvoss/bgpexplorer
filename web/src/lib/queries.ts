import { call, client } from "./api";

export const overviewQuery = {
  queryKey: ["overview"],
  queryFn: () => call(client.GET("/api/v1/overview")),
} as const;

export const kindsQuery = {
  queryKey: ["anomaly-kinds"],
  queryFn: () => call(client.GET("/api/v1/anomalies/kinds")),
} as const;

export const scopeQuery = {
  queryKey: ["anomaly-scope"],
  queryFn: () => call(client.GET("/api/v1/anomalies/scope")),
} as const;

export const monitorsQuery = {
  queryKey: ["monitors"],
  queryFn: () => call(client.GET("/api/v1/monitors")),
} as const;

export const sourcesQuery = {
  queryKey: ["sources"],
  queryFn: () => call(client.GET("/api/v1/sources")),
} as const;

/** Who asks to join, for administrators only. */
export const joiningQuery = {
  queryKey: ["joining"],
  queryFn: () => call(client.GET("/api/v1/collector-joining")),
} as const;

export const collectorsQuery = {
  queryKey: ["collectors"],
  queryFn: () => call(client.GET("/api/v1/collectors")),
} as const;
