import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { open } from "../test/page";
import { media } from "../test/media";
import { FakeStream, on, refuse, sent } from "../test/server";
import { startAppearance, useAppearance } from "./appearance";
import { contrast, inkOn, mix, readable } from "./color";
import { apply, DEFAULT, pairs, PRESETS, remembered } from "./theme";

const root = document.documentElement;
const DARK = "(prefers-color-scheme: dark)";
beforeEach(() => {
  localStorage.clear();
  apply(undefined);
});

describe("colors", () => {
  test("contrast and mixing", () => {
    expect(contrast("#000000", "#ffffff")).toBeCloseTo(21);
    expect(contrast("#777777", "#777777")).toBe(1);
    expect(mix("#000000", "#ffffff", 0.7)).toBe("#4d4d4d");
    expect(inkOn("#1b1e22")).toBe("#ffffff");
    expect(inkOn("#eceef0")).toBe("#000000");
  });
  test("the nearest color that can be read keeps its hue", () => {
    const amber = readable("#d9a21b", "#ffffff");
    expect(contrast(amber, "#ffffff")).toBeGreaterThanOrEqual(4.5);
    expect(contrast(amber, "#ffffff")).toBeLessThan(5);
    const [r, g, b] = [1, 3, 5].map((i) => parseInt(amber.slice(i, i + 2), 16));
    expect(r).toBeGreaterThan(g ?? 0);
    expect(g).toBeGreaterThan(b ?? 0);
    expect(contrast(readable("#1b1e22", "#17191c"), "#17191c")).toBeGreaterThanOrEqual(4.5);
    expect(readable("#000000", "#ffffff")).toBe("#000000");
  });
});

describe("themes", () => {
  test.each(PRESETS)("$name can be read", ({ colors }) => {
    for (const p of [colors.light, colors.dark])
      for (const x of pairs(p)) {
        expect(x.ratio, x.name).toBeGreaterThanOrEqual(4.5);
        expect(x.fix, x.name).toBeUndefined();
      }
  });
  test("high contrast has more of it", () => {
    const high = PRESETS.find((p) => p.name === "High contrast");
    if (high === undefined) throw new Error("missing");
    for (const p of [high.colors.light, high.colors.dark])
      for (const x of pairs(p)) expect(x.ratio, x.name).toBeGreaterThanOrEqual(7);
  });
  test("a pair that is hard to read comes with a color that would do", () => {
    const p = { ...DEFAULT.colors.light, warning: "#e0c060" };
    const low = pairs(p).filter((x) => x.ratio < 4.5);
    expect(new Set(low.map((x) => x.token))).toEqual(new Set(["warning"]));
    expect(pairs({ ...p, warning: low[0]?.fix ?? "" }).filter((x) => x.ratio < 4.5)).toEqual([]);
  });
  test("are put on the page, and taken off", () => {
    apply(DEFAULT.colors);
    expect(root.style.getPropertyValue("--primary")).toBe("light-dark(#1b1e22, #eceef0)");
    expect(root.style.getPropertyValue("--on-primary")).toBe("light-dark(#ffffff, #000000)");
    apply(undefined);
    expect(root.style.getPropertyValue("--primary")).toBe("");
  });
  test.each(['{"light":{"primary":"url(x)"}}', "{", "null", "3", '{"light":{},"dark":{}}'])(
    "a broken one in the browser is ignored: %s",
    (text) => {
      localStorage.setItem("theme", text);
      expect(remembered()).toBeUndefined();
    },
  );
});

describe("the theme of the site", () => {
  const steel = PRESETS[1]?.colors;
  const primary = () => root.style.getPropertyValue("--primary");
  test("is worn, remembered and forgotten", async () => {
    on("GET /theme", { colors: steel });
    await open("/settings");
    await waitFor(() => expect(primary()).toContain("#1b5faa"));
    expect(remembered()).toEqual(steel);
    on("GET /theme", {});
    act(() => FakeStream.all.at(-1)?.send({ topics: ["theme"], routes: 0 }));
    await waitFor(() => expect(primary()).toBe(""));
    expect(remembered()).toBeUndefined();
  });
  test("is worn at sign-in too", async () => {
    on("GET /auth/me", refuse(401, "Sign in."));
    on("GET /theme", { colors: steel });
    await open("/");
    await waitFor(() => expect(primary()).toContain("#1b5faa"));
  });
  test("stays when the server does not answer", async () => {
    localStorage.setItem("theme", JSON.stringify(steel));
    apply(remembered());
    on("GET /theme", refuse(400, "Broken."));
    await open("/settings");
    await waitFor(() => expect(sent.some((s) => s.path === "/theme")).toBe(true));
    expect(primary()).toContain("#1b5faa");
  });
});

describe("light and dark", () => {
  function Chooser() {
    const [chosen, choose, dark] = useAppearance();
    return (
      <>
        <p>
          {chosen}, {dark ? "it is dark" : "it is light"}
        </p>
        {(["system", "light", "dark"] as const).map((a) => (
          <button key={a} type="button" onClick={() => choose(a)}>
            {a}
          </button>
        ))}
      </>
    );
  }
  test("follow the system until somebody picks", async () => {
    startAppearance();
    expect(root.style.colorScheme).toBe("light dark");
    render(<Chooser />);
    expect(screen.getByText("system, it is light")).toBeInTheDocument();
    act(() => media(DARK));
    expect(screen.getByText("system, it is dark")).toBeInTheDocument();
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "light" }));
    expect(screen.getByText("light, it is light")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "dark" }));
    root.style.colorScheme = "";
    startAppearance();
    expect(root.style.colorScheme).toBe("dark");
    await user.click(screen.getByRole("button", { name: "system" }));
    expect(root.style.colorScheme).toBe("light dark");
  });
  test("an unknown choice counts as the system", () => {
    localStorage.setItem("appearance", "sepia");
    startAppearance();
    expect(root.style.colorScheme).toBe("light dark");
  });
  test("work in a browser that keeps nothing", () => {
    const blocked = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("denied");
    });
    startAppearance();
    expect(remembered()).toBeUndefined();
    blocked.mockRestore();
  });
});
