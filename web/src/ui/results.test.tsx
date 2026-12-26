import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Fleet, Found } from "../lib/api";
import { media } from "../test/media";
import { as, open, press } from "../test/page";
import { last, on, recording, refuse, sent } from "../test/server";
import { some } from "../test/some";

const WIDE = "(min-width: 1280px)";
const [one] = recording<{ items: Found[] }>("GET /routes/destinations").items;
const list = (...items: Partial<Found>[]) =>
  on("GET /routes/destinations", { items: items.map((d) => ({ ...some(one), ...d })) });
const three = () => list({ nlri: "20.1.0.0/16" }, { nlri: "20.2.0.0/16", rd: "65000:1" }, { nlri: "20.3.0.0/16" });
const rows = () =>
  within(screen.getByRole("region", { name: "Destinations" }))
    .getAllByRole("row")
    .slice(1);
const panel = () => screen.queryByRole("complementary", { name: "Chosen route" });
const minutes = (n: number) => new Date(Date.now() - n * 60_000 - 1_000).toISOString();

describe("filters", () => {
  test("choose the routing table with tabs", async () => {
    const { user, url } = await open("/search?q=AS174");
    const tabs = within(screen.getByRole("group", { name: "Routing tables" }));
    expect(tabs.getAllByRole("button").map((b) => b.textContent)).toEqual(["All tables", "Global", "VRFs"]);
    await press(user, "VRFs");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+table%3Avpn"));
    expect(screen.getByRole("button", { name: "VRFs" })).toHaveAttribute("aria-pressed", "true");
    await press(user, "All tables");
    await waitFor(() => expect(url()).toBe("/search?q=AS174"));
  });
  test("are chips that can be taken away", async () => {
    const { user, url } = await open('/search?q=AS174 vrf:"a b" table:global');
    expect(screen.queryByRole("button", { name: "Remove table global" })).toBeNull();
    await press(user, "Remove vrf a b");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+table%3Aglobal"));
    await press(user, "Remove AS174");
    await waitFor(() => expect(url()).toBe("/search?q=table%3Aglobal"));
  });
  test("are added with suggestions", async () => {
    on("GET /search/suggestions", (s: { query: URLSearchParams }) => ({
      items: (s.query.get("q") ?? "").startsWith("vrf:")
        ? [{ kind: "vrf", term: "vrf:RED", name: "RED", hint: "Acme" }]
        : [{ kind: "key", term: "vrf:", name: "vrf:", hint: "A VRF" }],
    }));
    const { user, url } = await open("/search?q=AS174");
    await press(user, "Add filter");
    const box = screen.getByRole("combobox", { name: "Filter" });
    expect(box).toHaveFocus();
    await user.click(await screen.findByRole("option", { name: /A VRF/ }));
    expect(box).toHaveValue("vrf:");
    await screen.findByRole("option", { name: /RED/ });
    await user.keyboard("{ArrowDown}{Enter}");
    await waitFor(() => expect(url()).toBe("/search?q=AS174+vrf%3ARED"));
    expect(screen.queryByRole("combobox", { name: "Filter" })).toBeNull();
    await press(user, "Add filter");
    await user.keyboard("med:>10{Enter}");
    await waitFor(() => expect(url()).toContain("med%3A%3E10"));
    await press(user, "Add filter");
    await user.keyboard("{Enter}{Escape}");
    expect(screen.queryByRole("combobox", { name: "Filter" })).toBeNull();
  });
  test("offer keys and no names to people with limited access", async () => {
    as("limited", { vrfs: ["RED"], search: true });
    const { user } = await open("/search?q=vrf:RED");
    await press(user, "Add filter");
    expect(await screen.findByRole("option", { name: /within:/ })).toBeInTheDocument();
    expect(sent.some((s) => s.path === "/search/suggestions")).toBe(false);
    expect(screen.queryByRole("button", { name: "Every path" })).toBeNull();
    expect(screen.queryByRole("group", { name: "Routing tables" })).toBeNull();
  });
});

describe("the list", () => {
  test("has the columns that matter, and more can be hidden", async () => {
    const heads = () => screen.getAllByRole("columnheader").map((h) => h.textContent);
    const { user } = await open("/search?q=AS174");
    expect(heads()).toEqual(["Destination", "Routing table", "AS path", "Next hops", "Routers", "Changed"]);
    await press(user, "Columns");
    expect(screen.queryByRole("menuitemcheckbox", { name: "Destination" })).toBeNull();
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Next hops" }));
    expect(heads()).not.toContain("Next hops");
    await open("/search?q=AS174");
    expect(heads()).not.toContain("Next hops");
    await press(user, "Columns");
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Next hops" }));
    expect(heads()).toContain("Next hops");
  });
  test("marks what changed just now", async () => {
    list({ nlri: "20.1.0.0/16", changed_at: minutes(9) }, { nlri: "20.2.0.0/16", changed_at: minutes(11) });
    await open("/search?q=AS174");
    expect(some(screen.getByText("9 min ago").closest(".recent")).querySelector("svg")).not.toBeNull();
    expect(screen.getByText("11 min ago").closest(".recent")).toBeNull();
  });
  test("folds a long path, and opens it in place", async () => {
    const long = Array.from({ length: 30 }, (_, i) => 65_000 + i);
    list({ nlri: "20.1.0.0/16", as_paths: [`${long.join(" ")} 65029 65029`], as_path_count: 4 });
    const { user } = await open("/search?q=AS174");
    const cell = within(some(some(rows()[0]).querySelector<HTMLElement>(".path-cell")));
    const shown = () => cell.getAllByRole("link").map((a) => a.textContent);
    expect(shown()).toEqual(["65000", "65001", "65028", "65029"]);
    expect(cell.getByText("×3")).toBeInTheDocument();
    expect(cell.getByText("and 3 more paths")).toBeInTheDocument();
    await user.click(cell.getByRole("button", { name: "Show 26 more networks" }));
    expect(shown()).toHaveLength(30);
    await user.click(cell.getByRole("button", { name: "Show less" }));
    expect(shown()).toHaveLength(4);
  });
  test("leaves a short path whole, and names an empty one", async () => {
    list({ nlri: "20.1.0.0/16", as_paths: ["1 2 3 4 5"], as_path_count: 1 }, { nlri: "20.2.0.0/16", as_paths: [""] });
    await open("/search?q=AS174");
    expect(screen.queryByRole("button", { name: /more networks/ })).toBeNull();
    expect(screen.getByText("Inside your AS")).toBeInTheDocument();
  });
});

