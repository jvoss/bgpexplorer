import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Found, ListedRoute } from "../lib/api";
import { as, open, press } from "../test/page";
import { on, recording, sent } from "../test/server";
import { some } from "../test/some";
import { compareRows } from "./Tray";

const found = some(recording<{ items: Found[] }>("GET /routes/destinations").items[0]);
const path = some(recording<{ items: ListedRoute[] }>("GET /routes").items[0]);
const verdicts = (rows: (Found | ListedRoute)[]) =>
  Object.fromEntries(compareRows(rows).map((r) => [r.name, r.verdict]));

describe("fields side by side", () => {
  const whole = { ...found, next_hops: ["10.0.0.1"], next_hop_count: 1, as_paths: ["1 2"], as_path_count: 1 };
  test("are the same or different", () => {
    expect(verdicts([whole, { ...whole, nlri: "9.9.9.0/24" }])).toEqual({
      "Routing table": "same",
      Distinguisher: "same",
      "Origin AS": "same",
      "AS paths": "same",
      "Next hops": "same",
      Routers: "same",
      Changed: "same",
    });
    const other = verdicts([whole, { ...whole, next_hops: ["10.0.0.2"], routers: 1, rd: "1:1", family: "vpnv4" }]);
    expect(other).toMatchObject({
      "Next hops": "different",
      Routers: "different",
      Distinguisher: "different",
      "Routing table": "different",
      "AS paths": "same",
    });
  });
  test("are never called the same when some of them are missing", () => {
    const hops = ["10.0.0.1", "10.0.0.2", "10.0.0.3"];
    const cut = { ...whole, next_hops: hops, next_hop_count: 5 };
    expect(verdicts([cut, cut])["Next hops"]).toBe("partial");
    expect(verdicts([cut, { ...whole, next_hops: hops, next_hop_count: 3 }])["Next hops"]).toBe("different");
    expect(compareRows([cut, cut]).find((r) => r.name === "Next hops")?.values[0]).toBe(
      "10.0.0.1, 10.0.0.2, 10.0.0.3 and 2 more",
    );
    const vrfs = { ...whole, family: "vpnv4", rd: "1:1", vrfs: ["a", "b", "c"], vrf_count: 9 };
    expect(verdicts([vrfs, vrfs])["Routing table"]).toBe("partial");
    const reported = { ...whole, global: false, peer_rds: ["1:1", "1:2", "1:3"] };
    expect(verdicts([reported, reported])).toMatchObject({ Distinguisher: "partial" });
  });
  test("of paths have more to compare", () => {
    const other = { ...path, local_pref: 7, med: 3, communities: ["1:1"], router_name: "x" };
    expect(verdicts([path, path, other])).toMatchObject({
      Router: "different",
      "Next hop": "same",
      "AS path": "same",
      "Local preference": "different",
      MED: "different",
      Communities: "different",
      Origin: "same",
    });
  });
});

describe("the tray", () => {
  const tick = (n: number) => some(screen.getAllByRole("checkbox", { name: /^Compare / })[n]);
  const tray = () => screen.queryByRole("region", { name: "Compare" });
  const five = () =>
    on("GET /routes/destinations", {
      items: Array.from({ length: 5 }, (_, i) => ({ ...found, nlri: `20.${i}.0.0/16`, routers: i })),
    });
  test("compares two to four rows without asking the server", async () => {
    five();
    const { user, router } = await open("/search?q=AS174");
    expect(tray()).toBeNull();
    const before = sent.length;
    await user.click(tick(0));
    expect(within(some(tray())).getByText("Choose one more row to compare.")).toBeInTheDocument();
    await user.click(tick(1));
    const row = within(some(tray())).getByRole("row", { name: /^Routers/ });
    expect(within(row).getByText("Different")).toBeInTheDocument();
    expect(within(some(tray())).getAllByText("Same").length).toBeGreaterThan(0);
    await user.click(tick(2));
    await user.click(tick(3));
    expect(tick(4)).toBeDisabled();
    expect(sent.slice(before).filter((s) => !s.path.startsWith("/as-names"))).toHaveLength(0);
    await press(user, "Remove 20.3.0.0/16");
    expect(tick(4)).toBeEnabled();
    expect(tick(3)).not.toBeChecked();
    await press(user, "Clear");
    expect(tray()).toBeNull();
    await user.click(tick(0));
    await router.navigate({ to: "/search", search: { q: "AS3356" } });
    await waitFor(() => expect(tray()).toBeNull());
  });
  test("is there for guests, and not on the page of a VRF", async () => {
    five();
    as("guest", { global: true, search: true });
    await open("/search?q=AS174");
    expect(tick(0)).toBeInTheDocument();
    as("admin");
    await open("/vrfs/1");
    expect(screen.queryAllByRole("checkbox", { name: /^Compare / })).toHaveLength(0);
  });
});
