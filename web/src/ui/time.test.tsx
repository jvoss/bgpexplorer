import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Moment } from "../lib/api";
import { as, fill, open, press } from "../test/page";
import { on, recording } from "../test/server";
import { neighbors } from "../lib/moments";

const ROUTE = "/reach?address=20.0.0.1";
const at = (url: string) => new Date(new URLSearchParams(url.split("?")[1]).get("at") ?? "").getTime();
const near = (a: number, b: number) => expect(Math.abs(a - b)).toBeLessThan(5_000);
const TIMES = ["2026-12-26T10:00:00Z", "2026-12-26T09:00:00Z", "2026-12-26T08:00:00Z"];
/** Three changes, newest first, as the server lists them. */
const changes = () => {
  const h = recording<{ marks: unknown[]; moments: Moment[] }>("GET /routes/history");
  const [one] = h.moments;
  if (one === undefined) throw new Error("no change was recorded");
  on("GET /routes/history", { ...h, moments: TIMES.map((time) => ({ ...one, time })) });
};
const strip = () => within(screen.getByRole("group", { name: "The past" }));

describe("going back in time", () => {
  test.each([
    ["10 minutes ago", 600_000],
    ["1 hour ago", 3_600_000],
    ["Yesterday, same time", 86_400_000],
  ])("%s", async (name, ms) => {
    const { user, url } = await open("/search?q=AS174");
    await press(user, "Go back in time");
    expect(screen.queryByRole("menuitem", { name: "Before the last change" })).toBeNull();
    await user.click(screen.getByRole("menuitem", { name }));
    await waitFor(() => expect(url()).toContain("at="));
    near(at(url()), Date.now() - ms);
  });
  test("to just before the last change of a route", async () => {
    changes();
    const { user, url } = await open(ROUTE);
    await press(user, "Go back in time");
    await user.click(await screen.findByRole("menuitem", { name: "Before the last change" }));
    await waitFor(() => expect(at(url())).toBe(new Date("2026-12-26T09:59:59Z").getTime()));
  });
  test("to an exact time, which has to be in the past", async () => {
    const { user, url } = await open("/search?q=AS174");
    await press(user, "Go back in time");
    await fill(user, "Exact time, UTC", "2999-01-01T00:00:00");
    await press(user, "Go");
    expect(screen.getByRole("alert")).toHaveTextContent("Pick a time in the past.");
    expect(url()).not.toContain("at=");
    await fill(user, "Exact time, UTC", "");
    await press(user, "Go");
    expect(screen.getByRole("alert")).toBeInTheDocument();
    await fill(user, "Exact time, UTC", "2026-12-24T10:00:00");
    await press(user, "Go");
    await waitFor(() => expect(url()).toContain("at=2026-12-24"));
    expect(screen.queryByRole("menu")).toBeNull();
  });
});

describe("the strip over the past", () => {
  test("names the moment and leads back", async () => {
    const then = new Date(Date.now() - 42 * 60_000 - 5_000).toISOString();
    const { user, url } = await open(`/search?q=AS174&at=${then}`);
    expect(strip().getByRole("status")).toHaveTextContent(/UTC\s*42 min ago/);
    expect(strip().queryByRole("button", { name: "Earlier change" })).toBeNull();
    expect(screen.getByRole("button", { name: "Another time" })).toBeInTheDocument();
    await press(user, "Return to live");
    await waitFor(() => expect(url()).not.toContain("at="));
    expect(screen.queryByRole("group", { name: "The past" })).toBeNull();
  });
  test("steps from change to change on a route", async () => {
    changes();
    const { user, url } = await open(`${ROUTE}&at=2026-12-26T09:30:00Z`);
    const button = (name: string) => strip().getByRole("button", { name });
    await waitFor(() => expect(button("Earlier change")).toBeEnabled());
    await user.click(button("Later change"));
    await waitFor(() => expect(at(url())).toBe(new Date(TIMES[0] ?? "").getTime()));
    expect(button("Later change")).toBeDisabled();
    await user.click(button("Earlier change"));
    await waitFor(() => expect(at(url())).toBe(new Date(TIMES[1] ?? "").getTime()));
    await user.click(button("Earlier change"));
    await waitFor(() => expect(button("Earlier change")).toBeDisabled());
  });
  test("is not for people who may not see the past", async () => {
    as("limited", { global: true, search: true });
    await open("/search?q=AS174&at=2026-12-26T09:30:00Z");
    expect(screen.queryByRole("button", { name: /time/ })).toBeNull();
    expect(screen.queryByRole("group", { name: "The past" })).toBeNull();
  });
  test("neighbors of a moment", () => {
    const moments = TIMES.map((time) => ({ time })) as Moment[];
    expect(neighbors(moments, new Date(TIMES[1] ?? "").getTime())).toEqual({ earlier: TIMES[2], later: TIMES[0] });
    expect(neighbors([], 0)).toEqual({});
  });
});
