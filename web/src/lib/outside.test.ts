import { describe, expect, test } from "vitest";
import type { Fleet, SourceAnswer } from "./api";
import { combine, entrances, joins, type Ours, ours, percent, seenBy, span, strangers, verdict } from "./outside";
import { recording } from "../test/server";
import { some } from "../test/some";

const as = (n: number) => `AS${n}`;
const answer = (more: object, title = "RIPEstat", total = 10): SourceAnswer => ({
  source: title.toLowerCase(),
  title,
  state: "answered",
  prefix: {
    prefix: "1.1.1.0/24",
    routing: true,
    origins: [{ asn: 5 }],
    seeing: 10,
    total,
    direct: 0,
    upstreams: [],
    lengths: [],
    more_specific: [],
    paths: [],
    facts: [],
    ...more,
  },
});
const mine: Ours = {
  prefixes: ["1.1.1.0/24"],
  origins: [5],
  inside: false,
  routers: 4,
  lengths: [{ length: 2, seeing: 4 }],
  paths: [
    { asns: [3, 5, 5], routers: 3 },
    { asns: [4, 5], routers: 1 },
  ],
};
const world = (...a: SourceAnswer[]) => some(combine(a));

describe("your routes beside those of the internet", () => {
  test("yours come from the answer of the routers", () => {
    const f = recording<Fleet>("GET /routes/routers");
    const o = ours(f);
    expect(o.routers).toBe(f.routers.filter((r) => r.path >= 0).length);
    expect(o.lengths.reduce((n, l) => n + l.seeing, 0)).toBe(f.paths.reduce((n, p) => n + p.routers, 0));
  });
  test("sources count together, and those that watch no routes do not", () => {
    const w = world(
      answer({ upstreams: [{ asn: 3, seeing: 2 }], lengths: [{ length: 2, seeing: 2 }], direct: 1 }),
      answer({ upstreams: [{ asn: 3, seeing: 5 }], lengths: [{ length: 2, seeing: 5 }] }, "Route Views", 0),
      answer({ routing: false, origins: [{ asn: 9 }] }, "Registries"),
    );
    expect(w.upstreams.get(3)).toBe(7);
    expect(w.lengths).toEqual([{ length: 2, seeing: 7 }]);
    expect(w.origins).toEqual([5]);
    expect(seenBy(w)).toBe("10 of 10 at RIPEstat, 10 at Route Views");
    expect(combine([answer({ routing: false })])).toBeUndefined();
  });
  test("one line says whether they agree", () => {
    const say = (more: object, o: Ours | undefined = mine, total = 10) =>
      verdict(world(answer(more, "RIPEstat", total)), o, as);
    expect(say({})).toEqual({
      tone: "good",
      text: "10 of 10 vantage points on the internet see it, from the same origin as your routers.",
    });
    expect(say({ origins: [{ asn: 5 }, { asn: 666 }] })).toMatchObject({
      tone: "warning",
      text: expect.stringContaining("AS666") as string,
    });
    // Seen by some only is worth knowing, and no fault.
    expect(say({ seeing: 3 })).toMatchObject({ tone: "info", text: expect.stringMatching(/^3 of 10/) as string });
    expect(say({ seeing: 0, origins: [] })).toMatchObject({
      tone: "info",
      text: expect.stringMatching(/^No/) as string,
    });
    expect(verdict(world(answer({ seeing: 1 }, "Route Views", 0)), undefined, as).text).toBe(
      "1 vantage point on the internet sees it.",
    );
    // A source that is behind does not overrule one that sees it.
    const both = [
      answer({ seeing: 0, origins: [], paths: [] }, "RIPEstat", 300),
      answer({ seeing: 40 }, "Route Views", 0),
    ];
    expect(verdict(world(...both), undefined, as).text).toBe("40 vantage points on the internet see it.");
    // What starts inside the network has no origin AS to compare.
    expect(strangers(world(answer({})), { ...mine, origins: [] })).toEqual([]);
  });
  test("networks that you use come first, and the rest is cut", () => {
    const many = Array.from({ length: 30 }, (_, i) => ({ asn: 100 + i, seeing: 50 - i }));
    const e = entrances(world(answer({ upstreams: [...many, { asn: 3, seeing: 1 }], direct: 60 })), mine);
    expect(e.rows.slice(0, 3)).toEqual([
      { asn: 3, here: 3, there: 1 },
      { asn: 4, here: 1, there: 0 },
      { asn: undefined, here: 0, there: 60 },
    ]);
    expect(e.rows).toHaveLength(12);
    expect(e.more).toBe(21);
  });
  test("a path from outside can go on like yours", () => {
    expect(joins("7 8 4 5", mine)).toBe(4);
    expect(joins("7 3 5", mine)).toBeUndefined();
    expect(joins("5", undefined)).toBeUndefined();
  });
  test("lengths and shares in a few words", () => {
    expect(span([])).toBe("");
    expect(span([{ length: 2, seeing: 1 }])).toBe("2");
    expect(
      span([
        { length: 1, seeing: 1 },
        { length: 3, seeing: 9 },
      ]),
    ).toBe("1 to 3, mostly 3");
    expect(percent(0.001)).toBe("<1%");
    expect(percent(0.25)).toBe("25%");
  });
});
