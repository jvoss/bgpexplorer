import { call, client } from "./api";

export const overviewQuery = {
  queryKey: ["overview"],
  queryFn: () => call(client.GET("/api/v1/overview")),
} as const;

export const kindsQuery = {
  queryKey: ["anomaly-kinds"],
  queryFn: () => call(client.GET("/api/v1/anomalies/kinds")),
} as const;

export const collectorsQuery = {
  queryKey: ["collectors"],
  queryFn: () => call(client.GET("/api/v1/collectors")),
} as const;

export const peersQuery = {
  queryKey: ["peers"],
  queryFn: () => call(client.GET("/api/v1/peers")),
} as const;
