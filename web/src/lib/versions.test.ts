import { describe, expect, test } from "vitest";
import { recording } from "../test/server";
import { some } from "../test/some";
import type { ListedRoute } from "./api";
import { counts, tagsOf, versions } from "./versions";

const one = some(recording<{ items: ListedRoute[] }>("GET /routes").items[0]);
const T = Date.parse("2026-01-01T00:00:00Z");
/** One event, some seconds after the start. */
const at = (s: number, more: Partial<ListedRoute> = {}): ListedRoute => ({
  ...one,
  id: String(s) + (more.router_name ?? "a"),
  time: new Date(T + s * 1000).toISOString(),
  kind: "announce",
  router_name: "a",
  peer_id: more.router_name ?? "a",
  ...more,
});
/** The server lists the newest first. */
const read = (...events: ListedRoute[]) => versions(events.toReversed());

describe("versions of a route", () => {
  test("name what differs from the one before", () => {
    const [change, first] = read(
      at(0, { as_path: "1 2", communities: ["1:1", "1:2"], med: 5 }),
      at(60, { as_path: "1 3", communities: ["1:2", "1:3"], med: 5 }),
    );
    expect(some(first).kind).toBe("first");
    expect(some(change)).toMatchObject({
      kind: "changed",
      lasted: 60_000,
      routers: ["a"],
      fields: [
        { name: "AS path", from: "1 2", to: "1 3" },
        { name: "Communities", gone: ["1:1"], came: ["1:3"] },
      ],
    });
  });
  test("tell of a route that went away and came back as another", () => {
    const [back, away] = read(
      at(0, { as_path: "1 2" }),
      at(30, { kind: "withdraw", as_path: "" }),
      at(90, { as_path: "1 3" }),
    );
    expect(some(away)).toMatchObject({ kind: "withdrawn", lasted: 30_000, fields: [] });
    expect(some(back)).toMatchObject({ kind: "back", lasted: 60_000, fields: [{ name: "AS path", from: "1 2" }] });
  });
  test("claim nothing about what was not loaded", () => {
    const [back, away] = read(at(0, { kind: "withdraw" }), at(5));
    expect(some(away)).toMatchObject({ kind: "withdrawn", lasted: undefined });
    expect(some(back)).toMatchObject({ kind: "back", fields: [], known: false });
  });
  test("say when a route was sent again, and nothing differs", () => {
    expect(read(at(0), at(9)).map((v) => v.kind)).toEqual(["again", "first"]);
  });
  test("join routers that did the same within ten seconds", () => {
    const pair = (s: number, r: string, more = {}) => at(s, { router_name: r, ...more });
    const list = read(
      pair(0, "a"),
      pair(1, "b"),
      pair(100, "a", { med: 9 }),
      pair(108, "b", { med: 9 }),
      pair(109, "c", { med: 9 }),
      pair(200, "a", { med: 1 }),
      pair(215, "b", { med: 1 }),
      pair(216, "c", { med: 2 }),
    );
    expect(list.map((v) => [v.kind, v.routers.join()])).toEqual([
      ["changed", "c"],
      ["changed", "b"],
      ["changed", "a"],
      ["first", "c"],
      ["changed", "b,a"],
      ["first", "b,a"],
    ]);
  });
  test("keep the views of one router apart", () => {
    const list = read(at(0, { path_id: 1, med: 1 }), at(1, { path_id: 2, med: 2 }), at(50, { path_id: 1, med: 3 }));
    expect(some(list[0]).fields).toEqual([{ name: "MED", from: "1", to: "3" }]);
  });
  test("of what a neighbor sent and of what a router chose are not one change", () => {
    const sent = { source: "bmp", rib: "adj-in-pre", peer_as: 174, peer_address: "10.0.0.9" } as const;
    const list = read(at(0, { ...sent, med: 1 }), at(0, { med: 1 }), at(60, { ...sent, med: 2 }), at(61, { med: 2 }));
    expect(list.filter((v) => v.kind === "changed")).toHaveLength(2);
  });
  test("are counted by what differs", () => {
    const list = read(at(0, { med: 1 }), at(20, { med: 2 }), at(40, { med: 3 }), at(60, { kind: "withdraw" }));
    expect(counts(list)).toEqual([
      ["MED", 2],
      ["Withdrawn", 1],
    ]);
    expect(tagsOf(some(list[0]))).toEqual(["Withdrawn"]);
  });
});
