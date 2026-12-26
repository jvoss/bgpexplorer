import { queryOptions } from "@tanstack/react-query";
import { call, client } from "./api";
import { contrast, inkOn, mix, nearest } from "./color";
import { recall, store } from "./stored";

export const TOKENS = ["primary", "accent", "background", "surface", "text", "good", "warning", "critical"] as const;
export type Token = (typeof TOKENS)[number];
export type Palette = Record<Token, string>;
export interface Theme {
  light: Palette;
  dark: Palette;
}
export type Mode = keyof Theme;
export const MODES = ["light", "dark"] as const;

/**
 * How much of a color goes into those that follow from it. The stylesheet
 * mixes them with the same numbers, under "Colors that follow".
 */
export const SHARES = {
  soft: 0.7,
  tint: 0.11,
  state: 0.1,
  accentText: { light: 0.9, dark: 0.4 },
  accentTint: { light: 0.1, dark: 0.3 },
} as const;

const palette = (...colors: string[]): Palette =>
  Object.fromEntries(TOKENS.map((t, i) => [t, (colors[i] ?? "#000000").toLowerCase()])) as Palette;

const STATES = { light: ["#1A7A3A", "#8A5600", "#B82E2B"], dark: ["#72D08D", "#EDBB60", "#FF9C95"] } as const;
const INK = { light: ["#F6F7F7", "#FFFFFF", "#1B1E22"], dark: ["#17191C", "#1F2226", "#ECEEF0"] } as const;

export interface Preset {
  id: string;
  name: string;
  colors: Theme;
}
export const DEFAULT: Preset = {
  id: "ink",
  name: "Ink",
  colors: {
    light: palette("#1B1E22", "#1D4F91", ...INK.light, ...STATES.light),
    dark: palette("#ECEEF0", "#2F5F9E", ...INK.dark, ...STATES.dark),
  },
};
export const PRESETS: Preset[] = [
  DEFAULT,
  {
    id: "steel",
    name: "Steel",
    colors: {
      light: palette("#1B5FAA", "#3B444E", ...INK.light, ...STATES.light),
      dark: palette("#8DBBEE", "#4C5661", ...INK.dark, ...STATES.dark),
    },
  },
  {
    id: "petrol",
    name: "Petrol",
    colors: {
      light: palette("#0B6470", "#33475B", "#F5F7F8", "#FFFFFF", "#17212A", ...STATES.light),
      dark: palette("#64C7D1", "#3B515D", "#0F181C", "#162227", "#E3ECEE", ...STATES.dark),
    },
  },
  {
    // For a dark room: nothing on it is bright, by day or by night.
    id: "night-desk",
    name: "Night desk",
    colors: {
      light: palette("#2B5673", "#5A4632", "#DFE2E1", "#EAECEA", "#1A1F22", "#1B6334", "#704600", "#9C2622"),
      dark: palette("#8FB3C9", "#5B4B37", "#0F1113", "#16191B", "#C6CDD1", "#7DB58A", "#D3A75C", "#E3938C"),
    },
  },
  {
    id: "high-contrast",
    name: "High contrast",
    colors: {
      light: palette("#00489E", "#1F4E8C", "#FFFFFF", "#FFFFFF", "#000000", "#004D1C", "#573600", "#850D0D"),
      dark: palette("#A6D0FF", "#1F4E8C", "#000000", "#0A0A0A", "#FFFFFF", "#7CE79B", "#FFD27A", "#FFB8B3"),
    },
  },
];

interface Rule {
  name: string;
  /** The color to change when it cannot be read. */
  token: Token;
  on: (p: Palette, dark: boolean) => [string, string];
}

const soft = (p: Palette) => mix(p.text, p.surface, SHARES.soft);
const tint = (p: Palette) => mix(p.primary, p.surface, SHARES.tint);
const by = (s: Record<Mode, number>, dark: boolean) => (dark ? s.dark : s.light);

