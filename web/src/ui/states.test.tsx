import { act, screen, waitFor, within } from "@testing-library/react";
import { expect, test } from "vitest";
import css from "../styles.css?raw";
import type { Peer, RouterInfo } from "../lib/api";
import { PHONE } from "../lib/media";
import { media } from "../test/media";
import { open, press } from "../test/page";
import { FakeStream, on, recording, refuse } from "../test/server";
import { some } from "../test/some";

test("a list that loads keeps its place with quiet rows", async () => {
  const found = recording("GET /routes/destinations");
  let answer: (v: unknown) => void = () => undefined;
  on("GET /routes/destinations", () => new Promise((done) => (answer = done)));
  const page = open("/search?q=AS174");
  const list = await screen.findByRole("status", { name: "Loading" });
  expect(list).toHaveAttribute("aria-busy", "true");
  expect(list.querySelectorAll(".quiet-row").length).toBeGreaterThan(3);
  act(() => answer(found));
  await page;
  expect(screen.queryByRole("status", { name: "Loading" })).toBeNull();
});

test("a list that cannot be loaded again stays, and says so", async () => {
  await open("/network");
  const before = screen.getByRole("region", { name: "Routers" }).textContent;
  on("GET /routers", refuse(500, "Broken."));
  act(() => FakeStream.all.at(-1)?.send({ topics: ["network"], routes: 0 }));
  expect(await screen.findByText(/This is the last known state/, {}, { timeout: 5000 })).toBeInTheDocument();
  expect(screen.getByRole("region", { name: "Routers" }).textContent).toBe(before);
});

test("a session that changed lately stands out", async () => {
  const peers = recording<{ items: Peer[] }>("GET /peers").items;
  const [first] = peers;
  const router = some(first).router_name;
  const long = new Date(Date.now() - 86_400_000).toISOString();
  on("GET /peers", {
    items: peers.map((p) => ({
      ...p,
      since: p.id === first?.id ? new Date(Date.now() - 8 * 60_000).toISOString() : long,
    })),
  });
  const [listed] = recording<{ items: RouterInfo[] }>("GET /routers").items;
  on("GET /routers", { items: [{ ...some(listed), name: router }], total: 1, routers: 1, up: 1, sessions: 1 });
  const { user } = await open("/network");
  expect(screen.getByRole("heading", { level: 1, name: "Routers" })).toBeInTheDocument();
  await press(user, router);
  const sessions = await screen.findByRole("region", { name: `Sessions of ${router}` });
  expect(some(within(sessions).getAllByText("8 min ago")[0]).closest(".recent")).not.toBeNull();
  expect(within(sessions).queryByText("1 d ago")?.closest(".recent") ?? null).toBeNull();
});

test("on a phone a result is a card, with nothing to compare", async () => {
  media(PHONE);
  await open("/search?q=AS174");
  const list = screen.getByRole("region", { name: "Destinations" });
  expect(list).toHaveClass("cards");
  expect(within(list).queryAllByRole("checkbox")).toEqual([]);
  await waitFor(() => expect(list.querySelector('td[data-head="Routers"]')).not.toBeNull());
});

test("the stylesheet names no color that does not exist, and leaves light and dark to one switch", () => {
  expect(css.length).toBeGreaterThan(1000);
  const defined = new Set([...css.matchAll(/(--[\w-]+)\s*:/g)].map((m) => m[1]));
  // These come from the components.
  const given = new Set(["--strand", "--share"]);
  const used = [...css.matchAll(/var\((--[\w-]+)/g)].map((m) => some(m[1]));
  expect(used.filter((v) => !defined.has(v) && !given.has(v))).toEqual([]);
  expect(css).not.toContain("prefers-color-scheme");
});
