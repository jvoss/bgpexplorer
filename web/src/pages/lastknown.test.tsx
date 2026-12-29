import { act, screen, waitFor } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Found, ListedRoute, Peer, View } from "../lib/api";
import { since } from "../lib/format";
import { open } from "../test/page";
import { FakeStream, on, recording, sent } from "../test/server";
import { some } from "../test/some";

const DOWN = "2026-12-29T17:33:07Z";
const [found] = recording<{ items: Found[] }>("GET /routes/destinations").items;
const [listed] = recording<{ items: ListedRoute[] }>("GET /routes").items;
const [peer] = recording<{ items: Peer[] }>("GET /peers").items;

test("says when something began, with the day if that is another one", () => {
  expect(since(DOWN, new Date("2026-12-29T18:00:00Z").getTime())).toBe("17:33");
  expect(since(DOWN, new Date("2026-12-30T00:01:00Z").getTime())).toBe("29 Dec 17:33");
});

describe("routes of a session that is down", () => {
  test("say so in both lists of the search", async () => {
    on("GET /routes/destinations", {
      items: [
        { ...some(found), nlri: "20.1.0.0/16", last_known_since: DOWN },
        { ...some(found), nlri: "20.2.0.0/16" },
      ],
    });
    on("GET /routes", {
      items: [
        { ...some(listed), id: "1", nlri: "20.1.0.0/16", last_known_since: DOWN },
        { ...some(listed), id: "2", nlri: "20.2.0.0/16" },
      ],
    });
    for (const by of ["", "&by=path"]) {
      await open(`/search?q=AS174${by}`);
      expect(await screen.findByRole("row", { name: /20\.1\.0\.0/ })).toHaveTextContent(
        /Last known, session down since (29 Dec )?17:33/,
      );
      expect(screen.getByRole("row", { name: /20\.2\.0\.0/ })).not.toHaveTextContent("Last known");
    }
  });
  test("say so on the page of the route", async () => {
    const v = recording<View>("GET /routes/router");
    const selected = v.selected.map((r) => ({ ...r, last_known_since: DOWN }));
    on("GET /routes/router", { ...v, up: false, selected });
    const url = `/reach?address=20.0.0.1&router=${v.router}`;
    await open(url);
    expect((await screen.findAllByText(/^Last known, session down since (29 Dec )?17:33/)).length).toBeGreaterThan(0);
    await open(`${url}&at=2026-12-29T17:34:00Z`);
    expect(
      (
        await screen.findAllByText(
          "The session with this router was down at this time. These are its last known routes.",
        )
      ).length,
    ).toBeGreaterThan(0);
  });
  test("are looked up again when a session ends", async () => {
    await open("/search?q=AS174");
    const asked = () => sent.filter((s) => s.path === "/routes/destinations").length;
    const before = asked();
    act(() => FakeStream.all.at(-1)?.send({ topics: ["network"] }));
    await waitFor(() => expect(asked()).toBeGreaterThan(before), { timeout: 5000 });
  });
});

test("a session says how long its routes stay", async () => {
  const down = { ...some(peer), router_name: "r1", up: false, since: DOWN };
  on("GET /peers", {
    items: [
      { ...down, id: "1", held_since: DOWN, held_until: "2026-12-29T17:38:07Z" },
      { ...down, id: "2" },
    ],
  });
  await open("/network/r1");
  expect(
    await screen.findAllByText(
      /^Down since (29 Dec )?17:33\. Its routes stay until (29 Dec )?17:38, in case it comes back\.$/,
    ),
  ).toHaveLength(1);
});
