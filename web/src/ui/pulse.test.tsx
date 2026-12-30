import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { as, open } from "../test/page";
import { some } from "../test/some";
import { FakeStream } from "../test/server";
import { Spark } from "./Spark";

const panel = () => some(document.querySelector<HTMLElement>(".pulse"));
const bars = () => [...panel().querySelectorAll("rect")].map((r) => Number(r.getAttribute("height")));
const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const change = (routes: number) => act(() => FakeStream.all.at(-1)?.send({ topics: ["routes"], routes }));
const hide = (hidden: boolean) => {
  vi.spyOn(document, "hidden", "get").mockReturnValue(hidden);
  document.dispatchEvent(new Event("visibilitychange"));
};

describe("the live indicator", () => {
  beforeEach(() => vi.useFakeTimers({ shouldAdvanceTime: true }));
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  test("draws the last minute, and fills nothing in", async () => {
    await open("/reach?address=20.0.0.1");
    const before = bars().length;
    expect(before).toBeLessThan(3);
    await wait(2_000);
    expect(bars()).toHaveLength(before + 1);
    await wait(80_000);
    expect(bars()).toHaveLength(30);
    expect(panel()).toHaveTextContent("Last minute");
  });
  test("goes on when the page changes", async () => {
    const { router } = await open("/reach?address=20.0.0.1");
    await wait(10_000);
    const before = bars().length;
    expect(before).toBeGreaterThanOrEqual(5);
    await act(() => router.navigate({ to: "/vrfs" }));
    await wait(100);
    expect(bars().length).toBeGreaterThanOrEqual(before);
  });
  test("lets a quiet network look quiet", async () => {
    await open("/settings");
    await wait(32_000);
    change(90);
    await wait(2_000);
    expect(panel()).toHaveTextContent(/3\s*changes\/s/);
    expect(bars().at(-1)).toBeCloseTo(30, 0);
    change(3_000);
    await wait(2_000);
    expect(bars().at(-1)).toBe(100);
  });
  test("says when the connection is lost, and measures nothing", async () => {
    await open("/settings");
    await wait(4_000);
    const lost = some(FakeStream.all.at(-1));
    lost.readyState = 0;
    act(() => void lost.dispatchEvent(new Event("error")));
    await wait(5_000);
    expect(screen.getByText("Reconnecting")).toBeInTheDocument();
    expect(panel()).toHaveTextContent("May be old");
    const before = bars().length;
    await wait(6_000);
    expect(bars()).toHaveLength(before);
  });
  test("says when the tab was hidden for long", async () => {
    await open("/settings");
    hide(true);
    await wait(61_000);
    expect(screen.getByText("Paused")).toBeInTheDocument();
    expect(panel()).toHaveTextContent("Tab was hidden");
    hide(false);
    await wait(100);
    expect(screen.getByText("Live")).toBeInTheDocument();
  });
  test("tells screen readers the state and not each number", async () => {
    await open("/settings");
    expect(screen.getByText("Live").closest("[role=status]")).toHaveTextContent(/^Live$/);
    expect(panel().closest("a")).toHaveAttribute("href", "/changes");
  });
  test.each(["guest", "limited"] as const)("claims no rate to somebody who is %s", async (role) => {
    as(role, { global: true });
    await open("/");
    await wait(4_000);
    expect(screen.getByText("Live")).toBeInTheDocument();
    expect(panel()).toHaveTextContent(/^Live$/);
    expect(bars()).toEqual([]);
    expect(panel().closest("a")).toBeNull();
  });
  test("shows guests the rate of what is open to them", async () => {
    as("guest", { global: true, rate: true });
    await open("/");
    await wait(4_000);
    act(() => FakeStream.all.at(-1)?.send({ topics: [], routes: 30 }));
    await wait(2_000);
    expect(panel()).toHaveTextContent(/[1-9]\s*changes\/s/);
    expect(bars().at(-1)).toBeGreaterThan(0);
    expect(panel().closest("a")).toBeNull();
  });
});

describe("a small chart", () => {
  const points = ["2026-12-26T10:00:00Z", "2026-12-26T10:01:00Z", "2026-12-26T10:02:00Z"];
  test.each(["bars", "line"] as const)("of %s reads its values by key and pointer", (kind) => {
    render(<Spark kind={kind} label="Announced" values={[5, 1200, 7]} points={points} unit="changes" />);
    const read = screen.getByRole("button", { name: "Read Announced" });
    fireEvent.keyDown(read, { key: "ArrowLeft" });
    expect(screen.getByRole("status")).toHaveTextContent("26 Dec 10:01:00 UTC1,200 changes");
    fireEvent.keyDown(read, { key: "ArrowRight" });
    fireEvent.keyDown(read, { key: "ArrowRight" });
    fireEvent.keyDown(read, { key: "a" });
    expect(screen.getByRole("status")).toHaveTextContent("7 changes");
    fireEvent.blur(read);
    expect(screen.queryByRole("status")).toBeNull();
    const plot = some(document.querySelector("svg"));
    vi.spyOn(plot, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 90, 30));
    fireEvent.pointerMove(plot, { clientX: 10 });
    expect(screen.getByRole("status")).toHaveTextContent("5 changes");
    fireEvent.pointerLeave(plot);
    expect(screen.queryByRole("status")).toBeNull();
  });
  test("without values is an empty line", () => {
    render(<Spark kind="line" label="Routes" values={[]} unit="routes" />);
    expect(document.querySelector("polyline")).toBeNull();
  });
});
