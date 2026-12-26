import { expect, test } from "vitest";
import { recording } from "../test/server";
import { some } from "../test/some";
import type { ListedRoute, VersionInfo } from "./api";
import { counts, read, tagsOf } from "./versions";

const one = some(recording<{ items: ListedRoute[] }>("GET /routes").items[0]);
const version = (kind: VersionInfo["kind"], after: Partial<ListedRoute>, before?: Partial<ListedRoute>) =>
  read({
    id: "1",
    time: one.time,
    began: one.time,
    kind,
    routers: 1,
    router_names: ["a"],
    changes: 1,
    route: { ...one, ...after },
    ...(before !== undefined && { before: { ...one, ...before } }),
  });

test("a version names what differs from the one before", () => {
  expect(
    version("changed", { as_path: "1 3", communities: ["1:2", "1:3"] }, { as_path: "1 2", communities: ["1:1", "1:2"] })
      .fields,
  ).toMatchObject([
    { name: "AS path", from: "1 2", to: "1 3" },
    { name: "Communities", gone: ["1:1"], came: ["1:3"] },
  ]);
  expect(version("first", {}).fields).toEqual([]);
  expect(version("withdrawn", { as_path: "" }, { as_path: "1 2" }).fields).toEqual([]);
});

test("versions are counted by what differs", () => {
  const list = [
    version("withdrawn", {}),
    version("changed", { med: 3 }, { med: 2 }),
    version("changed", { med: 2 }, { med: 1 }),
  ];
  expect(counts(list)).toEqual([
    ["MED", 2],
    ["Withdrawn", 1],
  ]);
  expect(tagsOf(some(list[0]))).toEqual(["Withdrawn"]);
});
