import { expect, test } from "vitest";
import { add, drop, runs, setTable, tableOf } from "./terms";

test("terms are taken away and added", () => {
  expect(drop('vrf:"a b" AS1 AS1', 1)).toBe('vrf:"a b" AS1');
  expect(drop("AS1", 0)).toBe("");
  expect(add("AS1", " vrf:RED ")).toBe("AS1 vrf:RED");
  expect(add("", "AS1")).toBe("AS1");
  expect(add("AS1 vrf:RED", "vrf:RED")).toBe("AS1 vrf:RED");
  expect(add("AS1", "")).toBe("AS1");
});
test("a search names one routing table", () => {
  expect(setTable("table:global AS1", "vpn")).toBe("AS1 table:vpn");
  expect(setTable("AS1 TABLE:global", undefined)).toBe("AS1");
  expect(setTable("", "global")).toBe("table:global");
  expect(tableOf("table:evpn")).toBeUndefined();
  expect(tableOf("AS1 Table:VPN")).toBe("vpn");
  expect(tableOf("AS1")).toBeUndefined();
});
test("a path is read as networks with their repeats", () => {
  expect(runs("174 64496 64496 64496")).toEqual([
    { text: "174", times: 1 },
    { text: "64496", times: 3 },
  ]);
  expect(runs("174 {1 2} (65001 65002)").map((r) => r.text)).toEqual(["174", "{1 2}", "(65001 65002)"]);
  expect(runs("")).toEqual([]);
});
