import { QueryClient } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { Refresher } from "./live";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

/** Which queries load again when something changes. */
function stale(topics: string[], ...keys: string[][]): string[] {
  const client = new QueryClient();
  for (const k of keys) client.setQueryData(k, 1);
  const r = new Refresher(client);
  r.changed(topics);
  vi.advanceTimersByTime(20_000);
  r.stop();
  return keys.filter((k) => client.getQueryState(k)?.isInvalidated === true).map((k) => k.join(" "));
}

describe("what loads again", () => {
  test("the history of a route follows that route, not every other", () => {
    expect(stale(["routes"], ["versions", "x"], ["events", "x"])).toEqual(["events x"]);
    expect(stale(["watched"], ["versions", "x"])).toEqual(["versions x"]);
  });
  test("the chart of a search follows every route", () => {
    expect(stale(["routes"], ["matching", "x"])).toEqual(["matching x"]);
  });
  test("routes show the names of VRFs", () => {
    const keys = ["reach", "found", "routes", "events", "versions"].map((k) => [k]);
    expect(stale(["vrfs"], ...keys)).toEqual(keys.flat());
  });
});