describe("the panel of the chosen route", () => {
  test("opens beside the list and says what matters", async () => {
    media(WIDE);
    three();
    const fleet = recording<Fleet>("GET /routes/routers");
    on("GET /routes/routers", {
      ...fleet,
      vrfs: [{ id: 1, name: "ACME", customer: "Acme", target: "65000:100" }],
      vrf_count: 3,
    });
    const { user, url } = await open("/search?q=AS174&at=2026-12-26T01:00:00Z");
    expect(panel()).toBeNull();
    await user.click(within(some(rows()[1])).getByText("Global"));
    await waitFor(() => expect(url()).toContain("pick="));
    const text = await screen.findByText(fleet.answer.headline);
    const shown = within(some(panel()));
    expect(panel()).toContainElement(text);
    expect(sent.filter((s) => s.path === "/routes/routers")).toHaveLength(1);
    const asked =
      last("GET").path === "/routes/routers" ? last("GET") : some(sent.find((s) => s.path === "/routes/routers"));
    expect(Object.fromEntries(asked.query)).toEqual({
      family: "ipv4-unicast",
      nlri: "20.2.0.0/16",
      rd: "65000:1",
      at: "2026-12-26T01:00:00Z",
    });
    expect(shown.getByText("In VRF ACME")).toBeInTheDocument();
    expect(shown.getByText("65000:100")).toBeInTheDocument();
    expect(shown.getByText(/2 other VRFs import it too/)).toBeInTheDocument();
    for (const t of ["Next hop", "AS path", "Local preference", "Origin"])
      expect(shown.getByText(t)).toBeInTheDocument();
    expect(shown.getByRole("link", { name: "Open route" })).toHaveAttribute(
      "href",
      expect.stringContaining("nlri=20.2.0.0%2F16"),
    );
    expect(rows()[1]).toHaveAttribute("aria-current", "true");
    await press(user, "Close");
    await waitFor(() => expect(url()).not.toContain("pick="));
    expect(panel()).toBeNull();
  });
  test("follows the arrow keys, and Enter opens the route", async () => {
    media(WIDE);
    three();
    const { user, url } = await open("/search?q=AS174");
    screen.getByRole("region", { name: "Destinations" }).focus();
    await user.keyboard("{Enter}{ArrowDown}");
    await waitFor(() => expect(rows()[0]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{ArrowDown}{ArrowDown}");
    await waitFor(() => expect(rows()[2]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{ArrowDown}{ArrowUp}");
    await waitFor(() => expect(rows()[1]).toHaveAttribute("aria-current", "true"));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(url()).toMatch(/^\/reach\?.*20\.2\.0\.0/));
  });
  test("works for one path, and says when the server does not answer", async () => {
    media(WIDE);
    on("GET /routes/routers", refuse(400, "Broken."));
    const { user } = await open("/search?q=AS174&by=path");
    const [first] = within(screen.getByRole("region", { name: "Routes" }))
      .getAllByRole("row")
      .slice(1);
    await user.click(some(some(first).querySelectorAll("td")[3]));
    expect(await within(some(panel())).findByText(/Broken/)).toBeInTheDocument();
    expect(within(some(panel())).getByText("Next hop")).toBeInTheDocument();
  });
  test("stays away for a row that is not on the page", async () => {
    media(WIDE);
    three();
    await open("/search?q=AS174&pick=ipv4-unicast||9.9.9.0/24");
    expect(rows()).toHaveLength(3);
    expect(panel()).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });
  test("needs a wide window", async () => {
    three();
    const { user, url } = await open("/search?q=AS174");
    await user.click(within(some(rows()[1])).getByText("Global"));
    expect(url()).not.toContain("pick=");
    expect(panel()).toBeNull();
  });
  test("is there for guests too", async () => {
    media(WIDE);
    three();
    as("guest", { global: true, search: true });
    const { user } = await open("/search?q=AS174");
    await user.click(within(some(rows()[1])).getByText("Global"));
    expect(await screen.findByRole("link", { name: "Open route" })).toBeInTheDocument();
  });
});