const RULES: Rule[] = [
  { name: "Text on background", token: "text", on: (p) => [p.text, p.background] },
  { name: "Text on surface", token: "text", on: (p) => [p.text, p.surface] },
  { name: "Text on a selected row", token: "text", on: (p) => [p.text, tint(p)] },
  { name: "Quiet text on background", token: "text", on: (p) => [soft(p), p.background] },
  { name: "Quiet text on surface", token: "text", on: (p) => [soft(p), p.surface] },
  { name: "Quiet text on a selected row", token: "text", on: (p) => [soft(p), tint(p)] },
  { name: "Links on background", token: "primary", on: (p) => [p.primary, p.background] },
  { name: "Links on surface", token: "primary", on: (p) => [p.primary, p.surface] },
  { name: "Words on a button", token: "primary", on: (p) => [inkOn(p.primary), p.primary] },
  { name: "Words on a VRF", token: "accent", on: (p) => [inkOn(p.accent), p.accent] },
  {
    name: "Text of a VRF on its panel",
    token: "accent",
    on: (p, dark) => [
      mix(p.accent, p.text, by(SHARES.accentText, dark)),
      mix(p.accent, p.surface, by(SHARES.accentTint, dark)),
    ],
  },
  ...(["good", "warning", "critical"] as const).flatMap((t): Rule[] => {
    const name = { good: "Good", warning: "Warning", critical: "Critical" }[t];
    return [
      { name: `${name} on surface`, token: t, on: (p) => [p[t], p.surface] },
      { name: `${name} on its tint`, token: t, on: (p) => [p[t], mix(p[t], p.surface, SHARES.state)] },
    ];
  }),
];

export interface Pair {
  name: string;
  ratio: number;
  token: Token;
  /** The nearest color for the token that can be read here. */
  fix?: string;
}

/** Every pair of colors that carries text, with its contrast. */
export function pairs(p: Palette): Pair[] {
  const dark = contrast(p.surface, "#000000") < contrast(p.surface, "#ffffff");
  return RULES.map(({ name, token, on }) => {
    const ratio = contrast(...on(p, dark));
    if (ratio >= 4.5) return { name, ratio, token };
    // It has to do for every pair of the token, or the next warning would ask for another.
    const mine = RULES.filter((r) => r.token === token);
    const fix = nearest(p[token], (c) => mine.every((r) => contrast(...r.on({ ...p, [token]: c }, dark)) >= 4.5));
    return { name, ratio, token, ...(fix !== undefined && { fix }) };
  });
}

/** Puts a theme on the page, or on a part of it. Without one the colors of the stylesheet count. */
export function apply(t: Theme | undefined, to: HTMLElement = document.documentElement): void {
  const set = (name: string, of: (p: Palette) => string) => {
    if (t === undefined) to.style.removeProperty(`--${name}`);
    else to.style.setProperty(`--${name}`, `light-dark(${of(t.light)}, ${of(t.dark)})`);
  };
  for (const k of TOKENS) set(k, (p) => p[k]);
  for (const k of ["primary", "accent", "critical"] as const) set(`on-${k}`, (p) => inkOn(p[k]));
}

const KEY = "theme";
const isPalette = (v: unknown): v is Palette =>
  typeof v === "object" &&
  v !== null &&
  TOKENS.every((t) => /^#[0-9a-f]{6}$/i.test(String((v as Record<string, unknown>)[t])));

/** The theme of the last visit, so that a page does not flash in other colors while it loads. */
export function remembered(): Theme | undefined {
  try {
    const t = JSON.parse(recall(KEY) ?? "null") as Partial<Theme> | null;
    return isPalette(t?.light) && isPalette(t.dark) ? { light: t.light, dark: t.dark } : undefined;
  } catch {
    return undefined;
  }
}

/** Wears what the server says, now and at the next visit. */
export function wear(t: Theme | undefined): void {
  apply(t);
  store(KEY, t === undefined ? undefined : JSON.stringify(t));
}

export const themeQuery = queryOptions({
  queryKey: ["theme"],
  queryFn: () => call(client.GET("/api/v1/theme")),
  staleTime: Infinity,
});
